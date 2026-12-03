---
title: Troubleshooting
description: What the app's warnings mean, and where to look when something doesn't work.
---

- **"AI features are off: ANTHROPIC_API_KEY isn't set."** The app started without a key. Set it in `.env` and run
  `make up`. On Proxmox, set it in `/etc/website-monitor/website-monitor.env` and run
  `systemctl restart website-monitor`. Routine checks run without a key, but creating monitors, re-exploring and
  editing conditions need it.
- **"The browser isn't reachable."** The app can't connect to the browser. It retries every few seconds, so the banner
  may show for a moment at start-up. If it stays, check whether the browser keeps restarting, and why:

  ```sh
  docker compose --env-file .env -f deploy/compose.yaml ps
  docker compose --env-file .env -f deploy/compose.yaml logs browser
  ```

  On Proxmox, run `journalctl -u website-monitor-browser` in the Linux container (LXC).
- **"This app answers only to …"** You opened the UI at an address it doesn't know. On Proxmox, add the address to
  `UI_HOSTS`. Behind a reverse proxy, set `PUBLIC_URL`: see the [settings reference](../../reference/settings/).
