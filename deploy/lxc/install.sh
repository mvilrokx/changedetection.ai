#!/usr/bin/env bash
# Installs the website monitor inside a Debian 13 LXC, from an unpacked release, as root. Running it again updates the
# programs and keeps the settings and data. deploy/proxmox/website-monitor.sh runs it, and so does `update`.
# On a first install, ANTHROPIC_API_KEY in the environment goes into the settings file. Empty is allowed: the app then
# runs with AI features off.
set -euo pipefail
# The caller's locale, such as en_US.UTF-8 from pct exec, may not exist in the container, and apt's tools warn about
# it. Every Debian system has C.UTF-8.
export LC_ALL=C.UTF-8

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
lib=/usr/local/lib/website-monitor
etc=/etc/website-monitor
env_file=${etc}/website-monitor.env
services=(website-monitor-firewall website-monitor-proxy website-monitor-browser website-monitor)

info() { printf ' \e[33m...\e[0m %s\n' "$1"; }
ok() { printf ' \e[32mok\e[0m  %s\n' "$1"; }
die() {
  printf ' \e[31mERROR\e[0m %s\n' "$1" >&2
  exit 1
}

# Polls url as root, which the firewall leaves alone, for up to a minute, and stops with problem if it never answers.
wait_for() {
  local url=$1 host=$2 problem=$3
  for _ in {1..60}; do
    if curl --silent --fail --output /dev/null --max-time 2 --header "Host: ${host}" "${url}"; then return; fi
    sleep 1
  done
  die "${problem}"
}

[[ ${EUID} -eq 0 ]] || die "Run this as root inside the container."
debian=$(cat /etc/debian_version 2>/dev/null || true)
[[ ${debian} == 13* ]] || die "This needs Debian 13; /etc/debian_version says '${debian}'."

version=$(cat "${here}/VERSION")
info "Installing the website monitor ${version}"

info "Installing Chromium, its virtual display and nftables"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq --no-install-recommends \
  chromium xvfb xauth fonts-liberation ca-certificates curl nftables iproute2 >/dev/null
ok "Installed $(chromium --version || true)"

info "Turning off IPv6"
# Without /proc/sys/net/ipv6, the kernel has no IPv6 at all.
if [[ -d /proc/sys/net/ipv6 ]]; then
  install -m 0644 "${here}/sysctl.conf" /etc/sysctl.d/90-website-monitor.conf
  sysctl --quiet --load=/etc/sysctl.d/90-website-monitor.conf
  disabled=$(cat /proc/sys/net/ipv6/conf/all/disable_ipv6)
  [[ ${disabled} == 1 ]] || die "IPv6 is still on, so the browser could reach your LAN."
fi
ok "Turned off IPv6"

info "Creating a user for each part"
for user in website-monitor website-monitor-proxy website-monitor-browser; do
  if ! id -u "${user}" >/dev/null 2>&1; then
    useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "${user}"
  fi
done
ok "Created the users"

info "Installing the programs and services"
install -m 0755 "${here}/bin/website-monitor" "${here}/bin/website-monitor-proxy" /usr/local/bin/
install -d -m 0755 "${lib}"
install -m 0755 "${here}/browser.sh" "${here}/check-isolation.sh" "${lib}/"
install -m 0644 "${here}/firewall.nft" "${lib}/"
install -D -m 0644 "${here}/chromium-policies.json" /etc/chromium/policies/managed/website-monitor.json
install -m 0644 "${here}"/systemd/*.service /etc/systemd/system/
# In /usr/bin, because the shell that pct enter opens doesn't search /usr/local/bin, where releases up to v0.2.0
# put it.
install -m 0755 "${here}/update.sh" /usr/bin/update
rm -f /usr/local/bin/update
# The app's StateDirectory, made now: the proxy and Chromium hide it, and systemd won't start them while it's missing.
install -d -m 0700 -o website-monitor -g website-monitor /var/lib/website-monitor
ok "Installed the programs and services"

if [[ ! -f ${env_file} ]]; then
  info "Writing the settings"
  addresses=$(hostname -I)
  ip=${addresses%% *}
  host=$(hostname)
  install -d -m 0750 -g website-monitor "${etc}"
  install -m 0640 -g website-monitor /dev/null "${env_file}"
  cat >"${env_file}" <<EOF
# Your Claude API key, from https://console.anthropic.com/settings/keys. Without it the app runs, but AI features are
# off. After a change: systemctl restart website-monitor
ANTHROPIC_API_KEY=${ANTHROPIC_API_KEY:-}

# The names or addresses you open the UI at, separated by commas. localhost always works. If the container's address
# changes, add the new one here.
UI_HOSTS=${ip},${host}

# Login is off, so anyone on your network can use the UI. To give each person their own monitors, see "Login" in
# https://github.com/mvilrokx/changedetection.ai#login. It needs PUBLIC_URL, ADMIN_EMAILS and LOGIN, plus the
# settings for that kind of login.
# LOGIN=oidc
# PUBLIC_URL=https://monitor.example.com
# ADMIN_EMAILS=you@example.com
EOF
  ok "Wrote ${env_file}"
fi

info "Starting the services"
systemctl daemon-reload
systemctl enable --quiet "${services[@]}"
systemctl restart "${services[@]}"
wait_for http://127.0.0.1:9222/json/version 127.0.0.1:9222 \
  "Chromium didn't start. See: journalctl -u website-monitor-browser. If it says \"No usable sandbox\", \
the host blocks the user namespaces Chromium's sandbox needs; check that the container has nesting on."
wait_for http://127.0.0.1:9999/ localhost:9999 "The app didn't start. See: journalctl -u website-monitor"
ok "Started the services"

info "Checking the browser's isolation"
if ! "${lib}/check-isolation.sh"; then
  systemctl stop website-monitor-browser
  die "An isolation check failed, so the browser is stopped. Fix the failure, then run: update"
fi
ok "The browser is walled in"

# Last, so that update finds no version after a failed install, and installs in full again.
install -m 0644 "${here}/VERSION" "${lib}/VERSION"

addresses=$(hostname -I)
ok "The website monitor ${version} runs at http://${addresses%% *}:9999"
