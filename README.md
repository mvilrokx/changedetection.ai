# AI website monitor

A self-hosted web app that watches web pages for you. You ask a plain-language question about a page, such as "Is
this product in stock?". Claude explores the page once in a locked-down Chromium and writes a recipe. Scheduled checks
then run the recipe without a model, and you are notified when the answer changes. It runs with Docker Compose on
`localhost:9999`.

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

To restore, run `make down`, then
`docker run --rm -v monitor_data:/data -v "$PWD":/backup alpine tar xzf /backup/monitor-data.tgz -C /data`, then
`make up`.

## On a machine with a public IP

On a VPS, or any host whose own address is public, set `PROXY_DENY_CIDRS` in `.env` to that address, for example
`PROXY_DENY_CIDRS=203.0.113.7/32`. The browser's proxy lets pages reach any public address, so without this setting a
page could reach the host's own web services through it. A laptop behind a home router doesn't need it.

To use the UI on a server, tunnel to it over SSH instead of publishing the port: `ssh -L 9999:localhost:9999 server`,
then open <http://localhost:9999> on your own machine.

## Optional: gVisor on Linux

gVisor runs the browser on its own kernel, so an exploit that escapes Chromium's sandbox must also escape gVisor
before it reaches the host's kernel. Install `runsc` (<https://gvisor.dev/docs/user_guide/install/>), run
`sudo runsc install`, reload Docker with `sudo systemctl reload docker`, then start with the override:

```sh
docker compose --env-file .env -f deploy/compose.yaml -f deploy/compose.gvisor.yaml up -d --build
```

It costs CPU. On a 2-CPU VPS without KVM, checks took 2.5 to 3.5 times as long: a heavy product page took 27 s instead
of 11 s, close to the 30 s page-load limit. The measurements are in `docs/skeleton-results.md`.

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

Web pages run in the `browser` container, which is boxed in: Chromium's own sandbox is on, the container is non-root
and read-only with a restrictive seccomp profile, and its network has no route out. Its only way out is a proxy that
allows ports 80 and 443 to public addresses only, so pages can't reach your machine, your LAN or cloud metadata
services. The app drops every connection from the browser's network, so a compromised browser can't use the UI. The
app is the only container with secrets: the API key, and the notification URLs in its database. The UI has no login.
It listens on 127.0.0.1 only and answers only requests addressed to `localhost` or `127.0.0.1` on its port, so other
machines and other websites can't use it.

## Design

- Design: `docs/superpowers/specs/2026-12-01-ai-website-monitor-design.md`
- Implementation plan: `docs/superpowers/plans/2026-12-01-ai-website-monitor.md`

`spike/` holds the 2026-11-30 Python spike. It is kept for reference only and is not built or shipped.
