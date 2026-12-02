<!-- The title is the project's name, so it comes before the first paragraph spells out AI. -->
<!-- vale PlainLanguage.Acronyms = NO -->
# AI website monitor
<!-- vale PlainLanguage.Acronyms = YES -->

A self-hosted web app that uses artificial intelligence (AI) to watch web pages for you. You ask a plain-language
question about a page, such as "Is this product in stock?". Claude explores the page once in a locked-down Chromium
and writes a recipe. Scheduled checks then run the recipe without a model. When the answer changes, the app sends you a
notification. It runs with Docker Compose on `localhost:9999`, or in a container on Proxmox: see
[On Proxmox](#on-proxmox).

## How it works

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/architecture-dark.svg">
  <img src="docs/architecture.svg" width="1040"
    alt="Diagram of the parts. Your web browser uses the app, which holds the secrets. The app asks the Claude API
    to explore pages and judge changes, sends notifications, and drives Chromium. Chromium sits in a sandbox network
    and reaches websites only through a proxy. The app drops connections from the sandbox, and the proxy refuses
    private addresses.">
</picture>

1. You ask a question in the UI. The explorer sends it to Claude Opus 5.5.
2. Claude picks browser actions, such as a click. The app carries out each action in Chromium and sends back the page
   text and a screenshot. At the end, Claude reports a recipe: the page to load and a short script that reads the
   answer.
3. The scheduler runs the recipe in Chromium, without AI. After two failed runs, Claude explores the page again and
   repairs the recipe.
4. When the text that the recipe reads changes, a second run confirms it. Then the judge asks Claude Haiku 5.5 what
   the change means.
5. When the answer changes in the way you asked about, the notifier sends you an alert.

Every call to Claude passes the budget gate first. With Docker Compose, the app, Chromium and the proxy are three
containers. On Proxmox, they're three services in one container, and Linux users and a firewall rule make the walls.

## Pages behind a login

The app doesn't monitor pages that you must sign in to see, and that's on purpose. When Claude finds a login page, it
stops and reports that the page needs a login. It never signs in. These are the reasons:

- **Your session would be at risk.** To stay signed in, the app would keep the site's session cookies, which work like
  your password. They would be in the browser while it runs that site's pages, so an exploit in one of those pages
  could steal them.
- **Automatic sign-in rarely works.** Most sites with accounts use two-factor codes, CAPTCHAs or bot checks on their
  login page. To sign in yourself instead, you would need a live view of the locked-down browser. You would also have
  to sign in again each time the session ends.
- **Many logins go through another site,** such as "Sign in with Google". The browser stays on the site that you ask
  about, so it can't follow them.
- **Your personal data would go to Claude.** Pages behind a login often show it, and the app sends page text and
  screenshots to Claude.

## Requirements

- Docker 28 or newer, with Compose: Docker Desktop on Mac or Windows, Docker Engine on Linux. The browser's network
  isolation relies on an option that older versions don't have.
- About 3 GB of free memory. The browser container may use up to 2 GB.
- A Claude API key.

On Linux, run the commands below with `sudo` unless your user is in the `docker` group.

## Set up

```sh
cp .env.example .env
```

Then open `.env` and set `ANTHROPIC_API_KEY`. Git ignores `.env`, and only the app container gets the key.

## Run

```sh
make up
```

Then open <http://localhost:9999>. The first build takes a few minutes.

`make up` runs `docker compose --env-file .env -f deploy/compose.yaml up -d --build`. Keep the `--env-file .env` if you
run it by hand: without it, Compose looks for `.env` next to `compose.yaml` and ignores `PORT` and `PROXY_DENY_CIDRS`.

To use another port, set `PORT` in `.env` and run `make up` again.

## Stop and update

```sh
make down              # stops and removes the containers; your data stays in its volume
git pull && make up    # rebuilds and restarts with the new code
```

- Don't add `-v` to `docker compose down`: it deletes the data volume.
- After you change `.env`, run `make up`. `docker compose restart` doesn't read `.env` again.
- The browser image installs the newest Chromium when it's built, but Docker reuses that step from its cache. To get
  Chromium's latest security fixes, rebuild it without the cache:

  ```sh
  docker compose --env-file .env -f deploy/compose.yaml build --no-cache browser && make up
  ```

## Where your data lives

Everything the app keeps is in the Docker volume `monitor_data`, mounted at `/data` in the app container: the SQLite
database `monitor.db` and the `screenshots/` directory. To back it up, stop the app so the database is consistent,
archive the volume, and start it again:

```sh
docker compose --env-file .env -f deploy/compose.yaml stop app
docker run --rm -v monitor_data:/data -v "$PWD":/backup alpine tar czf /backup/monitor-data.tgz -C /data .
make up
```

To restore, run these commands:

```sh
make down
docker run --rm -v monitor_data:/data -v "$PWD":/backup alpine tar xzf /backup/monitor-data.tgz -C /data
make up
```

## On Proxmox

The monitor can also run in a Linux container (LXC) on Proxmox, without Docker. One command creates the container
and installs everything, in the style of the [community-scripts.org](https://community-scripts.org/) scripts. Run it
as root in the Proxmox shell:

```sh
bash -c "$(curl -fsSL https://raw.githubusercontent.com/mvilrokx/changedetection.ai/main/deploy/proxmox/website-monitor.sh)"
```

It asks whether to keep the default settings or change them, and asks for your Claude API key. The defaults are 2 CPU
cores, 3 GB of memory, an 8 GB disk and an automatic address on `vmbr0`. The script then does these steps:

1. It creates an unprivileged Debian 13 container with nesting on, because Chromium's sandbox needs it.
2. It downloads the newest release from GitHub and runs its `install.sh` in the container.
3. It prints the address to open, such as `http://192.168.1.50:9999`.

The UI has no login, so anyone on your local network can use it.

- **Settings:** `/etc/website-monitor/website-monitor.env` in the container holds the API key and `UI_HOSTS`, the
  addresses the UI answers to. After a change, run `systemctl restart website-monitor`.
- **A new address:** if the container's address changes, the UI answers "This app answers only to …". Add the new
  address to `UI_HOSTS`, or give the container a fixed address, for example with a reservation in your router.
- **Updates:** in the Proxmox shell, run `pct exec 102 -- update`, with your container's number in place of 102. It
  installs the newest release and keeps your settings and data. If you already have the newest release, it only
  installs Chromium's security fixes, and restarts just the browser for them.
- **Data:** the database and screenshots are in `/var/lib/website-monitor`. A Proxmox backup of the container
  includes them.
- **Logs:** `journalctl -u website-monitor`, and `-u website-monitor-browser` or `-u website-monitor-proxy` for the
  other two services.

The container builds the same walls around the browser as Docker does, from Linux parts:

- A firewall rule lets Chromium's user connect to the proxy and nothing else. The proxy refuses private addresses.
- The app, the proxy and Chromium run as separate users. The browser's user can't read the API key or the data.
- systemd's sandbox settings take the place of the containers' hardening.
- IPv6 is off. On many home networks, devices have public IPv6 addresses, which the proxy would allow.

`/usr/local/lib/website-monitor/check-isolation.sh` tests each wall, and the installer runs it after each install and
update. Compared with Docker, there is one layer fewer. An exploit that escapes Chromium's sandbox lands as the
browser's user, in the same container as the app. To read the API key, it then needs a second exploit for root.

To publish a release, push a tag such as `v0.1.0`. The release workflow then builds the archives that the installer
and `update` download.

## On a machine with a public IP

On a VPS, or any host whose own address is public, set `PROXY_DENY_CIDRS` in `.env` to that address, for example
`PROXY_DENY_CIDRS=203.0.113.7/32`. The browser's proxy lets pages reach any public address. Without this setting, a
page could reach the host's own web services through the proxy. A laptop behind a home router doesn't need it.

To use the UI on a server, tunnel to it over SSH instead of publishing the port: `ssh -L 9999:localhost:9999 server`.
Then open <http://localhost:9999> on your own machine.

## Optional: gVisor on Linux

gVisor runs the browser on its own kernel. An exploit that escapes Chromium's sandbox must then also escape gVisor
before it reaches the host's kernel. To use it:

1. Install `runsc` (<https://gvisor.dev/docs/user_guide/install/>).
2. Run `sudo runsc install`.
3. Reload Docker with `sudo systemctl reload docker`.
4. Start with the override:

   ```sh
   docker compose --env-file .env -f deploy/compose.yaml -f deploy/compose.gvisor.yaml up -d --build
   ```

gVisor costs CPU time. On a 2-CPU VPS without KVM, checks took 2.5 to 3.5 times as long. A heavy product page took
27 s instead of 11 s, which is close to the 30 s page-load limit. The measurements are in `docs/skeleton-results.md`.

## Troubleshooting

- **"AI features are off: ANTHROPIC_API_KEY isn't set."** The app started without a key. Set it in `.env` and run
  `make up`. Routine checks run without a key, but creating monitors, re-exploring and editing conditions need it.
- **"The browser isn't reachable."** The app can't connect to the browser container. It retries every few seconds,
  so the banner may show for a moment at start-up. If it stays, check whether the browser keeps restarting, and why:

  ```sh
  docker compose --env-file .env -f deploy/compose.yaml ps
  docker compose --env-file .env -f deploy/compose.yaml logs browser
  ```

## Security

Web pages run in the `browser` container, and several layers hold them there. Chromium's own sandbox is on. The
container is non-root and read-only, with a restrictive seccomp profile. Its network has no route out. Its only way out
is a proxy that allows ports 80 and 443 to public addresses only. As a result, pages can't reach your machine, your
local area network (LAN) or the metadata services of cloud providers. The app drops every connection from the browser's
network, so a compromised browser can't use the UI. The app is the only container with secrets: the API key, and the
notification URLs in its database. The UI has no login. It listens on 127.0.0.1 only. It answers only requests
addressed to `localhost` or `127.0.0.1` on its port, so other machines and other websites can't use it. In a container
on Proxmox, separate Linux users and a rule in its firewall make these walls instead: see [On Proxmox](#on-proxmox).

## Design

- Design: `docs/superpowers/specs/2026-12-01-ai-website-monitor-design.md`
- Implementation plan: `docs/superpowers/plans/2026-12-01-ai-website-monitor.md`

`spike/` holds the 2026-11-30 Python spike. The project keeps it for reference only, and doesn't build or ship it.
