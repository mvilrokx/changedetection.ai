FROM debian:trixie-slim

# Unpinned on purpose: Debian's mirrors carry only the current chromium, and a rebuild should pick up its security
# fixes. The version this build got is recorded for the entrypoint to print.
# No curl, ss or other test tools: this container loads untrusted pages, and deploy/tests/isolation.sh runs its checks
# from containers that share its network namespace.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      chromium \
      xvfb xauth socat fonts-liberation ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && chromium --version > /etc/chromium-version

RUN useradd --uid 1000 --home-dir /tmp/home --no-create-home --shell /usr/sbin/nologin browser

# The root filesystem is read-only at runtime, so everything Chromium, Xvfb and fontconfig write goes to the /tmp tmpfs.
ENV HOME=/tmp/home \
    XDG_CACHE_HOME=/tmp/cache \
    XDG_CONFIG_HOME=/tmp/config

# Managed policies cut background traffic that the --disable-* flags leave on, so the proxy log is mostly page traffic:
# - ComponentUpdatesEnabled=false stops the optimization-guide model downloads (edgedl.me.gvt1.com and
#   optimizationguide-pa.googleapis.com). Chromium still sends its update check to update.googleapis.com.
# - BrowserNetworkTimeQueriesEnabled=false stops the network time query to clients2.google.com.
# Nothing turns off the sign-in check to accounts.google.com/ListAccounts at start-up.
COPY policies.json /etc/chromium/policies/managed/policies.json

COPY entrypoint.sh /entrypoint.sh

# The browser user above, by number, because a runtime checking that the user isn't root can't resolve a name.
USER 1000
EXPOSE 9223
ENTRYPOINT ["/entrypoint.sh"]
