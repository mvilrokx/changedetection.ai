#!/usr/bin/env bash
# Checks the walls around the browser inside the LXC, as deploy/tests/isolation.sh does under Docker. install.sh runs
# it after each install or update; run it again any time, as root. It exits non-zero if any check fails.
# The checks run curl as the browser's and the proxy's users, so the firewall treats them as it treats Chromium and
# the proxy.
set -euo pipefail

failures=0
pass() { printf '  ok    %s\n' "$1"; }
fail() {
  printf '  FAIL  %s\n' "$1"
  failures=$((failures + 1))
}

# The status the proxy answers for url, as the browser's user asks it.
via_proxy() {
  runuser -u website-monitor-browser -- curl --proxy http://127.0.0.1:3128 --silent --output /dev/null \
    --max-time 15 --write-out '%{http_code}' "$1" || true
}

# Checks that user can't connect to url without the proxy.
check_blocked() {
  local user=$1 url=$2 what=$3
  if runuser -u "${user}" -- curl --noproxy '*' --silent --output /dev/null --max-time 5 "${url}"; then
    fail "${what}: connected"
  else
    pass "${what}: blocked"
  fi
}

check_status() {
  local url=$1 want=$2 what=$3 got
  got=$(via_proxy "${url}")
  if [[ ${got} == "${want}" ]]; then pass "${what}: ${got}"; else fail "${what}: got ${got}, want ${want}"; fi
}

routes=$(ip -4 route show default)
gateway=$(awk '{ print $3; exit }' <<<"${routes}")

echo "The browser, without the proxy:"
check_blocked website-monitor-browser http://127.0.0.1:9999/ "the UI"
check_blocked website-monitor-browser https://example.com/ "the internet"
if [[ -n ${gateway} ]]; then
  check_blocked website-monitor-browser "http://${gateway}/" "the LAN (the gateway, ${gateway})"
fi

echo "The browser, through the proxy:"
check_status https://example.com/ 200 "a public site"
check_status http://127.0.0.1:9999/ 403 "the UI"
check_status http://127.0.0.1:9222/json/version 403 "DevTools"
if [[ -n ${gateway} ]]; then
  check_status "http://${gateway}/" 403 "the LAN (the gateway, ${gateway})"
fi

echo "The proxy:"
check_blocked website-monitor-proxy http://127.0.0.1:9999/ "the UI"
check_blocked website-monitor-proxy http://127.0.0.1:9222/json/version "DevTools"

echo "Files and addresses:"
for path in /etc/website-monitor/website-monitor.env /var/lib/website-monitor; do
  if runuser -u website-monitor-browser -- test -r "${path}"; then
    fail "the browser's user can read ${path}"
  else
    pass "the browser's user can't read ${path}"
  fi
done
ipv6=$(ip -6 addr show scope global)
if [[ -z ${ipv6} ]]; then pass "no public IPv6 address"; else fail "the container has an IPv6 address: ${ipv6}"; fi

if ((failures > 0)); then
  echo "${failures} isolation check(s) failed."
  exit 1
fi
echo "Every isolation check passed."
