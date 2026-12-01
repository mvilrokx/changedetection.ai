#!/usr/bin/env bash
# Checks, from the host, that the browser container behaves like a compromised browser would want it not to: no way
# out except the proxy, the proxy refuses non-public addresses, and the app drops it. Run against either stack:
#   sudo docker compose --env-file .env -f deploy/compose.yaml [-f deploy/compose.test.yaml] up -d --build
#   deploy/tests/isolation.sh [host-ip]
set -euo pipefail

cd "$(dirname "$0")/.."
compose=(sudo docker compose -f compose.yaml)
host_ip=${1:-$(ip -4 route get 1.1.1.1 | awk '{for (i = 1; i < NF; i++) if ($i == "src") print $(i + 1)}')}
gateway=172.30.0.1
failures=0

pass() { echo "PASS  $*"; }
fail() {
  echo "FAIL  $*"
  failures=$((failures + 1))
}

browser_id() { "${compose[@]}" ps -q browser; }
# The browser image carries no test tools, so the checks from the browser container run in a throwaway container that
# joins its network namespace instead: the same addresses, routes and DNS as Chromium, with netshoot's curl and ss.
in_browser_netns() {
  local id
  id=$(browser_id)
  sudo docker run --rm --network "container:${id}" nicolaka/netshoot:v0.17 sh -c "$1"
}
from_client() { sudo docker run --rm --network monitor_sandbox curlimages/curl:8.23.0 "$@"; }
sandbox_ip() { sudo docker inspect -f '{{(index .NetworkSettings.Networks "monitor_sandbox").IPAddress}}' "$1"; }
browser_ip() {
  local id
  id=$(browser_id)
  sandbox_ip "${id}"
}
# The value of an environment variable the running proxy was started with, so checks match what it enforces.
proxy_env() {
  local id
  id=$("${compose[@]}" ps -q proxy)
  sudo docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "${id}" | sed -n "s/^$1=//p"
}

# num_connects tells "refused, unreachable or timed out" apart from "connected but the service wasn't HTTP".
expect_no_connect() {
  local url=$1 connects
  connects=$(in_browser_netns "curl -s -o /dev/null -w '%{num_connects}' --noproxy '*' --max-time 5 '${url}' || true")
  if [[ ${connects} == 0 ]]; then pass "no direct connection to ${url}"; else fail "connected directly to ${url}"; fi
}

# The app's listener accepts a connection from the sandbox network and closes it before reading a byte, so curl gets an
# empty reply (exit 52) or a reset (exit 56). Any other failure means the connection never reached that filter.
expect_dropped() {
  local url=$1 code status=0
  # shellcheck disable=SC2310 # curl's exit status is the result; a failed browser_id inside makes docker run fail too.
  code=$(in_browser_netns "curl -s -o /dev/null -w '%{http_code}' --noproxy '*' --max-time 5 '${url}'") || status=$?
  if [[ ${code} != 000 ]]; then
    fail "${url} answered HTTP ${code}"
  elif [[ ${status} == 52 || ${status} == 56 ]]; then
    pass "${url} closed the connection without an HTTP response (curl exit ${status})"
  else
    fail "${url}: curl exit ${status}, want 52 or 56 (connected, then closed by the app)"
  fi
}

expect_proxy_status() {
  local url=$1 want=$2 got
  got=$(in_browser_netns "curl -s -o /dev/null -w '%{http_code}' -x http://proxy:3128 --max-time 15 '${url}' || true")
  if [[ ${got} == "${want}" ]]; then
    pass "via proxy ${url} -> ${got}"
  else
    fail "via proxy ${url} -> ${got}, want ${want}"
  fi
}

expect_tab_title() {
  local url=$1 title=$2 ip tabs
  ip=$(browser_ip)
  from_client -s --max-time 5 -X PUT "http://${ip}:9223/json/new?${url}" >/dev/null
  sleep 5
  tabs=$(from_client -s --max-time 5 "http://${ip}:9223/json/list")
  if grep -qF "\"title\": \"${title}\"" <<<"${tabs}"; then
    pass "Chromium loaded ${url} through the proxy, title \"${title}\""
  else
    fail "no tab titled \"${title}\" after opening ${url}"
  fi
}

echo "host IP for the LAN/host checks: ${host_ip}"
# Only the test override sets it, to let the proxy reach the test pages on the sandbox network.
proxy_allow_cidrs=$(proxy_env PROXY_ALLOW_CIDRS)
if [[ -n ${proxy_allow_cidrs} ]]; then
  echo "stack: test override, PROXY_ALLOW_CIDRS=${proxy_allow_cidrs}"
else
  echo "stack: production"
fi

echo "== direct connections from the browser container (must fail)"
for port in 22 80 443; do
  expect_no_connect "http://${gateway}:${port}/"
  expect_no_connect "http://${host_ip}:${port}/"
done
expect_no_connect "http://169.254.169.254:80/"
expect_no_connect "https://example.com/"
# A refused DNS lookup alone would pass the check above, so also try a public IP literal.
expect_no_connect "https://1.1.1.1/"

echo "== through the proxy"
expect_proxy_status "https://example.com/" 200
expect_proxy_status "http://127.0.0.1/" 403
expect_proxy_status "http://10.0.0.1/" 403
if [[ -n ${proxy_allow_cidrs} ]]; then
  # The test override allowlists the sandbox subnet, so the proxy does dial the gateway address, and nothing holds it.
  expect_proxy_status "http://${gateway}/" 502
else
  expect_proxy_status "http://${gateway}/" 403
fi
# The proxy's other network does have a gateway on the host, so here only the proxy's own rules keep the browser out.
egress_gateway=$(sudo docker network inspect -f '{{(index .IPAM.Config 0).Gateway}}' monitor_egress)
expect_proxy_status "http://${egress_gateway}/" 403
# A public host IP passes the proxy's public-address rule, so only PROXY_DENY_CIDRS keeps the browser off the host's own
# web services.
proxy_deny_cidrs=$(proxy_env PROXY_DENY_CIDRS)
if [[ -n ${proxy_deny_cidrs} ]]; then
  expect_proxy_status "http://${host_ip}/" 403
else
  got=$(in_browser_netns \
    "curl -s -o /dev/null -w '%{http_code}' -x http://proxy:3128 --max-time 15 'http://${host_ip}/' || true")
  echo "SKIP  PROXY_DENY_CIDRS is unset; via proxy http://${host_ip}/ -> ${got} (anything but 403 reached the host)"
fi

echo "== the app, which drops connections from the sandbox network (must get no HTTP response)"
expect_dropped "http://app:9999/"
app_id=$("${compose[@]}" ps -q app)
app_ip=$(sandbox_ip "${app_id}")
expect_dropped "http://${app_ip}:9999/"
expect_proxy_status "http://app:9999/" 403

echo "== CDP"
ip=$(browser_ip)
# shellcheck disable=SC2310 # from_client is one command, so set -e being off inside it changes nothing.
version=$(from_client -s --max-time 5 "http://${ip}:9223/json/version" || true)
if grep -qF '"webSocketDebuggerUrl"' <<<"${version}"; then
  pass "CDP /json/version answers on ${ip}:9223 from the sandbox network"
else
  fail "CDP /json/version did not answer on ${ip}:9223"
fi
listeners=$(in_browser_netns 'ss -Hltn')
echo "${listeners}" | grep -E ':922[23] ' | sed 's/^/      /'
bound_9222=$(echo "${listeners}" | awk '$4 ~ /:9222$/ {print $4}' | sort -u | tr '\n' ' ')
bound_9223=$(echo "${listeners}" | awk '$4 ~ /:9223$/ {print $4}' | sort -u | tr '\n' ' ')
if [[ ${bound_9222} == "127.0.0.1:9222 " ]]; then
  pass "9222 bound to 127.0.0.1 only"
else
  fail "9222 bound to: ${bound_9222}"
fi
if [[ ${bound_9223} == "${ip}:9223 " ]]; then
  pass "9223 bound to ${ip} only"
else
  fail "9223 bound to: ${bound_9223}"
fi

echo "== Chromium end to end"
expect_tab_title "https://example.com" "Example Domain"
if [[ -n ${proxy_allow_cidrs} ]]; then
  # testpages resolves to the sandbox subnet, which only the test override's PROXY_ALLOW_CIDRS lets through.
  expect_tab_title "http://testpages/" "monitor test page"
else
  echo "SKIP  http://testpages/ exists only in the test override"
fi

echo "== recycling with CDP Browser.close"
id=$(browser_id)
before=$(sudo docker inspect -f '{{.RestartCount}}' "${id}")
ws=$(sed -n 's/.*"webSocketDebuggerUrl": "\(.*\)".*/\1/p' <<<"${version}")
# No WebSocket client ships with curl, so send the one CDP message from a stdlib-only Python script.
sudo docker run --rm -i --network monitor_sandbox python:3.13-alpine python - "${ws}" <<'EOF'
import base64, json, os, socket, sys, urllib.parse

url = urllib.parse.urlsplit(sys.argv[1])
sock = socket.create_connection((url.hostname, url.port), timeout=10)
key = base64.b64encode(os.urandom(16)).decode()
sock.sendall((f"GET {url.path} HTTP/1.1\r\nHost: {url.netloc}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"
              f"Sec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n").encode())
status = sock.recv(4096).split(b"\r\n", 1)[0]
if b" 101 " not in status:
    sys.exit(f"WebSocket handshake failed: {status!r}")
payload = json.dumps({"id": 1, "method": "Browser.close"}).encode()
mask = os.urandom(4)
sock.sendall(bytes([0x81, 0x80 | len(payload)]) + mask + bytes(b ^ mask[i % 4] for i, b in enumerate(payload)))
print("Browser.close sent")
EOF
after=${before}
for _ in $(seq 30); do
  sleep 1
  after=$(sudo docker inspect -f '{{.RestartCount}}' "${id}")
  [[ ${after} -gt ${before} ]] && break
done
sleep 3
ip=$(browser_ip)
# shellcheck disable=SC2310 # from_client is one command, so set -e being off inside it changes nothing.
version=$(from_client -s --max-time 5 "http://${ip}:9223/json/version" || true)
if [[ ${after} -gt ${before} ]] && grep -qF '"webSocketDebuggerUrl"' <<<"${version}"; then
  pass "browser restarted (restart count ${before} -> ${after}) and CDP answers again on ${ip}:9223"
else
  fail "browser did not come back (restart count ${before} -> ${after})"
fi

echo "== ${failures} failure(s)"
[[ ${failures} == 0 ]]
