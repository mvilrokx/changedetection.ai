#!/usr/bin/env bash
# Updates the website monitor to the newest release, keeping its settings and data. install.sh installs this as
# /usr/bin/update, so `update` runs it in a shell from pct enter, and so does `pct exec <id> -- update`. When the newest
# release is already installed, it only installs Chromium's security fixes, and restarts just the browser for them.
set -euo pipefail
# The caller's locale, such as en_US.UTF-8 from pct exec, may not exist in the container, and apt's tools warn about
# it. Every Debian system has C.UTF-8.
export LC_ALL=C.UTF-8

repo=mvilrokx/changedetection.ai
lib=/usr/local/lib/website-monitor

die() {
  echo "$1" >&2
  exit 1
}

[[ ${EUID} -eq 0 ]] || die "Run update as root."

# GitHub redirects the latest release to its page, whose address ends in the release's tag, such as v0.2.2.
page=$(curl --fail --silent --show-error --head --output /dev/null --write-out '%{redirect_url}' \
  "https://github.com/${repo}/releases/latest")
latest=${page##*/}
[[ ${latest} == v* ]] || die "Couldn't find the newest release at https://github.com/${repo}/releases."
# install.sh records the version as its last step, so a failed install is tried again in full.
installed=$(cat "${lib}/VERSION" 2>/dev/null || true)

if [[ ${installed} == "${latest}" ]]; then
  echo "Already on ${latest}. Checking Chromium for security fixes."
  before=$(dpkg-query --show --showformat='${Version}' chromium)
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq --only-upgrade chromium >/dev/null
  after=$(dpkg-query --show --showformat='${Version}' chromium)
  if [[ ${after} == "${before}" ]]; then
    echo "Chromium ${after} is up to date. Nothing else to do."
    exit 0
  fi
  echo "Updated Chromium from ${before} to ${after}. Restarting the browser."
  systemctl restart website-monitor-browser
  started=false
  for _ in {1..60}; do
    if curl --silent --fail --output /dev/null --max-time 2 http://127.0.0.1:9222/json/version; then
      started=true
      break
    fi
    sleep 1
  done
  [[ ${started} == true ]] || die "Chromium didn't start again. See: journalctl -u website-monitor-browser"
  if ! "${lib}/check-isolation.sh"; then
    systemctl stop website-monitor-browser
    die "An isolation check failed, so the browser is stopped. Fix the failure, then run: update"
  fi
  echo "Done: the browser runs Chromium ${after}."
  exit 0
fi

if [[ -n ${installed} ]]; then
  echo "Updating from ${installed} to ${latest}."
else
  echo "Updating to ${latest}."
fi
arch=$(dpkg --print-architecture)
dir=$(mktemp -d)
trap 'rm -rf "${dir}"' EXIT
curl --fail --silent --show-error --location \
  "https://github.com/${repo}/releases/download/${latest}/website-monitor_linux_${arch}.tar.gz" \
  | tar -xz -C "${dir}"
"${dir}/website-monitor/install.sh"
