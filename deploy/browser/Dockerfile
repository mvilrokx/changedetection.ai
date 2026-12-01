FROM debian:trixie-slim

# Debian's mirrors keep only the current version of a package, so this pin must be bumped when a security update
# replaces it; until then the build fails rather than silently installing a different Chromium.
ARG CHROMIUM_VERSION=156.0.8078.114-1~deb13u1

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      chromium=${CHROMIUM_VERSION} \
      xvfb xauth socat fonts-liberation ca-certificates iproute2 curl \
 && rm -rf /var/lib/apt/lists/*

RUN useradd --uid 1000 --home-dir /tmp/home --no-create-home --shell /usr/sbin/nologin browser

# The root filesystem is read-only at runtime, so everything Chromium, Xvfb and fontconfig write goes to the /tmp tmpfs.
ENV HOME=/tmp/home \
    XDG_CACHE_HOME=/tmp/cache \
    XDG_CONFIG_HOME=/tmp/config

COPY entrypoint.sh /entrypoint.sh

USER browser
EXPOSE 9223
ENTRYPOINT ["/entrypoint.sh"]
