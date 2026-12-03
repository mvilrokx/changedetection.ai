---
title: Install on Proxmox
description: Run the monitor in a Linux container on Proxmox, without Docker, with one command.
---

The monitor can run in a Linux container (LXC) on Proxmox, without Docker. One command creates the container and
installs everything, in the style of the [community-scripts.org](https://community-scripts.org/) scripts. Run it as
root in the Proxmox shell:

```sh
bash -c "$(curl -fsSL https://raw.githubusercontent.com/mvilrokx/changedetection.ai/main/deploy/proxmox/website-monitor.sh)"
```

It asks whether to keep the default settings or change them, and asks for your Claude API key. The defaults are 2 CPU
cores, 3 GB of memory, an 8 GB disk and an automatic address on `vmbr0`. The script then does these steps:

1. It creates an unprivileged Debian 13 container with nesting on, because Chromium's sandbox needs it.
2. It downloads the newest release from GitHub and runs its `install.sh` in the container.
3. It prints the address to open, such as `http://192.168.1.50:9999`.

Without a login, anyone on your local network can use the UI. To turn on a login, see [Login](../../guides/login/).

## Run it

- **Settings:** `/etc/website-monitor/website-monitor.env` in the container holds the API key and `UI_HOSTS`, the
  addresses the UI answers to. After a change, run `systemctl restart website-monitor`. The
  [settings reference](../../reference/settings/) lists them all.
- **A new address:** if the container's address changes, the UI answers "This app answers only to …". Add the new
  address to `UI_HOSTS`, or give the container a fixed address, for example with a reservation in your router.
- **Updates:** in the Proxmox shell, run `pct exec 102 -- update`, with your container's number in place of 102. It
  installs the newest release and keeps your settings and data. If you already have the newest release, it only
  installs Chromium's security fixes, and restarts just the browser for them.
- **Data:** the database and screenshots are in `/var/lib/website-monitor`. A Proxmox backup of the container
  includes them.
- **Logs:** `journalctl -u website-monitor`, and `-u website-monitor-browser` or `-u website-monitor-proxy` for the
  other two services.

## The walls on Proxmox

Without Docker, the LXC keeps the browser apart from the app and your network in other ways:

- A firewall rule lets Chromium's user connect to the proxy and nothing else. The proxy refuses private addresses.
- The app, the proxy and Chromium run as separate users. The browser's user can't read the API key or the data.
- systemd's sandbox settings take the place of the Docker containers' hardening.
- IPv6 is off. On many home networks, devices have public IPv6 addresses, which the proxy would allow.

`/usr/local/lib/website-monitor/check-isolation.sh` tests each wall, and the installer runs it after each install and
update. Compared with Docker, there is one layer fewer. An exploit that escapes Chromium's sandbox lands as the
browser's user, in the same LXC as the app. To read the API key, it then needs a second exploit for root.
