---
title: Settings
description: Every setting the app reads, where it goes, and how to apply a change.
---

The settings are in one file, which holds secrets such as the API key:

- **Docker Compose:** `.env` in the repository. After a change, run `make up`. `docker compose restart` doesn't read
  `.env` again.
- **Proxmox:** `/etc/website-monitor/website-monitor.env` in the Linux container (LXC). After a change, run
  `systemctl restart website-monitor`.

If a setting is wrong, the app doesn't start, and its log names the setting.

## Both installs

| Setting | What it holds |
| --- | --- |
| `ANTHROPIC_API_KEY` | Your Claude API key, from <https://console.anthropic.com/settings/keys>. Without it, the app runs, but creating monitors, re-exploring and editing conditions are off. |
| `PUBLIC_URL` | The address that people open the app at through a reverse proxy, such as `https://monitor.example.com`. The UI answers to it, and alerts link to it. A login needs it. |

## Docker Compose only

| Setting | What it holds |
| --- | --- |
| `PORT` | The port of the UI, on 127.0.0.1 only. The default is 9999. |
| `PROXY_DENY_CIDRS` | Addresses that the browser's proxy refuses, besides the private ones. On a host with a public IP, set it to that address, such as `203.0.113.7/32`. |

## Proxmox only

| Setting | What it holds |
| --- | --- |
| `UI_HOSTS` | The names or addresses that you open the UI at, without a port, separated by commas. The installer sets the container's own. `localhost` always works. |

## Login

These settings are off until you set `LOGIN`. The [Login guide](../../guides/login/) shows how to set them up.

| Setting | What it holds |
| --- | --- |
| `LOGIN` | `off`, the default, `oidc` or `header`. |
| `ADMIN_EMAILS` | The emails of the people who may change the monthly budget, separated by commas. They also get the budget alerts. |
| `OIDC_ISSUER` | With `LOGIN=oidc`: the address of the login server, such as `https://auth.example.com`. |
| `OIDC_CLIENT_ID` | With `LOGIN=oidc`: the ID of the app's client at the login server. |
| `OIDC_CLIENT_SECRET` | With `LOGIN=oidc`: the secret of that client. |
| `LOGIN_EMAIL_HEADER` | With `LOGIN=header`: the header in which your reverse proxy sends the person's email, such as `Remote-Email`. |
| `TRUSTED_PROXIES` | With `LOGIN=header`: the addresses of your reverse proxy, separated by commas, such as `192.168.1.10` or `10.0.0.0/24`. |
