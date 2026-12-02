#!/bin/sh
# Starts Chromium for website-monitor-browser.service, with the flags deploy/browser/entrypoint.sh gives it under
# Docker. The comments there explain each flag.
# There is no socat: the app runs in the same container, so it reaches DevTools on 127.0.0.1:9222 directly.
# --proxy-bypass-list=<-loopback> sends even loopback to the proxy, which refuses it, so pages can't reach DevTools or
# the UI. The firewall stops Chromium itself from connecting anywhere but the proxy.
set -eu

version=$(chromium --version)
echo "chromium version: ${version}"
mkdir -p "${HOME}" "${XDG_CACHE_HOME:?}" "${XDG_CONFIG_HOME:?}"

exec xvfb-run --auto-servernum --server-args="-screen 0 1280x720x24" \
  chromium \
  --proxy-server=http://127.0.0.1:3128 \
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
