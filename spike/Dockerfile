FROM python:3.12-slim-trixie

# xvfb + xauth give Chromium a virtual display, so it can run visibly instead of headless.
RUN apt-get update \
 && apt-get install -y --no-install-recommends chromium xvfb xauth fonts-liberation \
 && rm -rf /var/lib/apt/lists/*

# Chromium's own sandbox needs privileges a container doesn't grant, so the container is the sandbox instead.
RUN printf '#!/bin/sh\nexec /usr/bin/chromium --no-sandbox "$@"\n' > /usr/local/bin/chromium-in-container \
 && chmod +x /usr/local/bin/chromium-in-container
ENV CHROME_PATH=/usr/local/bin/chromium-in-container \
    PYTHONUNBUFFERED=1

WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY cdp_browser.py explore.py routine_check.py ./

RUN useradd --create-home --uid 1000 checker && mkdir /out && chown checker /out
USER checker

ENTRYPOINT ["xvfb-run", "--auto-servernum", "--server-args=-screen 0 1280x720x24", "python"]
CMD ["explore.py"]
