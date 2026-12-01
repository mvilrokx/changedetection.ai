# AI website monitor: design

Date: 2026-12-01. Status: design approved in conversation; this document is awaiting review.

## 1. Goal

This is a self-hosted web app that the user runs on their own laptop with `docker compose up`, then opens at
`http://localhost:9999`. In it they create **monitors**. A monitor is a plain-language question about a web page plus
the page's URL, such as "Is the Firewalla Switch SE in stock?" with `https://firewalla.com/products/firewalla-switch-se`.

The app works out by itself how to answer the question. It checks on a schedule and notifies the user when the
answer changes. **No per-site setup:** the user never writes selectors, filters or rules.

It exists because changedetection.io doesn't work for the user on sites that block automated visitors. Its
user-facing features are a good reference. Its fetching and browser approach is not.

### What the spike established

The spike ran on 2026-11-30. Its code is in `spike/`.

- **Getting past bot protection.**
  - Debian Chromium in a Docker container, headless or headed, loads firewalla.com without the Cloudflare challenge.
  - `curl` from the same machine gets `403` with `cf-mitigated: challenge`.
- **Answers.** Claude Opus 5.5, driving that browser through the browser use toolset, answered correctly:
  - Switch SE: OUT_OF_STOCK.
  - Switch X: IN_STOCK.
  
  Both answers were checked against the store's own product data.
- **Explore once, check cheaply.** The approach works:
  - **The exploration run** costs about $0.12 with prompt caching, against $0.79 without the recipe approach. It
    produces a **recipe**: a URL plus a JavaScript expression that extracts a short string.
  - **Routine checks** run that recipe in a fresh browser context with **no model**. When the string changes,
    Claude Haiku 5.5 reads it, which cost $0.00007 per call in the spike.
- **Capacity.** It was measured on a 2-core VPS with one Chromium and one context per check. CPU is the limit, not
  memory.
  - A full product-page recipe takes about 4.9 s.
  - A recipe that loads only a data file takes about 0.8 s, so about 78 checks a minute one at a time. Running more
    at once was *slower* overall.

## 2. Scope

### In v1

- **Monitors:** create one from a question and a URL, explore it, confirm it, then list, pause, resume, check now,
  re-explore and delete.
- **Dashboard:** a live status overview through Datastar SSE.
- **Locked to one site:** each monitor is locked to the URL's site (its registrable domain and subdomains).
- **The question is the condition.** Exploration turns it into a "notify when" condition, which the user can edit at
  confirmation.
- **Interval:** proposed by Claude and editable, with a minimum of 5 minutes and ±10% jitter.
- **Self-repair:** a broken recipe triggers re-exploration. The user is alerted only when repair fails. There is also
  a weekly re-check.
- **Notifications:** shoutrrr, with global defaults and a per-monitor override.
  - The model writes the message text.
  - Retries survive restarts. Failures are visible in the UI.
  - Mute is supported.
- **History:** a timeline of answer changes, notifications, repairs and errors. Explorations include a screenshot.
- **Cost controls:** a monthly AI budget with alerts at 80% and 100%. Cost is shown per monitor.
- **One local user. No login:** the app is reachable only on localhost and protected by Host, Origin and CSRF checks.

### Out of v1

- Claude finding the site from the question alone. The user always gives the URL.
- Groups and tags, time-of-day windows, RSS, a REST API or MCP server, import/export, price charts.
- Pages behind a login. That would need a container per monitor, which v1 doesn't build.
- Per-monitor host allowlists in the proxy. v1 allows any public host.
- Running on a server or behind HTTPS. The same stack would run there, but v1 doesn't support it.

### Gap analysis against changedetection.io (0.71.1)

The features we take on, and how:
- **Notifications:** many services, routing per monitor or global, retries and a failed-delivery view.
- **Restock and price detection:** Claude's recipe replaces its metadata and phrase-list approach.
- **Pause and mute.**
- **History.**
- **AI cost controls.**

Things we deliberately don't need, because Claude replaces them:
- the filter, trigger and condition settings
- the Visual Selector and Browser Steps
- notification templates

Our difference: changedetection.io's AI features (LLM change filters, summaries, an MCP server) only run *after* a
fixed, user-configured fetch. Here Claude decides what to fetch and extract, and repairs it when the site changes.

## 3. Architecture

### Containers

All three are started by one `docker compose up` and work on Docker Desktop (Mac/Windows) and on Linux.

```
                 127.0.0.1:9999 only
 your browser ───────────────────────► app ──────────────► internet (Claude API, notification services)
                                        │ CDP, network "sandbox" (internal: no route out)
                                        ▼
                                     browser ────► proxy ────► public websites
                                                    ✗ loopback, private, link-local, the host
```

**`app`: one Go binary**
- **Network:** port 9999, published as `127.0.0.1:9999:9999`. It sits on network `sandbox` and on a normal network
  with internet access.
- **What it does:** the web UI, the scheduler, the workers, the exploration loop, the judge, notifications.
- **Storage:** SQLite plus screenshots, on volume `data`, mounted at `/data`.
- **The only container with secrets:**
  - `ANTHROPIC_API_KEY`, from `.env`.
  - The notification URLs, stored in SQLite.

**`browser`: Debian `chromium`, headless (new headless mode)**
- **Network:** only on `sandbox`, which is `internal: true`, so the container has no route to the internet.
- **Contents:** no secrets, no mounts from the host.
- **Chromium flags:**
  - `--proxy-server=http://proxy:3128`
  - `--proxy-bypass-list=<-loopback>`: even loopback goes to the proxy, which refuses it. This protects the
    DevTools port.
  - `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`
  - `--window-size=1280,720` at device scale factor 1
  - No `--remote-allow-origins`, so pages can't open CDP WebSockets.
- **CDP** is reachable on `sandbox` only, by `app`.
- **Hardening:**
  - a non-root user
  - a read-only root filesystem, with `tmpfs` for `/tmp` and the profile directory
  - `cap_drop: [ALL]` and `no-new-privileges`
  - memory and CPU limits, configurable, defaulting to 2 GB and 2 CPUs
  - `--no-sandbox`: the container is the sandbox. Isolation comes from gVisor where it's available (an optional
    compose override, `runtime: runsc`, Linux only), or from Docker Desktop's VM otherwise.
- **Restarts:** `restart: always`. The app recycles the browser about every hour, while no check is running, by
  sending CDP `Browser.close`. Docker then starts a fresh one.

**`proxy`: a small Go HTTP forward proxy with CONNECT support (`cmd/proxy`)**
- **Network:** on `sandbox` and a network with internet access. It's the browser's only way out.
- **Ports:** only 80 and 443.
- **How it checks a connection:**
  1. Resolve the hostname.
  2. Refuse if *any* resolved address is non-public. That means:
     - loopback
     - RFC 1918 private ranges
     - `100.64.0.0/10`
     - link-local `169.254.0.0/16` and `fe80::/10`
     - `fc00::/7`
     - multicast and unspecified addresses
     - Docker's host gateway
  3. Connect to the vetted IP itself, never re-resolving it, so DNS rebinding doesn't work.
- **Allowed in v1:** every other public host. Pages need CDNs, and per-monitor allowlists come later.
- **Logging:** it logs every connection.

### Who limits what

| Threat | Limits |
| --- | --- |
| Claude | The tool list is browser-only, 11 actions. `navigate` is locked to the monitor's site. `javascript_exec` only runs on that site. There are turn, time and cost limits per exploration. |
| A malicious page | The browser container and the proxy, plus gVisor or Docker Desktop's VM. The page can't reach the app or the host. Recipe JavaScript only ever runs inside the browser container. |
| Other sites in the user's normal browser | The app listens on localhost only. It rejects any Host other than `localhost:9999` or `127.0.0.1:9999` (port configurable), checks Origin on state-changing requests, and requires CSRF tokens. The monthly budget is a hard spending ceiling. |

### Go packages

```
cmd/app/            app entry point
cmd/proxy/          egress proxy entry point
internal/web/       handlers, Datastar SSE streams, templ components, Host/Origin/CSRF checks
internal/store/     SQLite (modernc.org/sqlite, WAL); goose migrations (embedded) and sqlc queries
internal/scheduler/ due-check selection, workers, per-site spacing
internal/agent/     exploration loop, report_result tool, pricing, cost and budget gate
internal/browser/   chromedp driver: contexts, actions, accessibility-tree read_page, recipe runner
internal/policy/    site lock, URL parsing, non-public address rules (shared by app and proxy)
internal/judge/     Haiku judge
internal/notify/    shoutrrr sender and retry queue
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
| `golang.org/x/net/publicsuffix` | registrable domains |

**Database access uses sqlc, not an ORM.**
- Queries are plain SQL in `internal/store/queries/*.sql`.
- sqlc reads the schema from the goose migrations in `internal/store/migrations/*.sql`, so the migrations are the only
  definition of the schema.
- The generated Go code is committed.
- `sqlc generate` and `templ generate` are the project's two code-generation steps.

The Go SDK has every browser toolset type: `BetaBrowserToolset20260801Param`, the member input types, and
`BetaBrowserStateBlockParam`. It has **no** driver helper; those exist in Python and TypeScript only. So
`internal/agent` and `internal/browser` implement the client side of the tool themselves, following the wire contract
in section 5.

## 4. Monitor lifecycle

```
  create ──► exploring ──► awaiting_confirmation ──► active ◄────► paused
                │                                     │  ▲
                ▼                                     ▼  │ repaired
        exploration_failed                         repairing ──► broken (alert)
        (reason shown, retry)
```

1. **Create.**
   - The user gives a question and a URL.
   - The URL must be `http(s)` and must not resolve to a non-public address.
   - The monitor's **site** is the URL host's registrable domain, from the public suffix list. Navigation is allowed
     on that domain and its subdomains.
2. **Explore** (Opus; see section 5). It ends with a structured `report_result`:
   - `answer`
   - `condition`, a "notify when" sentence
   - `condition_met`
   - `recipe {url, extract_js}`
   - `interval_minutes`
   - `interval_reason`
   - `blocked`
   
   The app **runs the recipe itself** before accepting it (see section 5). The extracted string it gets back is
   stored as the monitor's last extract.
   
   If `blocked` is true, or the exploration hits a limit or a refusal, the status becomes `exploration_failed`, with
   the reason shown.
3. **Confirm.**
   - The user sees the answer, the condition (editable), the interval (editable, minimum 5 minutes), the screenshot
     and the recipe.
   - They then choose **Start monitoring**, which sets the status to `active`, or **Discard**.
4. **Routine check.**
   1. Run the recipe in a fresh context. Page load is limited to 30 s; the extraction is retried for up to 15 s while
      it returns empty.
   2. If the extract, trimmed, equals the last extract, record `unchanged` and stop. **There is no model call.**
   3. If the extract changed, the judge returns `{condition_met, answer, answer_changed, message,
      extract_answers_question}`. The check records the answer and `condition_met`, and the extract becomes the new
      last extract.
   4. Decide whether to notify. Under the monitor's rule `becomes_true` (the default), notify when `condition_met`
      goes from false to true. Under `any_change`, notify when `answer_changed` is true.
   5. A **recipe failure** is any of:
      - a JavaScript exception
      - an empty or `null` result after the retry window
      - an HTTP status of 400 or above for the recipe URL
      - `extract_answers_question = false`
      
      **Two consecutive** recipe failures start a **repair**. `consecutive_failures` goes back to 0 after any
      successful routine check, whether `unchanged` or `changed`.
   6. **Transient errors** don't count toward repair. They are a timeout, a network error, or the browser
      restarting.
5. **Repair.**
   - An Opus exploration starts from the recipe URL, with the old recipe and the last answer as context.
   - On success, the new recipe replaces the old one (the old one is kept, retired) and the status returns to
     `active`.
   - After **2 failed repair attempts**, the status becomes `broken` and an alert is sent.
6. **Weekly re-check.**
   - Every 7 days after a monitor's last successful exploration, run a full exploration.
   - If its `condition_met` differs from the monitor's `last_condition_met`, replace the recipe and record the event
     in the timeline. If the two agree, keep the recipe.
   - If the re-check itself fails, record the failure in the timeline, keep the current recipe, and send no alert.
7. **Pause, Check now, Re-explore, Delete.**
   - Pause stops scheduling.
   - Check now queues a routine check right away. It works on paused monitors too.
   - Re-explore runs an exploration. The monitor keeps its status and recipe until the exploration succeeds. A
     failed re-explore is recorded in the timeline and changes nothing else.
   - Delete removes the monitor, its checks, its notifications and its screenshots.

### Data model (SQLite)

| Table | Columns (main) |
| --- | --- |
| `monitors` | id, question, start_url, site, condition, interval_minutes, notify_rule (`becomes_true`/`any_change`), status, muted, notify_override_urls (nullable), current_recipe_id, last_extract, last_answer, last_condition_met, consecutive_failures, next_check_at, last_explored_at, created_at |
| `recipes` | id, monitor_id, url, extract_js, created_by_check_id, created_at, retired_at |
| `checks` | id, monitor_id, kind (`routine`/`exploration`/`repair`/`recheck`), started_at, finished_at, outcome (`unchanged`/`changed`/`recipe_failure`/`transient_error`/`succeeded`/`failed`), answer, condition_met, cost_usd, error, hosts_contacted (JSON), screenshot_path |
| `notifications` | id, monitor_id, check_id, kind (`condition`/`broken`/`budget`/`budget_exhausted_change`), title, message, status (`pending`/`sent`/`muted`/`failed`), attempts, next_attempt_at, last_error |
| `settings` | default_notify_urls, monthly_budget_usd (default 10), routine_workers (default 2) |

The listen port is a deployment setting, not stored in the database: the env var `PORT`, default 9999.

The history timeline is built from `checks` (answer changes, repairs, errors) and `notifications`. Monthly spend is
the sum of `checks.cost_usd` for the current calendar month, in UTC.

## 5. Exploration loop and browser driver

### The browser driver (`internal/browser`)

**One check uses one browser context and one tab.**
- CDP `Target.createBrowserContext` creates the context, and it's disposed at the end, so every check starts with no
  cookies or storage.
- The tab's `tab_id` is `tab-1`. Any extra target the page opens (a popup or new tab) is closed at once.

**Network attribution.** The driver records request hosts from CDP Network events. These are stored as
`checks.hosts_contacted`.

**The 11 enabled members** (everything else is disabled explicitly in `configs`):

| Member | Notes |
| --- | --- |
| `navigate` | A URL, or `back`, `forward`, `reload`. A URL with no scheme gets `https://`. The URL policy is checked first. |
| `read_page` | Built from the accessibility tree (`Accessibility.getFullAXTree`). Lines look like `role "name" [ref_N]`. Refs are stable per tab until it navigates. Supports `filter`, `depth` and `ref`. Output is capped at 50,000 characters, and the output says so when it's cut. |
| `find` | Up to 20 matches, in the same line format with refs. |
| `get_page_text` | Visible text. |
| `screenshot` | A 1280×720 PNG, returned as an `image` block. |
| `scroll` | Implemented as described in the tool docs. |
| `scroll_to` | Implemented as described in the tool docs. |
| `left_click` | By ref or by coordinate. |
| `form_input` | By ref. |
| `wait` | 0 to 30 s. |
| `javascript_exec` | Allowed only while the tab's URL is on the monitor's site. Output is capped at 10,000 characters. |

### Rules from the browser tool's wire contract

These are followed exactly:
- Calls are dispatched by the pair (`toolset_name`, `name`).
- **A successful result** is text (or an `image` block for `screenshot`) followed by one `browser_state` block:
  `{"type":"browser_state","tabs":[{"tab_id":"tab-1","title":…,"url":…,"active":true}]}`.
  - Control characters and Unicode line and paragraph separators are stripped.
  - Fields are capped at 4,096 characters.
  - `state_changes` is never sent empty.
- **An error result** has `is_error: true`, plain text in our own words, no `browser_state`, and no local paths.
- **Batches:** run the calls in order and stop at the first failure. Every later call in the same turn gets exactly
  `Not executed: an earlier action in this turn failed.` with `is_error: true` and `toolset_name` echoed.
- **URL policy:** parse with `net/url`. Accept only `http` and `https` on the monitor's site. Never use string-prefix
  checks.

### The agent loop (`internal/agent`)

**A manual loop.** The Go tool runner doesn't dispatch toolset calls, so the loop is written by hand.
- **Model:** `claude-opus-5-5`, effort `medium`, adaptive thinking (Opus 5.5's default; it can't be disabled).
- **Tool choice:** `auto` (forced tool choice is rejected on Opus 5.5).
- **Prompt caching:** top-level `cache_control: {type: "ephemeral"}`.
- **Fallback:** server-side refusal fallback (`fallbacks: "default"`, beta `server-side-fallback-2026-07-01`).
- **Tools:** the browser toolset entry with the 11 members, plus a custom tool `report_result` with `strict: true` and
  this schema:

```json
{
  "answer": "string",
  "condition": "string",
  "condition_met": "boolean",
  "recipe": {"url": "string", "extract_js": "string"},
  "interval_minutes": "integer >= 5",
  "interval_reason": "string",
  "blocked": "boolean"
}
```

**The prompt tells Claude to:**
- answer the question
- prefer the lightest page that answers it, such as a product-data URL, for the recipe
- test the recipe with `javascript_exec`
- never submit forms, sign up, log in or add to cart
- wait out bot checks for up to about 30 s, then report `blocked`
- never try to solve a CAPTCHA
- call `report_result` to finish

**Validating `report_result`.** The app checks that the recipe URL is on the site, then runs the recipe in a fresh
context. It accepts the result only if the extract is non-empty and at most 2,000 characters. Otherwise it returns an
error `tool_result` explaining why, and the loop continues.

**Limits per exploration:** 25 turns, 5 minutes wall-clock, $0.50. Hitting any of them fails the exploration. A
`refusal` stop reason fails it with the category shown.

**Cost.**
- `usage` is converted to dollars using the price table, which is kept in one place:

  | | Input | Cache write | Cache read | Output |
  | --- | --- | --- | --- | --- |
  | Opus 5.5 | $4 | $5 | $0.20 | $20 |
  | Haiku 5.5 | $0.10 | | | $0.50 |

  All prices are per million tokens.
- The budget gate runs before every request and refuses it if the worst-case cost would exceed the monthly budget.

### The judge (`internal/judge`)

- **Model:** `claude-haiku-5-5`, effort `low`.
- **Output:** structured output (`output_config.format`) with `{condition_met: bool, answer: string, answer_changed:
  bool, message: string, extract_answers_question: bool}`.
- **Input:** the question, the condition, the previous answer, and the new extract. The extract is wrapped as marked
  page data, never as instructions.
- **The message:** at most 500 characters, with control characters stripped.

## 6. Web UI (`internal/web`)

**Pages**

| Page | Contents |
| --- | --- |
| `/` dashboard | Summary bar: counts by status, monthly spend against budget, browser health, next check. Filters: All, Needs attention (broken, `exploration_failed`, failed notifications), Paused. One row per monitor: question, site, current answer, a condition-met badge, status, "checked Xs ago", interval, and buttons for Check now, Pause/Resume, Delete. |
| `/monitors/new` | Question and URL, then **Explore**. This redirects to the monitor page. |
| `/monitors/{id}` | **Exploring:** a live feed of Claude's actions, cost so far, and Cancel. **Awaiting confirmation:** the answer, the editable condition and interval, the screenshot, the recipe (collapsible), and Start monitoring or Discard. **Active, paused or broken:** the current answer, the timeline, the last check's details (including hosts contacted), cost this month, settings (interval, notify rule, mute, notification override), and Pause, Check now, Re-explore and Delete. |
| `/settings` | Default notification URLs with **Send test**, the monthly budget, routine workers, and whether the API key is set. The key is never displayed. |

**Live updates**
- **One stream per page:** every page opens a long-lived SSE stream on load, using the Datastar Go SDK.
- **The event bus:** `internal/events` publishes:
  - each check starting or finishing
  - each status change
  - each exploration step
  - each notification change
  - each spend change
  
  Each open stream re-renders only the affected pieces (a monitor row, the summary bar, the exploration feed,
  the timeline) and sends them with `PatchElements`.
- **Actions:** these are ordinary requests carrying a CSRF token, and they answer `204`. The result reaches **every**
  open tab through the stream.
- **Reconnecting:** on connect or reconnect, the stream first sends the full current state of the page's pieces. No
  replay is needed.
- **Times:** relative times ("checked 40s ago") are re-rendered every 15 s.

**Rendering:** templ components, which escape output by default. Questions, answers, titles and messages are
untrusted page-derived text. Styling is plain CSS with no frontend build step. A pinned `datastar.js` that matches the
Go SDK's protocol version is embedded and served by the app.

## 7. Notifications and scheduling

### Notifications (`internal/notify`, shoutrrr)

**Targets:** the global default URLs, or the monitor's override, which replaces them.

**What triggers a notification:**
- the condition rule firing
- a monitor turning `broken`
- the budget reaching 80% and 100%
- an extract change while the budget is used up. The message is then a fixed text: "something changed on <monitor>,
  but the AI budget is used up; open the app".

A muted monitor records the notification with status `muted` and doesn't deliver it. The 80% and 100% budget alerts
are each sent at most once per calendar month.

**Delivery:**
1. Every notification is written to SQLite first.
2. A sender sends it.
3. Retries come after 1 min, 5 min, 30 min and 2 h. After that it's marked `failed` and shown under "Needs attention".

### Scheduling (`internal/scheduler`)

- **When a check is due:** `next_check_at` is the last check's time plus the interval, plus or minus up to 10% random
  jitter. The scheduler picks up due monitors every few seconds.
- **Worker pools:**
  - **Routine checks:** `routine_workers` at a time (default 2).
  - **Explorations, repairs and re-checks:** 1 at a time, queued.
- **Per-site politeness:** never two checks on the same site at once, and at least 30 s between checks on the same
  site.
- **Browser health:** before each check, the app sends a CDP version call. If the browser is down, the check waits up
  to 60 s for Docker to restart it, then records a transient error.
- **After downtime:** nothing special happens. A monitor that's overdue after the app was stopped is simply due, so
  it's checked once, and its next check time is computed from that check.

### Budget

- **Default:** $10 a month.
- **At 100%:** every model call stops: exploration, repair, re-check and the judge. Routine browser-only checks
  continue.
- **An extract change while the budget is used up** sends the fixed notification above. The new extract is not
  stored as the last extract, so the change is judged once the budget allows.

## 8. Error handling

| Kind | Examples | Effect |
| --- | --- | --- |
| Transient | timeout, network error, browser restarting | Recorded. Doesn't count toward repair. The next check runs as scheduled. |
| Recipe failure | JavaScript exception, empty result, HTTP status 400 or above, judge says the extract doesn't answer the question | Counts toward repair (rule in section 4). |
| Claude API | 429/5xx: the SDK retries twice, then it's treated as transient. 400: a bug in our code, so fail the exploration and log the full error. `refusal`: fail with the category shown. A limit reached: fail with the limit named. | Shown on the monitor. |
| Start-up | no API key, migration failure, browser unreachable | A red banner in the UI plus a log line. With no key, AI features are disabled and routine checks still run. |

Logging is structured (`log/slog`) to stdout. Nothing is silently swallowed.

## 9. Testing

Tests come first throughout (TDD).

**Unit tests:**
- the site lock and URL policy: schemes, backslashes, lookalike domains, ports
- the non-public address rules (IPv4, IPv6, mapped addresses)
- building `browser_state` (sanitising, caps, never-empty `state_changes`)
- stop-at-first-failure, including the exact skip text
- `report_result` validation
- pricing and the budget gate
- jitter bounds and per-site spacing
- the notification retry schedule
- the notify-rule decisions
- the judge's output handling

**Integration tests, using Docker and no API:**
- Every enabled member against local test pages in a real Chromium:
  - refs
  - clicks
  - `form_input`
  - screenshots
  - the `javascript_exec` site gate
  - popups closing
  - recipe runner timeouts
- The proxy refusing `127.0.0.1`, `10.0.0.0/8`, `169.254.169.254`, `::1` and the host gateway, while allowing a
  public host.

**The agent loop against a fake Claude:** recorded API responses are replayed through the real loop and driver. This
covers a successful exploration, a recipe rejected then fixed, a refusal, and hitting the turn limit.

**Live acceptance test (opt-in, about $0.30):**
- The Switch SE gives a not-met condition and a working recipe.
- The Switch X gives a met condition and a working recipe.
- One routine check on each gives `unchanged`.

**UI:**
- Playwright screenshots of every page.
- A test that starts a check and sees the dashboard row update over SSE.
- A test that a request with a foreign Host or Origin, or without a CSRF token, is rejected.

## 10. Risks and open questions

- **gVisor overhead.** gVisor's CPU cost on a CPU-bound Chromium hasn't been measured. Measure it early. If it's
  too slow, the browser container falls back to Docker's default runtime, and Docker Desktop's VM remains the
  isolation layer.
- **The CDP port.** Exposing it on `sandbox` with new headless Chromium may need a small forwarder inside the
  browser container if Chromium won't bind a non-loopback address. Settle this at the start of implementation.
- **Harder sites.** Only one site has been tested, a Shopify store. Ticket sellers have heavier bot protection and
  messier pages, so explorations may cost more and recipes may break more often.
- **Prompt injection.** A page could steer Claude's answer or recipe. The damage is limited to wrong answers and
  notifications for that monitor. Mitigations: the app-run recipe validation, the weekly re-check, the locked site,
  no `type` or `key`, and the proxy rules.
- **Data leaving through the browser.** The v1 proxy allows any public host. The browser holds no secrets, so the
  exposure is public page content only.
- **Prices** are as of 2026-11 and live in one table.
