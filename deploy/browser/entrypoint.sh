#!/bin/sh
set -eu

chromium_version=$(cat /etc/chromium-version)
echo "chromium version: ${chromium_version}"
# The Dockerfile sets these.
mkdir -p "${HOME}" "${XDG_CACHE_HOME:?}" "${XDG_CONFIG_HOME:?}"

# The container is only on the sandbox network, so its first address is the sandbox one.
sandbox_ip=$(hostname -i)
sandbox_ip=${sandbox_ip%% *}

# Chromium ignores --remote-debugging-address and binds DevTools to loopback, so socat exposes it on the sandbox
# address alone, never on 0.0.0.0.
socat "TCP-LISTEN:9223,bind=${sandbox_ip},fork,reuseaddr" TCP:127.0.0.1:9222 &

# Headed under Xvfb is the configuration the spike validated. xvfb-run exits when Chromium does, so the container ends
# with it and the restart policy starts a fresh one.
# --proxy-bypass-list=<-loopback> sends even loopback to the proxy, which refuses it, so pages can't reach DevTools.
# There is no --no-sandbox: Chromium's namespace sandbox runs, using the seccomp profile that compose.yaml sets.
# The --disable-*/--no-pings flags, with the managed policies in the Dockerfile, cut down Chromium's own background
# calls to Google. Two remain that nothing turns off (accounts.google.com/ListAccounts and an update check to
# update.googleapis.com), so not every Google host in the proxy log comes from a page.
# Several sessions run at once, each in its own window. Without the three backgrounding flags Chromium treats a
# covered window as hidden: it slows its timers and drops its clicks.
exec xvfb-run --auto-servernum --server-args="-screen 0 1280x720x24" \
  chromium \
  --proxy-server=http://172.30.0.2:3128 \
  '--proxy-bypass-list=<-loopback>' \
  --webrtc-ip-handling-policy=disable_non_proxied_udp \
  --remote-debugging-port=9222 \
  --user-data-dir=/tmp/profile \
  --no-first-run \
  --no-default-browser-check \
  --disable-background-networking \
  --disable-component-update \
  --disable-sync \
  --disable-default-apps \
  --no-pings \
  --disable-backgrounding-occluded-windows \
  --disable-renderer-backgrounding \
  --disable-background-timer-throttling \
  --window-size=1280,720 \
  about:blank
