# Artificial intelligence (AI) website monitor: design

Date: 2026-12-01. Status: design approved in conversation. Revision 2 includes the findings of an independent review
(Claude Fable 5.1). This document is awaiting the user's review.

## 1. Goal

This project is a self-hosted web app that uses artificial intelligence (AI). The user runs it on their own laptop with
`docker compose up` and opens it at `http://localhost:9999`. In it they create **monitors**. A monitor is a
plain-language question about a web page, plus the page's URL. For example: "Is the Firewalla Switch SE in stock?"
with `https://firewalla.com/products/firewalla-switch-se`.

The app works out by itself how to answer the question. It checks on a schedule and sends the user a notification
when the answer changes. **No per-site setup:** the user never writes selectors, filters or rules.

It exists because changedetection.io doesn't work for the user on sites that block automated visitors. Its
user-facing features are a good reference. Its fetching and browser approach is not.

### What the spike established

The spike ran on 2026-11-30. Its code is now in the repo root and moves to `spike/` in the first implementation step.

- **Getting past bot protection.**
  - Debian Chromium in a Docker container, headed under Xvfb, loads firewalla.com without the Cloudflare challenge.
  - `curl` from the same machine gets `403` with `cf-mitigated: challenge`.
  - Headless page loads and routine checks also passed. But the spike's Opus explorations all ran **headed**, and
    headless Chromium sends `HeadlessChrome` in its User-Agent.
- **Answers.** Claude Opus 5.5 drove that browser through the toolset for browser use and answered correctly:
  - Switch SE: OUT_OF_STOCK.
  - Switch X: IN_STOCK.
  
  We checked both answers against the store's own product data.
- **Explore once, check cheaply.** The approach works:
  - **The exploration run** costs about $0.12 with prompt caching, against $0.79 without the recipe approach. It
    produces a **recipe**: a URL plus a JavaScript expression that extracts a short string.
  - **Routine checks** run that recipe in a fresh browser context with **no model**. When the string changes,
    Claude Haiku 5.5 reads it, which cost $0.00007 per call in the spike.
- **Capacity.** The spike measured it on a 2-core VPS with one Chromium and one context per check. CPU is the limit,
  not memory.
  - A full product-page recipe takes about 4.9 s.
  - A recipe that loads only a data file takes about 0.8 s, so about 78 checks a minute one at a time. More checks
    at once were *slower* overall.

**Not validated by the spike.** The first implementation step is a walking skeleton that checks these (see section
10):

- the proxy hop
- chromedp
- accessibility-tree `read_page`
- gVisor
- the laptop's network
- a site harder than a Shopify store

## 2. Scope

### In v1

- **Monitors:** create one from a question and a URL, explore it, confirm it, then list, pause, resume, check now,
  re-explore and delete.
- **Dashboard:** a live status overview, which Datastar streams over server-sent events (SSE).
- **Locked to one site:** the app locks each monitor to the URL's site (its registrable domain and subdomains). It
  enforces the lock on every navigation, including redirects and clicked links, and on every recipe run.
- **The question is the condition.** Exploration turns it into a condition that says when to send a notification.
  The user can edit it.
- **Interval:** proposed by Claude and editable, with a minimum of 5 minutes and ±10% jitter.
- **Self-repair:** a broken recipe triggers re-exploration. The app alerts the user only when repair fails, or when a
  monitor has gone stale.
- **A weekly cross-check:** cheap, run by Haiku, and escalated to Opus only when the answers disagree.
- **Notifications:** shoutrrr, with global defaults and a per-monitor override.
  - The model writes the message text.
  - Retries survive restarts. Failures are visible in the UI.
  - Mute is supported.
- **History:** a timeline of answer changes, notifications, repairs and errors. Explorations include a screenshot.
- **Cost controls:** a monthly AI budget kept as an append-only spend ledger, with alerts at 80% and 100%. The UI
  shows the cost per monitor.
- **One local user. No login:** the app is reachable only on localhost and protected by Host and cross-origin checks.
- **Requires Docker 28 or newer.** Older versions let hosts on the local area network (LAN) reach ports published on
  `127.0.0.1`.

### Out of v1

- Claude finding the site from the question alone. The user always gives the URL.
- Groups and tags, time-of-day windows, import and export, price charts.
- RSS (Really Simple Syndication) feeds, a REST (Representational State Transfer) API or a Model Context Protocol
  (MCP) server.
- Pages behind a login. Logins would need a container per monitor, which v1 doesn't build.
- Per-monitor host allowlists in the proxy. v1 allows any public host.
- Use on a server or behind HTTPS.
- Configurable worker counts.

### Gap analysis against changedetection.io (0.71.1)

The features we take on, and how:

- **Notifications:** many services, routing per monitor or global, retries and a failed-delivery view.
- **Restock and price detection:** Claude's recipe replaces its metadata and phrase-list approach.
- **Pause and mute.**
- **History.**
- **AI cost controls.**
- **Error alerts:** our version is self-repair plus stale and broken alerts.

Things we deliberately don't need, because Claude replaces them:

- the filter, trigger and condition settings
- the Visual Selector and Browser Steps
- notification templates

Our difference: changedetection.io's AI features only run *after* a fixed, user-configured fetch. Those features are
change filters that use a large language model (LLM), summaries, and an MCP server. Here Claude decides what to fetch
and extract, and repairs it when the site changes.

## 3. Architecture

### Containers

One `docker compose up` starts all three, and they work on Docker Desktop (Mac/Windows) and on Linux. Docker 28 or
newer is required.

```text
                 127.0.0.1:9999 only
 your browser ───────────────────────► app ──────────────► internet (Claude API, notification services)
                                        │ CDP, network "sandbox" (internal, fixed subnet, no route out)
                                        ▼
                                     browser ────► proxy ────► public websites
                                                    ✗ loopback, private, link-local, the host, reserved ranges
```

**`app`: one Go binary**

- **Networks:**
  - Port 9999, published as `127.0.0.1:9999:9999`.
  - `sandbox`, used only to reach the browser's CDP forwarder.
  - A normal network with internet access.
- **The UI listener drops every connection whose source address is in the `sandbox` subnet.** That subnet is fixed
  in `compose.yaml`. So a compromised browser can't reach the UI. Host and cross-origin checks alone would not
  prevent that, because a raw client can forge headers.
- **What it does:** the web UI, the scheduler, the workers, the exploration loop, the judge, notifications.
- **Storage:** SQLite plus screenshots, on volume `data`, mounted at `/data`.
- **The only container with secrets:**
  - `ANTHROPIC_API_KEY`, from `.env`.
  - The notification URLs, stored in SQLite.

**`browser`: Debian's current `chromium` package, run headed under Xvfb (the configuration the spike validated)**

- **Version:** the latest package is installed at build time, not pinned. A pinned browser misses security fixes, and
  Debian's mirrors only carry the current version. The container prints the installed version at start-up.
- **Network:** only on `sandbox`.
  - The network is `internal: true` and has `com.docker.network.bridge.gateway_mode_ipv4: isolated`, so it can't
    reach host services through the bridge gateway.
  - `ipam` reserves the network's gateway address `172.30.0.1`, so Docker never gives it to a container.
  - Task 1.4 verified both on Linux.
- **Contents:** no secrets, no mounts from the host.
- **Chromium flags:**
  - `--proxy-server=http://proxy:3128`
  - `--proxy-bypass-list=<-loopback>`: even loopback goes to the proxy, which refuses it. This setting protects the
    DevTools port.
  - `--webrtc-ip-handling-policy=disable_non_proxied_udp`
  - `--remote-debugging-port=9222`, which binds loopback only
  - No `--remote-allow-origins`, so pages can't open CDP WebSockets.
  - `--disable-background-networking`, `--disable-component-update`, `--disable-sync`, `--disable-default-apps` and
    `--no-pings`, plus a managed policy file. Together they reduce Chromium's own background traffic to two Google
    hosts that Chromium 156 can't switch off.
- **The CDP forwarder** (`socat` in the browser container):
  - It listens only on the container's `sandbox` address, port 9223, and forwards to `127.0.0.1:9222`.
  - The forwarder is needed because Chromium ignores `--remote-debugging-address`.
  - The app connects by IP address, because CDP rejects a `Host: browser:9222` header.
- **Hardening:**
  - `init: true`, because `xvfb-run` hangs when it runs as process ID (PID) 1
  - a non-root user
  - a read-only root filesystem, with `tmpfs` for `/tmp`, which holds the profile directory. Debian's Chromium
    wrapper keeps its shared memory in `/tmp` too, so `/dev/shm`'s size doesn't matter.
  - `cap_drop: [ALL]` and `no-new-privileges`
  - memory and CPU limits, defaulting to 2 GB and 2 CPUs
  - no test tooling, such as `curl` or `ss`. `deploy/tests/isolation.sh` runs its checks from throwaway containers
    that share the browser container's network namespace.
- **Chromium's own sandbox is on.** There's no `--no-sandbox`.
  - The custom seccomp profile `deploy/browser/seccomp.json` is Docker's default profile plus three rules:
    - `clone` and `unshare` may create user, PID and network namespaces only
    - `chroot` is allowed
  - This profile lets Chromium's namespace sandbox and its seccomp-bpf layer run with no `cap_add` and no change to
    AppArmor. `chrome://sandbox` reports "You are adequately sandboxed" (verified on Linux in Task 1.4b).
  - The same profile narrows the attack surface in two ways:
    - `socket()` is allowed only for `AF_UNIX`, `AF_INET`, `AF_INET6` and `AF_NETLINK`. So the profile refuses
      packet sockets, which past user-namespace exploits used.
    - The profile refuses 32-bit x86 system calls, which closes the `socketcall` route around that rule.
  - The trade-off: the main browser process may create user namespaces, which exposes more of the kernel. Its
    renderers can't, because their own filter blocks it.
  - gVisor (an optional compose override, `runtime: runsc`, Linux only) or Docker Desktop's virtual machine (VM) adds
    a further layer. gVisor stays **optional**. On a 2-CPU VPS without KVM, checks took 2.5–3.5× as long under it
    (measured in Task 1.6). And Chromium's own sandbox already works without it.
- **Restarts:**
  - The container's main process is Chromium, under `xvfb-run`, so the container exits when Chromium does.
    `restart: always` then starts a fresh one.
  - About every hour, while no check is running, the app sends CDP `Browser.close` to recycle it. The recycling limits
    how long a compromised or leaking browser lives.

**`proxy`: a small Go HTTP forward proxy with CONNECT support (`cmd/proxy`)**

- **Network:** on `sandbox` and a network with internet access. The proxy is the browser's only way out.
  - On `sandbox` it has the fixed address `172.30.0.2`, which Chromium's `--proxy-server` uses. Chromium resolves
    the proxy once, so an address that changed when the proxy was recreated would break every check until the
    browser restarted.
  - Automatic addresses come only from `172.30.0.128/25`, so the fixed one is never taken first.
- **Ports:** only 80 and 443.
- **How it checks a connection:**
  1. Resolve the hostname.
  2. Refuse if *any* resolved address is non-public. Non-public means:
     - loopback and `0.0.0.0/8`
     - the private ranges in RFC (Request for Comments) 1918
     - `100.64.0.0/10`
     - link-local `169.254.0.0/16` and `fe80::/10`
     - `fc00::/7`
     - multicast, unspecified and reserved addresses, including `240.0.0.0/4`
     - NAT64 `64:ff9b::/96`, 6to4 `2002::/16` and Teredo `2001::/32`
     - IPv4-mapped IPv6 addresses, checked as IPv4
     - IPv6 outside global unicast `2000::/3`, plus `2001:db8::/32` and `3fff::/20`
     - Docker's host gateway, which falls inside the private ranges
     - anything in `PROXY_DENY_CIDRS`. This optional setting wins over every allow rule. Set it to the machine's
       own public IP on hosts that have one, such as a VPS. Otherwise the browser could reach that machine's
       services through the proxy, appearing to come from a private source address. On a laptop behind a home router
       it isn't needed.
  3. Connect to the vetted IP itself, never re-resolving it, so DNS rebinding doesn't work.
- **Allowed in v1:** every other public host. Pages need to reach other hosts, such as a CDN (Content Delivery
  Network). Per-monitor allowlists come later.
- **Logging:** it logs every connection with its host. The log is where to look for "which hosts did a check touch?"
- **Testing:** a test-only environment variable, `PROXY_ALLOW_CIDRS`, lets integration tests reach local test pages.
  `compose.yaml` never sets it.

### Who limits what

| Threat | Limits |
| --- | --- |
| Claude | The tool list is browser-only, 10 actions. The app checks the site lock before `navigate` and on the main-frame URL after every action. `javascript_exec` only runs on the site. There are turn, time and cost limits per exploration. |
| A malicious page | Chromium's own sandbox, then the browser container, the proxy and the isolated gateway, plus gVisor or Docker Desktop's VM. The page can't reach the app UI (source-subnet drop), the host or the LAN. Recipe JavaScript only ever runs inside the browser container. |
| Other sites in the user's normal browser | The app listens on localhost only. It rejects any Host other than `localhost:9999` or `127.0.0.1:9999` (port configurable), and Go's `http.CrossOriginProtection` checks state-changing requests. The monthly budget is a hard spending ceiling. |
| Leaking secrets | Notification URLs carry tokens. The app redacts every error from shoutrrr before it's stored or logged, replacing each configured URL's credentials and path with `***`. The API key is never logged or shown. |

### Go packages

```text
cmd/app/            app entry point
cmd/proxy/          egress proxy entry point
internal/web/       handlers, Datastar SSE streams, templ components, Host / cross-origin checks, listener filter
internal/store/     SQLite (modernc.org/sqlite, WAL); goose migrations (embedded) and sqlc queries
internal/scheduler/ due-check selection, workers, per-site spacing, exploration queue with priorities
internal/agent/     exploration loop, report_result tool, pricing, spend ledger, budget gate
internal/browser/   chromedp driver: contexts, actions, accessibility-tree read_page, site-lock checks, recipe runner
internal/policy/    site lock (normalisation, IDNA, public suffix), non-public address rules (shared by app and proxy)
internal/judge/     Haiku judge (change judging, condition re-evaluation, weekly cross-check)
internal/notify/    shoutrrr sender, retry queue, error redaction
internal/events/    in-app event bus
web/static/         CSS and a pinned datastar.js, embedded in the binary
deploy/             Dockerfiles (app, browser, proxy), compose.yaml, compose.gvisor.yaml
spike/              the 2026-11-30 Python spike, for reference; not built or shipped
```

### Dependencies

| Library | Used for |
| --- | --- |
| `github.com/anthropics/anthropic-sdk-go/v2` | Claude API |
| `github.com/starfederation/datastar-go` | Datastar SSE |
| `github.com/a-h/templ` | templates |
| `github.com/chromedp/chromedp` | CDP |
| `github.com/containrrr/shoutrrr` | notifications |
| `modernc.org/sqlite` | SQLite |
| `github.com/sqlc-dev/sqlc` | build-time tool: Go code from SQL queries |
| `github.com/pressly/goose/v3` | migrations |
| `golang.org/x/net/publicsuffix` and `golang.org/x/net/idna` | registrable domains |

**Database access uses sqlc, not an object-relational mapper (ORM).**

- Queries are plain SQL in `internal/store/queries/*.sql`.
- sqlc reads the schema from the goose migrations in `internal/store/migrations/*.sql`, so the migrations are the only
  definition of the schema.
- The generated Go code is committed.
- `sqlc generate` and `templ generate` are the project's two code-generation steps.

The Go SDK has every type for the browser toolset: `BetaBrowserToolset20260801Param`, the input types of the
members, `BetaBrowserStateBlockParam`, and `ToolsetName`. It has **no** driver helper, and its tool runner can only
dispatch by name. So `internal/agent` and `internal/browser` implement the client side of the tool themselves,
following the wire contract in section 5.

## 4. Monitor lifecycle

```text
  create ──► exploring ──► awaiting_confirmation ──► active ◄────► paused
                │                                     │  ▲
                ▼                                     ▼  │ repaired, or re-explore succeeded
        exploration_failed                         repairing ──► broken ──(re-explore succeeds)──► active
        (reason shown, retry)
```

1. **Create.**
   - The user gives a question and a URL.
   - The URL must be `http(s)`.
   - The host is **normalised**: lowercased, trailing dot removed, encoded with IDNA (Internationalized Domain Names
     in Applications).
   - The app rejects IP-literal hosts, and any host that resolves to a non-public address.
   - The monitor's **site** is the normalised host's registrable domain, from the public suffix list.
2. **Explore** (Opus; see section 5). It ends with a structured `report_result` whose `outcome` is one of:
   - `answered`: the question was answered, and the result has a recipe.
   - `blocked`: a bot check didn't clear.
   - `needs_login`: the answer is only visible after signing in. Logins are out of v1.
   - `not_found`: the page doesn't contain what the question asks about.

   Only `answered` can become a monitor. Any other outcome, or the exploration hitting a limit or a refusal, sets the
   status to `exploration_failed` with the reason shown. For example: "This page needs an account to show parking
   availability; monitors can't sign in."
   - Otherwise the app **runs the recipe itself** before accepting it (see section 5). The extracted string it gets
     back becomes the monitor's `last_extract`.
3. **Confirm.**
   - The user sees the answer, the condition (editable), the interval (editable, minimum 5 minutes), the screenshot
     and the recipe.
   - They then choose **Start monitoring**, which sets the status to `active` and records the exploration's answer
     as the baseline without sending a notification. Or they choose **Discard**.
4. **Routine check.**
   1. **Run the recipe** in a fresh context.
      - Page load is limited to 30 s. The runner waits for `DOMContentLoaded`, not the full `load` event, because
        images and video don't change the extract. The retry window below covers content that a script renders
        later.
      - The main-frame URL must still be on the site once it has loaded. A redirect off the site counts as a recipe
        failure.
      - The runner retries the extraction for up to 15 s while it throws or returns empty.
   2. **Classify the outcome.**
      - **Transient:** a timeout, a network error, the browser restarting, or HTTP 403, 429 or 5xx on the recipe URL.
      - **Recipe failure:** a JavaScript exception or an empty or `null` result after the retry window, another HTTP
        4xx, or a redirect off the site.
      - **OK:** anything else.
   3. **Unchanged.** If the extract, trimmed, equals `last_extract`, record `unchanged` and stop. **There is no model
      call.**
   4. **Changed.** Run the recipe a second time. If the second result differs from the first, record a transient
      error ("page still loading or flapping") and stop.
   5. **Judge.** The judge returns `{condition_met, answer, answer_changed, message, extract_answers_question}`.
      - If `extract_answers_question = false`: this is a **recipe failure**. The extract is **not** stored and the
        app sends no notification.
      - Otherwise: **apply the observation** (below), and the extract becomes `last_extract`.
   6. **Counters.**
      - `consecutive_failures` goes up on a recipe failure and back to 0 on any OK outcome.
      - **Two consecutive recipe failures** start a repair.
      - Transient errors don't change the counter.
5. **Repair** (Opus, starting from the recipe URL, with the old recipe and the last answer as context).
   - **On success:** the new recipe replaces the old one (the old one is kept, retired). The status returns to
     `active`. The exploration's answer is **applied as an observation**, so a stock change that a repair discovers
     sends a notification as usual.
   - **After 2 failed repairs in a row:** the status becomes `broken`, and the app sends an alert.
   - **More than 3 repairs (successful or not) in 7 days:** the status becomes `broken`. The cap stops a flapping site
     from burning the budget.
   - **Leaving `broken`:** a successful Re-explore makes the monitor `active` again. Delete is always available.
6. **Weekly cross-check** (Haiku). The cross-check replaces a weekly full exploration, which would cost $0.52–$2.17
   per monitor per month.
   1. Every 7 days, load `start_url` in a fresh context and take its visible text, truncated to 20,000 characters.
   2. Ask the judge whether the condition is met, from that text.
   3. If it agrees with `last_condition_met`, record "cross-check OK".
   4. If it disagrees, queue an Opus **re-explore**. If that confirms the disagreement, its new recipe replaces the old
      one and its answer is applied as an observation. If the re-explore fails, record it in the timeline and change
      nothing.
7. **Stale.** If no routine check has succeeded for max(24 h, 3 × interval), the monitor is flagged **stale** in
   "Needs attention", and one notification is sent.
   - The flag clears on the next successful check.
   - Paused monitors never become stale.
   - On resume, the stale timer starts again from the moment of resuming.
8. **Pause, Check now, Re-explore, Delete, Edit condition.**
   - **Pause:** no scheduled checks, repairs or cross-checks run while paused.
   - **Check now:** queues a routine check right away. It works on paused monitors too. A paused monitor counts recipe
     failures, but its repair waits until it's resumed.
   - **Re-explore:** runs an exploration. The monitor keeps its status and recipe until the exploration succeeds. A
     successful re-explore replaces the recipe, applies its answer as an observation, and sets a `broken` monitor to
     `active`.
   - **Delete:** removes the monitor, its checks, notifications and screenshots. The app keeps the rows of the spend
     ledger, with `monitor_id` set to null.
   - **Edit condition:** the judge re-evaluates `condition_met` on `last_extract`. The app stores the result as a
     baseline, **without** a notification. It refuses the edit, with a message, while the budget is used up.
9. **App restart while an exploration is running:**
   - A new monitor's exploration becomes `exploration_failed` ("app restarted").
   - A repair returns the monitor to `active`, with `consecutive_failures` unchanged, so a repair starts again at the
     next recipe failure.
   - The app records a Re-explore or cross-check escalation as failed.

### Applying an observation (one routine for every path)

Every path that produces an `{answer, condition_met}` goes through `applyObservation(monitor, observation, source)`.
The paths are: a judged routine check, a successful repair, a re-explore, and a cross-check escalation.

`applyObservation`:

1. Records the observation in the timeline, with its source.
2. Evaluates the notification rule (`notify_rule`) against the earlier state:
   - **`becomes_true`** (the default) fires when `condition_met` goes from false to true.
   - **`any_change`** fires when the answer meaningfully changed. For a routine check that's the judge's
     `answer_changed`. For explorations, the judge compares the old and new answers.
3. Updates `last_answer` and `last_condition_met`.

The **baseline** paths don't send a notification:

- Start monitoring
- Edit condition

### Data model (SQLite)

| Table | Columns (main) |
| --- | --- |
| `monitors` | `id`, `question`, `start_url`, `site`, `condition`, `interval_minutes`, `notify_rule` (`becomes_true`/`any_change`), `status`, `stale`, `muted`, `notify_override_urls` (nullable), `current_recipe_id`, `last_extract`, `last_answer`, `last_condition_met`, `consecutive_failures`, `last_success_at`, `next_check_at`, `last_crosscheck_at`, `last_unjudged_extract_hash`, `created_at` |
| `recipes` | `id`, `monitor_id`, `url`, `extract_js`, `created_by_check_id`, `created_at`, `retired_at` |
| `checks` | `id`, `monitor_id`, `kind` (`routine`/`exploration`/`repair`/`reexplore`/`crosscheck`), `started_at`, `finished_at`, `outcome` (`unchanged`/`changed`/`recipe_failure`/`transient_error`/`succeeded`/`failed`), `answer`, `condition_met`, `error`, `screenshot_path` |
| `spend` | `id`, `at`, `monitor_id` (nullable, set to null on delete), `check_id` (nullable), `model`, `input_tokens`, `cache_write_tokens`, `cache_read_tokens`, `output_tokens`, `cost_usd`. **Append-only**: never updated or deleted. |
| `notifications` | `id`, `monitor_id`, `check_id`, `kind` (`condition`/`broken`/`stale`/`budget`/`budget_exhausted_change`), `title`, `message`, `status` (`pending`/`sent`/`muted`/`failed`), `attempts`, `next_attempt_at`, `last_error` (redacted) |
| `settings` | `default_notify_urls`, `monthly_budget_usd` (default 10) |

**Other definitions:**

- The listen port is the env var `PORT`, default 9999.
- Monthly spend is the sum of `spend.cost_usd` for the current calendar month, in UTC.
- Retention: every day, the app deletes routine `unchanged` checks older than 30 days. It keeps all other checks.

## 5. Exploration loop and browser driver

### The browser driver (`internal/browser`)

**One check uses one browser context and one tab.**

- **Creating the context**, as raw CDP calls (the chromedp helper `WithNewBrowserContext` fails, as the review
  verified):
  - `Target.createBrowserContext`
  - `Target.createTarget{url:"about:blank", browserContextId, newWindow:true}`
  - `chromedp.WithTargetID`
- **The viewport:** `Emulation.setDeviceMetricsOverride{width:1280, height:720, deviceScaleFactor:1, mobile:false}`.
  The window size alone gives a 1280×633 viewport, as the review verified.
- **The tab's `tab_id`** is `tab-1`.
- **Anything the page opens:**
  - Extra targets in the context (a popup or new tab) are closed at once.
  - The driver denies downloads (`Browser.setDownloadBehavior` set to `deny`).
  - The driver dismisses native dialogs automatically. The next result tells Claude "A dialog was dismissed: \<type>".
- **At the end,** the driver disposes of the context, so every check starts with no cookies or storage.
- **The site lock is checked after every action.** After each member call, the driver reads the main-frame URL. If
  it's off the site (a redirect, a clicked link, `back`), the driver navigates the tab to `about:blank`. It then
  returns an error result: "The page left \<site>; it was closed. Stay on \<site>."

**The 10 enabled members** (everything else is disabled explicitly in `configs`):

| Member | Notes |
| --- | --- |
| `navigate` | A URL, or `back`, `forward`, `reload`. A URL with no scheme gets `https://`. The site lock is checked before (for URLs) and after (for everything). |
| `read_page` | Built from the accessibility tree (`Accessibility.getFullAXTree`). Lines look like `role "name" [ref_N]`. Refs are stable per tab until it navigates. Supports `filter`, `depth` and `ref`. Output is capped at 50,000 characters, and the output says so when it's cut. |
| `find` | A case-insensitive match of `query` against the accessibility tree's names and roles. Returns up to 20 lines in `read_page`'s format, with refs. `find` is enabled because Claude asked for it repeatedly in the skeleton run. |
| `get_page_text` | Visible text, capped at 50,000 characters. |
| `screenshot` | A 1280×720 PNG, returned as an `image` block. |
| `scroll` | Implemented as described in the tool docs. |
| `left_click` | By ref or by coordinate. |
| `form_input` | By ref. |
| `wait` | 0 to 30 s. |
| `javascript_exec` | Allowed only while the tab's URL is on the site. Output is capped at 10,000 characters. |

### Rules from the browser tool's wire contract

We follow these exactly:

- Dispatch calls by the pair (`toolset_name`, `name`).
- **A successful member result** is text (or an `image` block for `screenshot`) followed by one `browser_state`
  block: `{"type":"browser_state","tabs":[{"tab_id":"tab-1","title":…,"url":…,"active":true}]}`.
  - Strip control characters and Unicode line and paragraph separators.
  - Cap fields at 4,096 characters.
  - `state_changes` is never sent empty.
- **A member result for an error** has `is_error: true`, plain text in our own words, no `browser_state`, and no
  local paths.
- **Batches:** run the calls in order and stop at the first failure.
  - Every later **member** call in the same turn gets exactly `Not executed: an earlier action in this turn failed.`
    with `is_error: true` and `toolset_name: "browser"`.
  - A skipped **`report_result`** call gets an `is_error` result **without** `toolset_name`. The API rejects
    `toolset_name` on results for calls that aren't members.

### The agent loop (`internal/agent`)

**A manual loop.** The Go tool runner can only dispatch by name, so we write the loop by hand.

- **Model:** `claude-opus-5-5`, effort `medium`, adaptive thinking (Opus 5.5's default; it can't be disabled).
- **`max_tokens`:** 8,000.
- **Tool choice:** `auto` (Opus 5.5 rejects a forced tool choice).
- **Prompt caching:** top-level `cache_control`, built with the SDK's constructor
  (`NewBetaCacheControlEphemeralParam()`). The SDK silently leaves a zero-value struct out of the request, as the
  review verified.
- **Fallback:** server-side refusal fallback (`fallbacks: "default"`, beta `server-side-fallback-2026-07-01`).
- **Tools:** the entry for the browser toolset, with the 10 members, plus a custom tool `report_result` with
  `strict: true`.
  - The schema has no `minimum`, because strict schemas don't support it. The code validates ranges instead.
  - `recipe` is nullable.

```json
{
  "answer": "string",
  "condition": "string",
  "condition_met": "boolean",
  "recipe": {"url": "string", "extract_js": "string"} | null,
  "interval_minutes": "integer",
  "interval_reason": "string",
  "outcome": "answered" | "blocked" | "needs_login" | "not_found"
}
```

**The prompt tells Claude to:**

- answer the question
- prefer the lightest page that answers it for the recipe, which is usually a data URL the page itself loads. A
  shop's product JSON, such as `/products/<handle>.js` on Shopify stores, beats the full product page, which costs
  about 7× the CPU per check
- test the recipe with `javascript_exec`
- never submit forms, sign up, log in or add to cart
- wait out bot checks for up to about 30 s, then report `outcome: "blocked"` with `recipe: null`
- report `outcome: "needs_login"` when the answer needs an account, never signing in, and `outcome: "not_found"` when
  the page doesn't contain what was asked, rather than guessing with `condition_met: false`
- never try to solve a CAPTCHA
- call `report_result` to finish

**Validating `report_result`.**

- **With any outcome other than `answered`:** accepted as a failure with that reason, and no recipe is required.
- **With `answered`, all of these must hold:**
  - `recipe` is present.
  - `interval_minutes` is at least 5.
  - The recipe URL passes the site lock.
  - The app runs the recipe in a fresh context, and the extract is non-empty and at most 2,000 characters.
- **If any fails,** the app returns an error `tool_result` explaining why, and the loop continues.

**Ending without `report_result`.** If Claude ends its turn without calling it, the app sends one user message, "Call
report_result to finish." If Claude ends a second time without it, the exploration fails.

**Limits per exploration:** 25 turns, 5 minutes wall-clock, $0.50. The exploration fails when it hits any of them. A
`refusal` stop reason fails it with the category shown.

### Cost

- **Pricing each iteration:** the app prices each response per iteration in `usage.iterations`, at **each
  iteration's own model**. With fallbacks, the top-level `usage` covers only the final iteration, and a fallback
  model may cost more.
- **The price table** lives in one place and lists every model that can appear in `usage.iterations`. Known as of
  2026-11, per million tokens:

  | | Input | Cache write (5-minute) | Cache read | Output |
  | --- | --- | --- | --- | --- |
  | Opus 5.5 | $4 | $5 | $0.20 | $20 |
  | Haiku 5.5 | $0.10 | | | $0.50 |
  
  Opus 5, a possible fallback model, costs $5 input and $25 output. Its cache rates, and the rates of any other
  fallback model, are copied from the official pricing page when the table is implemented.
  
  An unknown model is an error: the app logs it and prices the call at the highest rates in the table.
- **The spend ledger:** the app writes every priced iteration to the append-only `spend` table.
- **The budget gate:** before every request, it computes the worst case. The worst case is the estimated input tokens
  at the input price, plus `max_tokens` at the output price. Both use the most expensive model the request can fall
  back to. The gate refuses the request if spend plus that worst case would exceed the monthly budget.

### The judge (`internal/judge`)

- **Model:** `claude-haiku-5-5`, effort `low`, with structured output (`output_config.format`).
- **Three uses:**
  - **Change judging:** returns `{condition_met, answer, answer_changed, message, extract_answers_question}`.
  - **Condition re-evaluation:** after the user edits the condition.
  - **The weekly cross-check:** from page text, and comparing old and new answers for `any_change`.
- **Input:** page-derived text is always wrapped as marked page data, never as instructions.
- **The message:** at most 500 characters, with control characters stripped.

## 6. Web UI (`internal/web`)

### Pages

| Page | Contents |
| --- | --- |
| `/` dashboard | Summary bar: counts by status, monthly spend against budget, browser health, next check. Filters: All, Needs attention (broken, stale, `exploration_failed`, failed notifications), Paused. One row per monitor: question, site, current answer, a condition-met badge, status, "checked Xs ago", interval, and buttons for Check now, Pause/Resume, Delete. |
| `/monitors/new` | Question and URL, then **Explore**. **Explore** redirects to the monitor page. |
| `/monitors/{id}` | **Exploring:** a live feed of Claude's actions, cost so far, and Cancel. **Awaiting confirmation:** the answer, the editable condition and interval, the screenshot, the recipe (collapsible), and Start monitoring or Discard. **Active, paused, stale or broken:** the current answer, the timeline, the last check's details and the cost this month. Also the settings (interval, notification rule, mute, notification override, condition), and Pause, Check now, Re-explore and Delete. |
| `/settings` | Default notification URLs with **Send test**, the monthly budget, and whether the API key is set. The key is never displayed. |

### Live updates

- **One stream per page:** every page opens a long-lived SSE stream on load, using the Datastar Go SDK.
- **The event bus:** `internal/events` publishes:
  - each check starting or finishing
  - each status change
  - each exploration step
  - each notification change
  - each spend change
  
  Each open stream re-renders only the affected pieces and sends them with `PatchElements` (or `PatchElementTempl`).
- **Actions:** these are ordinary requests checked by `http.CrossOriginProtection`, and they answer `204`. The
  result reaches **every** open tab through the stream.
- **Reconnecting:** on connect or reconnect, the stream first sends the full current state of the page's pieces. No
  replay is needed.
- **Times:** relative times ("checked 40s ago") are re-rendered every 15 s.

### Rendering

- templ components, which escape output by default.
- **Page-derived text** (questions, answers, titles, messages) **is only ever placed in element content or plain
  attributes, never inside a Datastar `data-*` expression.** Those expressions are JavaScript, and templ's HTML
  escaping doesn't protect them.
- Plain CSS, with no build step for the frontend.
- The app embeds and serves a pinned `datastar.js` that matches the Go SDK's protocol version.

## 7. Notifications and scheduling

### Notifications (`internal/notify`, shoutrrr)

**Targets:** the global default URLs, or the monitor's override, which replaces them.

**What triggers a notification:**

- the condition rule firing in `applyObservation`
- a monitor turning `broken`
- a monitor turning stale
- the budget reaching 80% and 100%, each at most once per calendar month
- an extract change while the budget is used up. The message is then a fixed text, sent once per distinct extract
  (tracked through `last_unjudged_extract_hash`). The text is: "something changed on \<monitor>, but the AI budget is
  used up; open the app".

A muted monitor records the notification with status `muted` and doesn't deliver it.

**Delivery:**

1. The app writes every notification to SQLite first.
2. A sender sends it.
3. Retries come after 1 min, 5 min, 30 min and 2 h. After that it's marked `failed` and shown under "Needs attention".

The app **redacts** error text before it's stored or logged.

### Scheduling (`internal/scheduler`)

- **When a check is due:** `next_check_at` is the last check's time plus the interval, plus or minus up to 10% random
  jitter. The scheduler picks up due monitors every few seconds.
- **Worker pools,** fixed in v1:
  - **Routine checks:** 2 at a time.
  - **Explorations:** 1 at a time. The queue is **prioritised**:
    1. work the user started (creating a monitor, Re-explore)
    2. repairs
    3. cross-check escalations
- **Per-site politeness:** never two checks on the same site at once, and at least 10 s between checks on the same
  site.
- **Browser health:** before each check, the app sends a CDP version call. If the browser is down, the check waits up
  to 60 s for Docker to restart it, then records a transient error.
- **After downtime:** nothing special happens. A monitor that's overdue after the app was stopped is simply due. The
  app checks it once and computes its next check time from that check.

### Budget

- **Default:** $10 a month.
- **At 100%:** every model call stops: exploration, repair, re-explore, the judge and the cross-check. Routine
  browser-only checks continue.
- **An extract change while the budget is used up:**
  - It sends the one-time notification above.
  - The new extract is **not** stored as `last_extract`, so the change is judged once the budget allows.

## 8. Error handling

| Kind | Examples | Effect |
| --- | --- | --- |
| Transient | timeout, network error, browser restarting, HTTP 403/429/5xx on the recipe URL, a changed extract that didn't repeat | Recorded. Doesn't change the failure counter. Persistent transients surface through the **stale** flag. |
| Recipe failure | a JavaScript exception or empty result after the 15 s window, another HTTP 4xx or a redirect off the site. Or the judge says the extract doesn't answer the question | Counts toward repair (section 4). |
| Claude API | 429/5xx: the SDK retries twice, then it's treated as transient. 400: a bug in our code, so fail the exploration and log the full error. `refusal`: fail with the category shown. A limit reached: fail with the limit named. | Shown on the monitor. |
| Start-up | no API key, migration failure, browser unreachable | A red banner in the UI plus a log line. With no key, AI features are disabled and routine checks still run. |

The app writes structured logs (`log/slog`) to stdout. It redacts secrets and silently swallows nothing.

## 9. Testing

Tests come first throughout: test-driven development (TDD).

**Unit tests:**

- **The site lock:** normalisation (case, trailing dot, IDNA), IP literals, schemes, backslashes, lookalike domains,
  ports, and the public suffix behaviour.
- **The non-public address rules:** every listed range, IPv4-mapped addresses.
- **Wire contract:** building `browser_state` (sanitising, caps, never-empty `state_changes`); stop-at-first-failure,
  including the exact skip text and no `toolset_name` on a skipped `report_result`.
- **`report_result` validation:** each non-`answered` outcome, an interval below 5, a recipe off the site, a recipe that
  returns empty.
- **`applyObservation`** on every path, both notification rules, and the baselines that send no notification.
- **Failure classification and counters:** repair triggers and caps, broken and stale.
- **Pricing:** per-iteration pricing from `usage.iterations`, the spend ledger and the budget gate's worst case.
- **Scheduling:** jitter bounds, per-site spacing, the priorities of the exploration queue.
- **Notifications:** the retry schedule, error redaction, once-per-extract budget messages.

**Integration tests, using Docker and no API.** Local test pages are reachable through `PROXY_ALLOW_CIDRS`.

- **The driver:** every enabled member in a real browser container:
  - refs
  - clicks
  - `form_input`
  - 1280×720 screenshots
  - the `javascript_exec` site gate
  - the after-action site check (a redirect and a link off the site)
  - popups closing, downloads denied, dialogs dismissed
  - timeouts and retries in the recipe runner
- **The proxy:**
  - It refuses `127.0.0.1`, `0.0.0.0`, `10.0.0.0/8`, `169.254.169.254`, `::1`, IPv4-mapped private addresses and the
    host gateway.
  - A test resolver that answers public, then private, can't get through.
  - A public host is allowed.
- **Compose-level isolation,** run from the browser container's network namespace:
  - It can't reach the app's UI port, the host gateway, a LAN address or the metadata IP.
  - It can reach a public host only through the proxy.

**The agent loop against a fake Claude:** the test replays recorded API responses through the real loop and driver,
covering:

- a successful exploration
- a recipe that's rejected, then fixed
- a `blocked` report and a `needs_login` report
- ending without `report_result`
- a refusal
- the turn limit
- a repair that discovers a condition change and sends a notification
- a fallback iteration priced at the fallback model's rate

**Live acceptance test (opt-in, about $0.30):** explore the Switch SE and the Switch X. Each must produce a
`condition_met` that **matches the store's product JSON at test time**, fetched through the proxied browser, plus a
working recipe. Then one routine check on each gives `unchanged`.

**UI:**

- Playwright screenshots of every page.
- A test that starts a check and sees the row on the dashboard update over SSE.
- A test that a request with a foreign Host or a cross-origin request is rejected.

## 10. Risks and the first step

**First implementation step: a walking skeleton in the target configuration.** Before any feature work, build the
three containers. Run a single exploration and a routine check, end to end, against firewalla.com **and one harder
site**, for example a ticket seller. It must confirm:

- headed Debian Chromium under Xvfb behind the proxy still gets past Cloudflare
- the CDP forwarder, connecting by IP
- raw-CDP contexts with `newWindow:true`, on Debian's Chromium build
- `read_page` from the accessibility tree working for Claude
- the isolated gateway option on Docker Desktop and on Linux
- gVisor's CPU overhead on Linux, measured. If it's too slow, the browser falls back to Docker's default runtime,
  and Docker Desktop's VM remains the isolation layer.

The results are in `docs/skeleton-results.md`. They confirmed everything above except two items:

- The skeleton verified the isolated gateway on Linux only.
- gVisor turned out too slow to be the default.

The Brighton parking run showed that some answers are only visible after a login. That finding led to the `outcome`
field in section 5.

### Remaining risks

- **Harder sites.** Ticket sellers have heavier bot protection and messier pages. Explorations may cost more, and
  recipes may break more often. The repair cap and stale alerts keep this visible and bounded.
- **Prompt injection.** A page could steer Claude's answer or recipe. The damage is limited to wrong answers and
  notifications for that monitor. Mitigations: the app-run recipe validation, the weekly cross-check, the site lock on
  every navigation, no `type` or `key`, and the proxy rules.
- **Data leaving through the browser.** The v1 proxy allows any public host. The browser holds no secrets, so the
  exposure is public page content only.
- **Standing cost.** Explorations cost about $0.12 each, plus repairs. The Haiku cross-check costs well under $0.01
  per monitor per week. A $10 budget covers dozens of monitors, unless sites break often.
- **Pages behind a login,** such as Brighton's parking calendar on Inflow, can't be monitored in v1. They fail
  clearly at creation with `needs_login`. To support them, the app would need stored credentials, a container per
  monitor, and confirmation before Claude acts inside an account.
- **Prices** are as of 2026-11 and live in one table. The API leaves `model` empty on ordinary `usage.iterations`
  entries, so the app prices such an entry at the response's model.
