#!/bin/sh
set -eu

mkdir -p "$HOME" "$XDG_CACHE_HOME" "$XDG_CONFIG_HOME"

# The container is only on the sandbox network, so its first address is the sandbox one.
sandbox_ip=$(hostname -i)
sandbox_ip=${sandbox_ip%% *}

# Chromium ignores --remote-debugging-address and binds DevTools to loopback, so socat exposes it on the sandbox
# address alone, never on 0.0.0.0.
socat "TCP-LISTEN:9223,bind=${sandbox_ip},fork,reuseaddr" TCP:127.0.0.1:9222 &

# Headed under Xvfb is the configuration the spike validated. xvfb-run exits when Chromium does, so the container ends
# with it and the restart policy starts a fresh one.
# --proxy-bypass-list=<-loopback> sends even loopback to the proxy, which refuses it, so pages can't reach DevTools.
exec xvfb-run --auto-servernum --server-args="-screen 0 1280x720x24" \
  chromium \
  --no-sandbox \
  --proxy-server=http://proxy:3128 \
  '--proxy-bypass-list=<-loopback>' \
  --webrtc-ip-handling-policy=disable_non_proxied_udp \
  --remote-debugging-port=9222 \
  --user-data-dir=/tmp/profile \
  --no-first-run \
  --no-default-browser-check \
  --window-size=1280,720 \
  about:blank
