#!/usr/bin/env bash
# Checks what `update` does in each case, by running deploy/lxc/update.sh in a Debian 13 container. Stand-ins replace
# GitHub, apt and systemd: they log their calls and answer as each case needs. Run it from anywhere:
#   deploy/tests/update.sh
set -euo pipefail

src=$(cd "$(dirname "$0")/../lxc" && pwd)
stubs=$(mktemp -d)
trap 'rm -rf "${stubs}"' EXIT
failures=0

# curl answers the latest-release lookup with $LATEST, serves a release whose install.sh only logs, and says
# DevTools is up.
cat >"${stubs}/curl" <<'EOF'
#!/bin/bash
echo "curl $*" >>/tmp/calls
case "$*" in
  *--head*) printf 'https://github.com/owner/repo/releases/tag/%s' "${LATEST}" ;;
  *.tar.gz*)
    mkdir -p /tmp/release/website-monitor
    printf '#!/bin/sh\necho "install.sh ran" >>/tmp/calls\n' >/tmp/release/website-monitor/install.sh
    chmod +x /tmp/release/website-monitor/install.sh
    tar -cz -C /tmp/release website-monitor
    ;;
esac
EOF
# The installed Chromium's version is in /tmp/chromium-version. Installing with --only-upgrade sets it to
# $CHROMIUM_FIX, when a fix is available.
cat >"${stubs}/dpkg-query" <<'EOF'
#!/bin/bash
cat /tmp/chromium-version
EOF
cat >"${stubs}/apt-get" <<'EOF'
#!/bin/bash
echo "apt-get $*" >>/tmp/calls
if [[ $* == *--only-upgrade* && -n ${CHROMIUM_FIX:-} ]]; then echo "${CHROMIUM_FIX}" >/tmp/chromium-version; fi
EOF
cat >"${stubs}/systemctl" <<'EOF'
#!/bin/bash
echo "systemctl $*" >>/tmp/calls
EOF
chmod +x "${stubs}"/*

# run_case prints update's output and then the logged calls. It sets the installed version (none when empty), the
# latest release, a Chromium fix (none when empty) and the isolation check's exit status.
run_case() {
  local installed=$1 latest=$2 fix=$3 isolation=$4
  sudo docker run --rm -v "${src}:/src:ro" -v "${stubs}:/stubs:ro" \
    -e INSTALLED="${installed}" -e LATEST="${latest}" -e CHROMIUM_FIX="${fix}" -e ISOLATION="${isolation}" \
    debian:trixie bash -c '
      export PATH=/stubs:$PATH
      lib=/usr/local/lib/website-monitor
      mkdir -p "${lib}"
      [[ -n ${INSTALLED} ]] && echo "${INSTALLED}" >"${lib}/VERSION"
      printf "#!/bin/sh\necho check-isolation >>/tmp/calls\nexit %s\n" "${ISOLATION}" >"${lib}/check-isolation.sh"
      chmod +x "${lib}/check-isolation.sh"
      echo 150.0 >/tmp/chromium-version
      touch /tmp/calls
      bash /src/update.sh 2>&1
      echo "exit=$?"
      echo "--- calls"
      cat /tmp/calls'
}

expect() {
  local name=$1 out=$2
  shift 2
  local want
  for want in "$@"; do
    if [[ ${want} == '!'* ]]; then
      if grep -qF -- "${want#!}" <<<"${out}"; then
        echo "FAIL  ${name}: unexpected ${want#!}"
        failures=$((failures + 1))
      fi
    elif ! grep -qF -- "${want}" <<<"${out}"; then
      echo "FAIL  ${name}: missing ${want}"
      failures=$((failures + 1))
    fi
  done
  echo "done  ${name}"
}

out=$(run_case v1.2.0 v1.2.0 "" 0)
expect "current, Chromium has no fix" "${out}" \
  "Already on v1.2.0" "Chromium 150.0 is up to date" "exit=0" \
  "apt-get install -y -qq --only-upgrade chromium" '!install.sh ran' '!systemctl restart' '!.tar.gz'

out=$(run_case v1.2.0 v1.2.0 150.1 0)
expect "current, Chromium has a fix" "${out}" \
  "Updated Chromium from 150.0 to 150.1" "exit=0" \
  "systemctl restart website-monitor-browser" "check-isolation" '!install.sh ran' \
  '!systemctl restart website-monitor-proxy' '!systemctl restart website-monitor website'

out=$(run_case v1.1.0 v1.2.0 "" 0)
expect "an older version" "${out}" \
  "Updating from v1.1.0 to v1.2.0" "releases/download/v1.2.0/website-monitor_linux_" "install.sh ran" "exit=0" \
  '!--only-upgrade'

out=$(run_case "" v1.2.0 "" 0)
expect "no version recorded" "${out}" "Updating to v1.2.0" "install.sh ran" "exit=0"

out=$(run_case v1.2.0 v1.2.0 150.1 1)
expect "an isolation check fails after a Chromium fix" "${out}" \
  "systemctl stop website-monitor-browser" '!exit=0'

if ((failures > 0)); then
  echo "${failures} check(s) failed."
  exit 1
fi
echo "Every check passed."
