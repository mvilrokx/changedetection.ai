# Stock-check spike

Throwaway experiment. It asks one question: can Claude's browser toolset, driving a real Chromium inside a Docker
container, get past firewalla.com's Cloudflare check and say whether the Switch SE is in stock?

## Run it (on the home machine)

1. Copy this folder over, leaving out `.venv`: `rsync -a --exclude .venv changedetection/ home-machine:changedetection/`
2. `cp .env.example .env` and put your Anthropic API key in `.env`.
3. `mkdir -p out` (screenshots land here; on Linux the container writes as uid 1000).
4. `docker compose build`
5. Explore with a visible Chromium on the container's virtual display (add `-e HEADLESS=1` for headless). Give the
   monitor a name, a start URL on firewalla.com, and the question:
   `docker compose run --rm checker explore.py switch-x https://firewalla.com/products/firewalla-switch-x
   "Can the Firewalla Switch X be bought right now?"`
   It prints Claude's browser actions, its answer, a `verdict=` line, tokens and cost, and saves a screenshot of the last
   page and the recipe for later checks in `out/<name>/`.
6. Run a routine check from the recipe: no model in the browser, then Claude Haiku 5.5 reads the extract:
   `docker compose run --rm checker routine_check.py switch-x`

On a Linux machine without your user in the `docker` group, put `sudo` in front of each `docker` command.

## Reading the result

| Visible | Headless | What it means |
| --- | --- | --- |
| Real answer | Real answer | Cloudflare lets both through from this network. |
| Real answer | `BLOCKED` | Headless mode gives the browser away. The real app should run visible Chromium. |
| `BLOCKED` | `BLOCKED` | Cloudflare refuses this setup outright: the IP address or the browser's automation signals. |

The screenshot shows what Claude saw when it stopped. Look at it whenever the verdict is `BLOCKED` or `UNKNOWN`.

## Tests

`uv venv && uv pip install -r requirements.txt pytest && .venv/bin/pytest -q`
