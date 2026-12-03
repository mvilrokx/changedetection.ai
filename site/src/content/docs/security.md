---
title: Security
description: The walls around the browser, who can use the UI, and what leaves your computer.
---

The browser opens pages that you don't control, and any of them could be hostile. Such a page could run harmful code,
or even take over Chromium through a bug. Walls around the browser make sure that such a page still reaches nothing
but public websites.

![Diagram of the walls around a hostile page. The page runs inside Chromium's sandbox, inside the browser container, inside a sandbox network. Its only way out is a proxy, which lets it reach public websites and refuses your network. The app drops its connections, and Chromium's sandbox keeps it from your machine.](../../assets/security-light.svg)
![Diagram of the walls around a hostile page. The page runs inside Chromium's sandbox, inside the browser container, inside a sandbox network. Its only way out is a proxy, which lets it reach public websites and refuses your network. The app drops its connections, and Chromium's sandbox keeps it from your machine.](../../assets/security-dark.svg)

The picture shows the walls with Docker Compose. On Proxmox, separate Linux users, a firewall rule and systemd's
sandbox settings do the same job: see [Install on Proxmox](../install/proxmox/#the-walls-on-proxmox).

| What a hostile page might try | What stops it |
| --- | --- |
| Reach your router, a file server or another device on your network | The browser's network has no route out. Its only way out is a proxy, which allows ports 80 and 443 to public addresses only. |
| Reach a cloud provider's metadata service, which can hand out the server's credentials | The same proxy. These services have private addresses. |
| Use the app's UI, for example to change your monitors | The app drops every connection from the browser's network. |
| Read your API key or your data | Only the app has them. The browser runs in a container of its own, which can't read the app's files. |
| Break out of the browser onto your machine | Chromium's own sandbox. Behind it, the browser's container runs without root, with a read-only file system and a filter on the system calls it can make. |
| Trick Claude with text on the page | Claude can act only in the browser, which has no secrets. The browser stays on the site you asked about: when a page leaves it, the app sends the tab back. |

`deploy/tests/isolation.sh` tests these walls with Docker Compose. On Proxmox, `check-isolation.sh` tests them after
each install, and after each Chromium update.

## Who can use the UI

By default, the UI has no login.

- With Docker Compose, it listens on 127.0.0.1 only, so only your own computer can reach it.
- On Proxmox, anyone on your local network can reach it, at the addresses in `UI_HOSTS`.

With a [login](../guides/login/), each person needs one, and sees only their own monitors. A request for someone
else's monitor gets the same answer as one for a monitor that doesn't exist.

Either way, the UI answers only requests addressed to its own names. So a website can't reach it through a DNS name
that points at your computer. The UI also refuses changes that other websites send.

## What leaves your computer

- **To Claude:** your questions, the text of the pages that it reads, and screenshots while it explores.
- **To your notification services:** the alerts.
- **To GitHub, once a day:** one request for the newest version number. It holds nothing about your monitors.
- **To the websites that you watch:** the visits, from your address, like any other visitor's.

## Limits

- Chromium's sandbox holds only while Chromium has its latest security fixes. On Proxmox, run `update`. With Docker
  Compose, rebuild the browser image: see [Stop and update](../install/docker/#stop-and-update).
- On Proxmox there is one wall fewer. The browser runs as a user of its own, in the same Linux container (LXC) as the
  app. A page
  that escapes Chromium's sandbox then needs a second bug, which makes it root, before it can read the API key.
