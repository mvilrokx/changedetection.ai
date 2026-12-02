#!/usr/bin/env bash
# Updates the website monitor to the newest release, keeping its settings and data. install.sh installs this as
# /usr/bin/update, so `update` runs it in a shell from pct enter, and so does `pct exec <id> -- update`.
set -euo pipefail

repo=mvilrokx/changedetection.ai

[[ ${EUID} -eq 0 ]] || {
  echo "Run update as root." >&2
  exit 1
}
arch=$(dpkg --print-architecture)
dir=$(mktemp -d)
trap 'rm -rf "${dir}"' EXIT
curl --fail --silent --show-error --location \
  "https://github.com/${repo}/releases/latest/download/website-monitor_linux_${arch}.tar.gz" \
  | tar -xz -C "${dir}"
"${dir}/website-monitor/install.sh"
