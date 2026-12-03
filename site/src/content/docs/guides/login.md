---
title: Login
description: Give each person their own monitors, with a login through OpenID Connect or your reverse proxy.
---

By default, the UI has no login. Anyone who can reach it can use it, and everyone shares the same monitors. Turn
login on to give each person their own monitors and alert addresses. The app never sees a password: each person logs
in at your login server instead.

You need two things:

- **An HTTPS address for the app,** such as `https://monitor.example.com`, from a reverse proxy such as Caddy or
  Traefik.
- **A login server,** such as Authelia, Authentik, Keycloak or Pocket ID. Google works too.

Put the settings in `.env` with Docker Compose, or in `/etc/website-monitor/website-monitor.env` on Proxmox. Then run
`make up`, or `systemctl restart website-monitor` in the Linux container (LXC). Both ways to log in need these two settings:

| Setting | What it holds |
| ------- | ------------- |
| `PUBLIC_URL` | The address that people open, such as `https://monitor.example.com`. Alerts link to it. |
| `ADMIN_EMAILS` | The emails of the people who may change the monthly budget, separated by commas. They also get the budget alerts. |

If a setting is missing or wrong, the app doesn't start, and its log names the setting. A login that is half set up
would leave the UI open to everyone.

## The app logs people in

The app sends each person to the login server, and checks the answer itself with OpenID Connect. On the login
server, make a client for the app:

- **Redirect URI:** `https://monitor.example.com/auth/callback`, with your own address.
- **Scopes:** `openid` and `email`.

```sh
LOGIN=oidc
PUBLIC_URL=https://monitor.example.com
ADMIN_EMAILS=you@example.com
OIDC_ISSUER=https://auth.example.com
OIDC_CLIENT_ID=website-monitor
OIDC_CLIENT_SECRET=the-client-secret
```

The login server must confirm that each email is the person's own, with `email_verified`. Otherwise someone could set
another person's email and get their monitors. In Keycloak, turn on **Email verified** for each user, or let users
confirm their email. A login lasts 30 days. To log out, open the menu with your email at the top right.

## Your reverse proxy logs people in

The reverse proxy asks the login server about each request, and sends the person's email to the app in a header.
Authelia and Authentik work this way, and so does oauth2-proxy in front of Keycloak.

```sh
LOGIN=header
PUBLIC_URL=https://monitor.example.com
ADMIN_EMAILS=you@example.com
LOGIN_EMAIL_HEADER=Remote-Email
TRUSTED_PROXIES=192.168.1.10
```

- **`LOGIN_EMAIL_HEADER`** is the header that holds the email. Authelia sends `Remote-Email`, Authentik sends
  `X-authentik-email`, and oauth2-proxy sends `X-Forwarded-Email`.
- **`TRUSTED_PROXIES`** are the addresses of your reverse proxy, separated by commas. The app refuses requests from
  every other address, because they could put any email in the header. The refusal names the address that the app
  saw, so you can add it.

The app has no **Log out** in this mode. Log out at your login server.

## What login changes

- Each person sees only their own monitors, and sets their own alert addresses in **Settings**.
- Everyone shares the API key and the monthly budget. Only admins can change the budget.
- The first admin to log in gets the monitors and alert addresses that you made before login was on.
- The reverse proxy must pass on the original `Host` header. Caddy and Traefik do. With nginx, add
  `proxy_set_header Host $host;`, and `proxy_buffering off;` so that the live updates arrive at once.
