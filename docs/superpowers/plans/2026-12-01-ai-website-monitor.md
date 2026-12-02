# Artificial intelligence (AI) website monitor: implementation plan

**Spec:** `docs/superpowers/specs/2026-12-01-ai-website-monitor-design.md`, revision 2. Section numbers below (§)
refer to it.

**Goal:** a containerized Go and Datastar web app on `localhost:9999`. Claude explores a page once in a locked-down
Chromium and writes a recipe. Scheduled checks run the recipe without a model, and the app sends the user a
notification when the answer changes.

**Architecture:** three containers (§3).

- `app`: Go. UI, scheduler, agent, judge, notifications, SQLite.
- `browser`: Debian Chromium, headed under Xvfb, with a CDP forwarder.
- `proxy`: Go. Egress filter.

**Tech stack:**

- Go 1.26 (module `changedetection`)
- `anthropic-sdk-go/v2`
- `datastar-go`
- templ
- chromedp
- shoutrrr
- `modernc.org/sqlite` with sqlc and goose
- Docker Compose (Docker 28 or newer)
- Playwright for UI tests

## Conventions for every task

- **Test-driven development (TDD).** Write the failing test first. Run it and see it fail for the expected reason.
  Then write the smallest implementation that passes, and run it again. Prefer single-test runs, for example `go test
  ./internal/policy -run TestSiteOf -v`.
- **Test levels:**
  - `go test ./...` runs unit tests, with no Docker and no network.
  - `go test -tags integration ./...` needs the test stack running:
    `sudo docker compose -f deploy/compose.yaml -f deploy/compose.test.yaml up -d`. `compose.test.yaml` is an
    override that adds test pages and `PROXY_ALLOW_CIDRS`. Use `sudo` on the VPS, where the user isn't in the docker
    group.
  - `go test -tags live ./...` calls the real API and costs money. It runs only when the task says so, and only after
    asking the user.
- **Code generation** uses go.mod tool directives:
  - `go tool sqlc generate`
  - `go tool templ generate`
  
  The generated code is committed.
- **Commits** are small and use conventional messages (`feat:`, `fix:`, `test:`, `chore:`, `docs:`, `refactor:`), each
  ending with the session's attribution lines. Check `.gitignore` before staging. `.env`, `out/` and `.venv/` are
  never committed.
- **UI tasks** need a visual check with Playwright screenshots (the user's global rule).
- **Fail fast and loud.** No silently swallowed errors, and no defensive checks for impossible cases. Comments explain
  "why", not "what".

## Shared interfaces

Later tasks build on these signatures. Change them only by updating this section first.

```go
// internal/policy
type Site struct{ Domain string }                 // registrable domain, normalised, e.g. "firewalla.com"
func SiteOf(rawURL string) (Site, error)          // normalise, reject IP literals and non-http(s); §4.1
func (s Site) Allows(rawURL string) bool          // http(s), host is s.Domain or a subdomain, parsed with net/url
func IsPublic(ip netip.Addr) bool                 // §3 proxy list; IPv4-mapped addresses checked as IPv4

// internal/browser
type Browser struct{ /* chromedp remote allocator over CDP forwarder, by IP */ }
func Connect(ctx context.Context, cdpAddr string) (*Browser, error)
// not connected yet; WaitHealthy connects it (the app starts while the browser is down)
func New(ctx context.Context, cdpAddr string) *Browser
func (b *Browser) NewSession(ctx context.Context, site policy.Site) (*Session, error) // fresh context + tab-1
func (s *Session) Close() error                                                      // dispose context
func (s *Session) RunRecipe(ctx context.Context, r Recipe) RecipeOutcome             // §4.4 steps 1–2
type RecipeOutcome struct{ Kind OutcomeKind; Extract string; Err string }            // OK | Transient | RecipeFailure

// internal/agent
type Explorer struct{ /* API client, *browser.Browser, store, prices, events */ }
func (e *Explorer) Explore(ctx context.Context, req ExploreRequest) (ExploreResult, error)

// internal/judge
func (j *Judge) JudgeChange(ctx context.Context, in ChangeInput) (ChangeVerdict, error)
func (j *Judge) ConditionMet(ctx context.Context, in ConditionInput) (bool, string, error) // edit and cross-check
func (j *Judge) AnswersDiffer(ctx context.Context, oldAnswer, newAnswer, question string,
    monitorID, checkID int64) (bool, error) // IDs attribute the spend

// internal/monitor (lifecycle service; the domain logic lives here, not in the handlers). It never starts goroutines:
// the scheduler's workers call it.
func (s *Service) ApplyObservation(ctx context.Context, m store.Monitor, o Observation, src Source) error
// Kind: explore | repair | reexplore | crosscheck_escalation; Priority 1 user, 2 repair, 3 escalation
type ExplorationJob struct{ MonitorID int64; Kind JobKind; Priority int; Reason string }
// the scheduler; Enqueue drops a job when one for the monitor is queued or running
type Queue interface{ Enqueue(job ExplorationJob); CancelExploration(monitorID int64) (queued bool) }
type Resolver interface{ LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) } // *net.Resolver
func New(st *store.Store, bus *events.Bus, runner Runner, j Judge, explorer Explorer, queue Queue, resolver Resolver,
    clock Clock, jitter Jitter) *Service
func (s *Service) RunRoutineCheck(ctx context.Context, monitorID int64) error // also clears a Check now request
func (s *Service) RunExploration(ctx context.Context, job ExplorationJob) error // one queued job, on a check of its own
func (s *Service) RunCrossCheck(ctx context.Context, monitorID int64) error   // weekly; the scheduler skips paused monitors
func (s *Service) CheckStale(ctx context.Context) error                       // called periodically
func (s *Service) RecoverAfterRestart(ctx context.Context) error              // once at start-up, before the scheduler
// The person's actions (the web handlers). Errors wrap ErrNotFound, ErrWrongStatus, ErrEmptyQuestion,
// ErrEmptyCondition, ErrInvalidURL, ErrUnresolvableHost, ErrNonPublicHost, ErrIntervalTooShort, ErrInvalidNotifyRule,
// or spend.ErrBudgetExhausted when the judge's baseline can't be paid for (nothing changes then).
func (s *Service) Create(ctx context.Context, question, rawURL string) (int64, error) // queues a JobExplore
func (s *Service) Confirm(ctx context.Context, id int64, condition string, intervalMinutes int) error // Start monitoring
func (s *Service) Discard(ctx context.Context, id int64) error           // awaiting_confirmation or exploration_failed
func (s *Service) RetryExploration(ctx context.Context, id int64) error  // exploration_failed
// exploring; a queued job's failure is recorded here, a running one's by RunExploration
func (s *Service) CancelExploration(ctx context.Context, id int64) error
func (s *Service) Pause(ctx context.Context, id int64) error             // active, broken or repairing
func (s *Service) Resume(ctx context.Context, id int64) error            // back to active, or broken if paused while broken
// sets check_requested; the due query returns it
func (s *Service) CheckNow(ctx context.Context, id int64) error
func (s *Service) ReExplore(ctx context.Context, id int64) error         // queues a priority-1 JobReexplore
func (s *Service) EditCondition(ctx context.Context, id int64, condition string) error
func (s *Service) UpdateSettings(ctx context.Context, id int64, intervalMinutes int, notifyRule string, muted bool,
    overrideURLs string) error
func (s *Service) Delete(ctx context.Context, id int64) error            // rows and screenshots; spend survives

// internal/spend (shared by the explorer and the judge)
func Attempts(msg anthropic.BetaMessage) []Attempt
func WorstCase(model string, estInputTokens, maxTokens int64) float64
func (g *Gate) Allow(ctx context.Context, worstCaseUSD float64) error // wraps ErrBudgetExhausted
func (g *Gate) Crossed(ctx context.Context, now time.Time) ([]int, error)
func (l *Ledger) Record(ctx context.Context, monitorID, checkID *int64, attempts []Attempt) (float64, error)

// internal/scheduler (implements monitor.Queue). New takes no Service, because the Service needs the scheduler as its
// queue first: build the scheduler, then monitor.New(..., sched, ...), then sched.Run(ctx, svc).
type Service interface{ RunRoutineCheck; RunExploration; RunCrossCheck; CheckStale; RecoverAfterRestart } // *monitor.Service
type Browser interface{ WaitHealthy(ctx, max) error; Recycle(ctx) error }                                     // *browser.Browser
type Store interface{ ListDueMonitors; ListMonitorsByStatus; GetMonitor; DeleteOldUnchangedChecks }          // store.Q()
type BudgetAlerts interface{ CheckBudget(ctx context.Context) error }                                        // Phase 8
type Clock interface{ Now() time.Time; NewTicker(d time.Duration) (<-chan time.Time, func()) }               // SystemClock{}
func New(br Browser, st Store, alerts BudgetAlerts, clock Clock) *Scheduler
func (s *Scheduler) Enqueue(job monitor.ExplorationJob)
// removes a queued job, or cancels the running one's context
func (s *Scheduler) CancelExploration(monitorID int64) (queued bool)
func (s *Scheduler) Run(ctx context.Context, svc Service) error // recovery error, or nil once cancelled and jobs returned

// internal/events
func (b *Bus) Publish(e Event)
func (b *Bus) Subscribe() (<-chan Event, func())

// internal/notify
type Sender interface{ Send(url, title, message string) error } // shoutrrr in production, a fake in tests
```

The spec's package list gains `internal/monitor` for the lifecycle service (§4). With the service kept out of `web`
and `scheduler`, its tests can use fakes.

---

## Phase 0: Repository setup

### Task 0.1: Move the spike and start the Go module

**Files:**

- Move to `spike/`: `explore.py`, `routine_check.py`, `cdp_browser.py`, `tests/`, `Dockerfile`, `compose.yaml`,
  `requirements.txt`, `pyproject.toml`, `.env.example`, `.dockerignore`, `README.md`.
- Create: `go.mod`, `Makefile`, root `README.md` (a short placeholder pointing to the spec), and `.gitignore`
  additions (`/data/`, `*.db`, `node_modules/`, `test-results/`).

**Steps:**

1. `git mv` is not available for files that were never committed. Use `mkdir spike && mv … spike/` instead. Then
   check that the spike's tests still pass from their new place:
   `cd spike && uv run --with anthropic==2.15.0 --with websockets==17.4 --with pytest pytest -q`.
   Expected result: 31 passed.
2. `go mod init changedetection`. Then add the tools:
   - `go get -tool github.com/sqlc-dev/sqlc/cmd/sqlc`
   - `go get -tool github.com/a-h/templ/cmd/templ`
3. Add `Makefile` targets:
   - `generate` (sqlc and templ)
   - `test`
   - `test-integration`
   - `up` (`docker compose -f deploy/compose.yaml up --build`)
4. Commit: `chore: move spike to spike/ and initialise Go module`.

---

## Phase 1: Walking skeleton (§10). This is a gate

**Purpose:** before feature work, confirm the target configuration works end to end. Phase 1 code is real code that
later phases extend, not throwaway code.

### Task 1.1: `internal/policy`, the site lock and the non-public address rules

**Files:** `internal/policy/site.go`, `site_test.go`, `addr.go`, `addr_test.go`.

**Tests first (table-driven):**

- **`SiteOf`:**
  - `https://firewalla.com/products/x` gives `firewalla.com`.
  - `https://WWW.Firewalla.COM./x` gives `firewalla.com` (case and trailing dot).
  - An internationalized domain name (IDN) host gives its punycode registrable domain.
  - `https://Foo.Myshopify.com/` gives `foo.myshopify.com` (the review found the case bug here).
  - These all error: `http://192.168.1.1/`, `https://[::1]/`, `ftp://x.com`, `javascript:alert(1)`, `file:///etc/passwd`.
- **`Allows`:**
  - Allowed: the host itself, `www.` and deeper subdomains.
  - Refused: `firewalla.com.evil.com`, `evilfirewalla.com`, `evil.com\@firewalla.com`, `view-source:` and `data:` URLs.
  - A URL with no scheme gets `https://`.
- **`IsPublic`:** it refuses every range in §3, including `0.0.0.0/8`, `240.0.0.0/4`, `64:ff9b::/96`, `2002::/16`,
  `2001::/32` and `::ffff:10.0.0.1`. It allows `1.1.1.1` and `2606:4700::1111`.

**Implementation:**

- Normalise: lowercase, trim the trailing dot, then `idna.Lookup.ToASCII`.
- Find the registrable domain with `publicsuffix.EffectiveTLDPlusOne`.
- Match ranges with `netip.Prefix`.

**Commit:** `feat(policy): site lock and non-public address rules`.

### Task 1.2: `cmd/proxy`, the egress filter

**Files:** `cmd/proxy/main.go`, `internal/proxy/proxy.go`, `proxy_test.go`.

**Tests first** (with `httptest`, an injected resolver and an injected dialer):

- CONNECT to a host that resolves to a public address gets a tunnel to *that IP*. Check the dialer's argument.
- The proxy refuses a host that resolves to `[public, 10.0.0.1]`, with 403.
- A resolver that answers public on its first call and private on its second can't get through: there's exactly one
  resolution per request.
- The proxy refuses port 22. Plain-HTTP forwarding to a public address works.
- `PROXY_ALLOW_CIDRS=172.30.0.0/16` allows a host in that range, and nothing else outside the public rules.
- The proxy logs every connection with its host and decision (`slog`).

**Commit:** `feat(proxy): egress proxy that dials only vetted public IPs`.

### Task 1.3: The browser image

**Files:**

- `deploy/browser/Dockerfile`: `debian:trixie-slim`; the `chromium` version pinned with `apt-get install
  chromium=<version>`; `xvfb`, `xauth`, `socat`, `fonts-liberation`; a non-root user.
- `deploy/browser/entrypoint.sh`:
  - Starts `socat TCP-LISTEN:9223,bind=$(sandbox ip),fork TCP:127.0.0.1:9222` in the background.
  - Then `exec xvfb-run … chromium` with the §3 flags: `--proxy-server`, `--proxy-bypass-list=<-loopback>`,
    `--webrtc-ip-handling-policy=disable_non_proxied_udp`, `--remote-debugging-port=9222`, `--no-sandbox`,
    `--user-data-dir` on tmpfs, `--no-first-run`.
  - Chromium is the main process.

- `deploy/proxy/Dockerfile`: a multi-stage build onto distroless static, running as non-root. It moved here from
  Task 10.1, because compose needs the proxy image in Task 1.4.

**Check:** `docker build deploy/browser` succeeds, and `chromium --version` prints the pinned version.

**Commit:** `feat(deploy): browser image with headed Chromium and CDP forwarder`.

### Task 1.4: Compose networks and the isolation test

**Files:**

- `deploy/compose.yaml`:
  - Services `browser` and `proxy`, plus `app` as a placeholder until Phase 10.
  - Network `sandbox`: `internal: true`, a fixed subnet `172.30.0.0/24`, and the driver option
    `com.docker.network.bridge.gateway_mode_ipv4: isolated`.
  - Network `egress`.
  - Browser hardening as in §3: `init`, `shm_size`, `read_only` with tmpfs, `cap_drop`, `no-new-privileges`, limits,
    `restart: always`.
- `deploy/compose.test.yaml`: the same, plus a `testpages` nginx service on `sandbox` and
  `PROXY_ALLOW_CIDRS=172.30.0.0/24` on the proxy.
- `deploy/tests/isolation.sh`: run with `docker compose exec browser`.

**`isolation.sh` asserts:**

- It **can't** reach the gateway IP on any port, `169.254.169.254`, or a local area network (LAN) address passed in
  as an argument.
- Task 10.1 adds the check that it can't reach `app:9999`. That protection is the app's listener filter (Task 9.1),
  which doesn't exist yet.
- `curl -x http://proxy:3128 https://example.com` **works**.
- A direct `curl https://example.com` **fails** (no route).

**Run** the isolation test on this Linux VPS. Note in the results whether Docker accepted and enforced
`gateway_mode_ipv4: isolated`.

**Commit:** `feat(deploy): sandbox network and isolation test`.

### Task 1.4b: Hardening from the Task 1.3/1.4 findings

1. **`PROXY_DENY_CIDRS`** (TDD in `internal/proxy`): an optional extra deny list, checked before `AllowCIDRs`. Hosts
   with a public IP need it, such as the VPS, where the host's own address is "public". Without it, the browser could
   reach host services through the proxy, appearing to come from a private source address. Compose passes
   `${PROXY_DENY_CIDRS:-}`. If the variable has a value, `isolation.sh` checks that the host's public IP through the
   proxy gets 403.
2. **Chromium's own sandbox:** try running without `--no-sandbox`. Use a seccomp profile that allows the user
   namespaces that Chromium's sandbox needs (`security_opt: seccomp=…`). Add whatever AppArmor setting the Ubuntu
   24.04 host requires. Adopt it if Chromium runs and `chrome://sandbox` reports the namespace sandbox; otherwise
   record why not. A renderer exploit then stays inside Chromium's sandbox instead of owning the container.
3. **Background traffic:** add `--disable-background-networking`, `--disable-component-update` and
   `--disable-sync`. Check that the proxy's log shows no Google hosts while the browser is idle.
4. **Chromium version:** install the latest `chromium` at build time instead of pinning it. A pinned browser misses
   security fixes. Debian's mirrors also carry only the current version, so a pin breaks the build anyway. Record the
   installed version as an image label. Print it at start-up too.
5. **A root `.dockerignore`** that excludes `.env`, `.git`, `spike/`, `data/` and `out/`. Build hosts without buildx
   ignore the per-Dockerfile ignore files.

**Commit:** `fix(deploy): harden proxy and browser after skeleton findings`.

### Task 1.5: The minimal browser driver

**Files:** `internal/browser/browser.go`, `session.go`, `session_integration_test.go` (build tag `integration`), and
`testpages/` (static HTML served by the `testpages` service).

**Integration tests first:**

- `Connect` resolves `browser` to its IP and connects to `IP:9223`.
- `NewSession` creates a context with raw CDP: `Target.createBrowserContext`, then `Target.createTarget{newWindow:
  true}`, then `chromedp.WithTargetID`. It applies `Emulation.setDeviceMetricsOverride(1280,720,1)`.
- A screenshot of `testpages/index.html` is exactly 1280×720.
- JavaScript run after navigation to a test page returns `document.title`.
- `Close` disposes the context, and a second session sees no cookie set by the first.

**Commit:** `feat(browser): sessions in fresh browser contexts over CDP`.

### Task 1.6: The skeleton exploration (`cmd/skeleton`), live

**Files:** `cmd/skeleton/main.go`, plus the minimum of `internal/agent` and `internal/browser`:

- the toolset entry with the 9 members
- the dispatcher with stop-at-first-failure
- `navigate`, `get_page_text`, `screenshot`, `left_click`, `wait`, `javascript_exec`
- `read_page` from the accessibility tree
- `report_result` handling
- pricing for each try, printed at the end

Phase 3 hardens these with full tests. Here, write unit tests only for the dispatcher's stop-at-first-failure rule and
`browser_state` building. Those are wire-contract rules, and getting them wrong causes 400s.

**Live run.** Ask the user before running. It costs about $0.40.

- **Sites:**
  - `explore switch-se https://firewalla.com/products/firewalla-switch-se "Can the Firewalla Switch SE be bought right now?"`
  - `explore switch-x …`
  - **One harder site:** ask the user for the URL, for example a Pearl Jam ticket page.
- **Record** in `docs/skeleton-results.md`:
  - whether it got past the bot check
  - the answer, checked against the site
  - the recipe
  - steps and cost
  - whether `read_page` from the accessibility tree was usable

**gVisor (Linux only).** Ask the user before installing `runsc` on the VPS. Then run one routine check in a loop 20
times, with and without `runtime: runsc`, and record the checks per minute.

**Commit:** `feat: walking skeleton exploration in the target configuration`, then `docs: skeleton results`.

### Task 1.7: Gate, review the skeleton results with the user

Present `docs/skeleton-results.md`. If anything failed, update the spec (and this plan) before continuing. Phases
2–10 assume the skeleton passed.

**Gate passed on 2026-12-01.** The user's decisions:

- **A.** Logins stay out of v1. `report_result` gets an `outcome` (`answered`, `blocked`, `needs_login`,
  `not_found`), and only `answered` can become a monitor.
- **B.** `find` is enabled as the 10th member.
- **C.** gVisor stays optional (`deploy/compose.gvisor.yaml`).

Also adopted from the results: the prompt points at data URLs more explicitly, and the recipe runner now waits for
`DOMContentLoaded`. The spec reflects all of this.

**Phase 1 already built parts of later tasks**:

- the wire layer and dispatcher (`internal/agent`)
- 7 members and the after-action site lock (`internal/browser`)
- `EvalOnSite`
- pricing for each try
- the request builder, the loop and `report_result` validation

Later tasks **extend and harden that code** with the tests they list. They don't recreate it. Where a task's file
names differ from what exists, keep the existing files.

---

## Phase 2: Storage, spend and events

### Task 2.1: Schema, migrations and sqlc queries

**Files:**

- `internal/store/migrations/00001_init.sql`: every table in §4 "Data model", with `CHECK` constraints for the
  enums and indexes on `monitors(next_check_at)`, `checks(monitor_id, started_at)`, `spend(at)` and
  `notifications(status, next_attempt_at)`.
- `internal/store/queries/*.sql`
- `sqlc.yaml`: engine `sqlite`, schema from the migrations directory.
- `internal/store/db.go`: open the database with write-ahead logging (WAL) and `foreign_keys=on`, and run goose
  migrations from `embed.FS`.
- `db_test.go`

**Tests first** (a temp-file database):

- Migrations apply to an empty database.
- Insert a monitor and read it back.
- A monitor's deletion cascades to its checks, recipes and notifications, but `spend.monitor_id` becomes `NULL` and
  the row in `spend` survives.
- `spend` has no update or delete query in `queries/` (check by grepping the queries directory in the test).

**Commit:** `feat(store): SQLite schema, goose migrations and sqlc queries`.

### Task 2.2: Pricing, the spend ledger and the budget gate

**Files:** `internal/spend/` (pricing, `Ledger`, `Gate`, `WorstCase`) and the migration `00002_budget_alerts.sql`.
The pricing code moved out of `internal/agent` so that the explorer and the judge share it. **Done:** `1759ee4`,
`9e7fa48`.

**Tests first:**

- For a usage with two iterations (Opus 5.5, then a fallback model), each one gets its own model's rate.
- An unknown model logs an error and uses the highest rates.
- Cache writes and cache reads have separate prices.
- **The gate:**
  - With spend $9.80 of $10, it refuses a request whose worst case is $0.25, and allows one of $0.15.
  - The worst case uses the most expensive possible fallback model.
- The gate reports 80% and 100% crossings once per calendar month (UTC).

**Commit:** `feat(agent): per-attempt pricing, spend ledger and budget gate`.

### Task 2.3: The event bus

**Files:** `internal/events/bus.go`, `bus_test.go`.

**Tests:**

- Publish reaches every subscriber.
- The cancel function that `Subscribe` returns ends the subscription.
- A slow subscriber doesn't block others: buffered channels drop the *oldest* event, which is safe because streams
  re-render the full piece.

**Commit:** `feat(events): in-process event bus`.

---

## Phase 3: The complete browser driver (§5)

### Task 3.1: Wire-contract helpers

**Files:** `internal/browser/wire.go`, `wire_test.go`.

**Tests first:**

- `browser_state` has exactly one active tab `tab-1`, control characters and U+2028/U+2029 stripped, fields capped
  at 4,096 characters, and `state_changes` left out when empty.
- Error results never contain `/data` or `/tmp` paths.
- The skip text is exactly `Not executed: an earlier action in this turn failed.`
- Member results carry `toolset_name: "browser"`. A skipped `report_result` has no `toolset_name`.

**Commit:** `feat(browser): browser tool wire-contract helpers`.

### Task 3.2: The 10 members, as integration tests against test pages

**Files:** `internal/browser/members.go`, `readpage.go`, `members_integration_test.go`, `testpages/*.html`.

**Tests first, one test page per behaviour:**

- **`navigate`:** a URL, `back`, `forward` and `reload`; a missing scheme gets `https://`; it refuses an off-site URL
  before loading.
- **`read_page`:** `role "name" [ref_N]` lines; refs stay stable across two reads; they reset after navigation;
  `filter: interactive`; `depth`; a `ref` subtree; truncation at 50,000 characters with a notice.
- **`find`:** a case-insensitive match on names and roles; at most 20 lines, with refs that `left_click` accepts; an
  empty result says so.
- **`get_page_text`:** visible text only, capped at 50,000 characters with a notice.
- **`screenshot`:** a 1280×720 PNG.
- **`scroll`:** it changes the scroll position.
- **`left_click`:** by ref and by coordinate; it changes the page.
- **`form_input`:** sets a `<select>` and a text `<input>`.
- **`wait`:** refuses a duration outside 0–30 s.
- **`javascript_exec`:**
  - It runs on the site.
  - It refuses to run when the tab's URL is off the site.
  - Output is capped at 10,000 characters.
  - Non-string values come back as JSON.

**Commit:** `feat(browser): browser toolset members`.

### Task 3.3: Session hygiene and the after-action site check

**Tests first:**

- A link on a test page goes to an off-site host. After `left_click`, the result is the error "The page left
  \<site>…", and the tab is on `about:blank`.
- A redirect off the site behaves the same.
- `window.open` leaves exactly one target in the context.
- A download link creates no download.
- After `alert()`, the next result includes "A dialog was dismissed: alert".

**Commit:** `feat(browser): popups, downloads, dialogs and post-action site lock`.

### Task 3.4: The recipe runner

**Files:** `internal/browser/recipe.go`, `recipe_integration_test.go`.

**Tests first:**

- **OK:**
  - an extract from a static page
  - an extract from a page that renders after 3 s (retried within 15 s)
  - a page whose images never finish loading still succeeds, because the runner waits for `DOMContentLoaded`, not
    `load`
- **Recipe failure:**
  - JavaScript that keeps throwing for more than 15 s
  - an empty result after 15 s
  - a main document with status 404
  - a redirect off the site
- **Transient:**
  - a main document with status 403, 429 or 503
  - a load timeout over 30 s (a test page that never finishes)

The main-document status comes from CDP `Network.responseReceived` for the top frame.

**Commit:** `feat(browser): recipe runner with outcome classification`.

### Task 3.5: Browser health and recycling

**Tests:**

- `Healthy()` returns false when the CDP forwarder is unreachable. `WaitHealthy(60s)` succeeds after the browser's
  container restarts (integration: `docker compose restart browser`).
- `Recycle()` sends `Browser.close`. The container comes back, and a new `Connect` works.

**Commit:** `feat(browser): health check and recycling`.

---

## Phase 4: The exploration loop (§5)

### Task 4.1: The request builder

**Files:** `internal/agent/request.go`, `request_test.go`.

**Tests first.** The test marshals the request to JSON and runs the assertions on the JSON:

- The model is `claude-opus-5-5`, effort `medium`, `max_tokens` 8000.
- `tool_choice` is `auto`.
- The entry for the toolset enables exactly the 10 members and disables every other member explicitly.
- `report_result` has `strict: true`, no `minimum` keyword, a nullable `recipe`, and an `outcome` enum
  (`answered`, `blocked`, `needs_login`, `not_found`) in place of `blocked`.
- Top-level `cache_control` is present. This test catches the zero-value-struct trap.
- `fallbacks: "default"` and the beta `server-side-fallback-2026-07-01` are present.

**Commit:** `feat(agent): exploration request builder`.

### Task 4.2: The loop, tested against a fake Claude

**Files:** `internal/agent/explorer.go`, `explorer_test.go`, `testdata/*.json` (recorded responses), and a fake API
`httptest.Server` that serves the scripted responses and records each request.

**Tests first** (the real driver runs against test pages, so these use the `integration` tag):

- **Happy path:** navigate, read, test the recipe, then `report_result`. The app accepts the result after it runs the
  recipe. It writes one spend row per try.
- **A recipe that returns empty:** the error `tool_result` text tells Claude to fix it. The app accepts a second
  `report_result`.
- **Each outcome other than `answered`** (`blocked`, `needs_login`, `not_found`), with `recipe: null`, fails with
  that reason. The app runs no recipe.
- **`answered` with `recipe: null`:** the error `tool_result` asks for a recipe.
- **`end_turn` without `report_result`:** one nudge, then the exploration fails.
- **`refusal`:** fails with the category.
- **Limits:** 25 turns; 5 minutes (with an injected clock); $0.50 (with injected pricing).
- **A batch where call 2 of 3 fails:** call 3 gets the skip text.
- **A fallback iteration** gets the fallback model's rate.
- **The event bus** receives one event per step.
- **A cancelled context** stops the loop within one step. The app records the exploration as failed ("cancelled")
  and disposes of the browser context.
- **A successful exploration** saves a 1280×720 screenshot under `/data/screenshots/` and records its path on the
  check.

**Commit:** `feat(agent): exploration loop with report_result validation`.

### Task 4.3: Prompts

**Files:** `internal/agent/prompts.go`, holding the exploration and repair prompts with the rules from §5.

**Test:** a snapshot test that the prompts mention every rule:

- lightest page, naming data URLs such as `/products/<handle>.js`
- test with `javascript_exec`
- no forms, signups, logins or cart
- 30 s bot wait, then `outcome: "blocked"`
- `needs_login` and `not_found`, instead of guessing
- no CAPTCHA
- finish with `report_result`

**Commit:** `feat(agent): exploration and repair prompts`.

---

## Phase 5: The judge (§5)

### Task 5.1: `internal/judge`

**Files:** `internal/judge/judge.go`, `judge_test.go`, using the fake API from 4.2.

**Tests first:**

- The request uses `claude-haiku-5-5`, effort `low`, and `output_config.format` with the §5 schema.
- Page text sits inside a clearly marked data block.
- The message is capped at 500 characters with control characters stripped.
- `ConditionMet` truncates page text at 20,000 characters.
- `AnswersDiffer` works.
- The judge writes spend for each call.
- The budget gate refuses when the budget is exhausted.

**Commit:** `feat(judge): Haiku judge with structured output`.

---

## Phase 6: The monitor lifecycle (`internal/monitor`, §4)

These are all unit tests with fakes for the browser, explorer, judge, notifier and clock.

### Task 6.1: `ApplyObservation` and the notification rules

**Tests first:**

- **`becomes_true`:** false→true sends a notification. true→true, true→false and false→false don't.
- **`any_change`:** sends a notification only when the answers differ (for routine checks from the judge's
  `answer_changed`, for explorations from `AnswersDiffer`).
- **Baselines** (Start monitoring, Edit condition) never send a notification.
- **Muted:** the app stores the notification as `muted`.
- Every call adds a timeline entry with its source.

**Commit:** `feat(monitor): apply observation and notify rules`.

### Task 6.2: The routine check

**Tests first:**

- **Unchanged:** no judge call; `consecutive_failures` reset; `last_success_at` set.
- **Changed:**
  - It confirms with a second run.
  - If the second run differs, it's a transient error and the judge isn't called.
  - If the second run confirms it: the app calls the judge, applies the observation and updates `last_extract`.
- **The judge says the extract doesn't answer the question:** a recipe failure. The app doesn't store the extract and
  sends no notification.
- **Transient:** the counter doesn't change.
- **Two recipe failures in a row:** the app queues a repair.
- **Budget used up and the extract changed:**
  - One `budget_exhausted_change` notification per distinct hash of the extract.
  - `last_extract` stays the same.

**Commit:** `feat(monitor): routine check flow`.

### Task 6.3: Repair, broken, stale, cross-check, re-explore

**Tests first:**

- **A successful repair:** replaces and retires the recipe, sets the status `active`, and applies the observation. A
  repair that finds "in stock" sends a notification.
- **Two failed repairs in a row** turn the monitor `broken` and send an alert.
- **A fourth repair within 7 days** turns it `broken`.
- **A successful re-explore** sets a `broken` monitor to `active`.
- **Stale:**
  - The app sets it after max(24 h, 3 × interval) without a success, with one notification.
  - A success clears it.
  - Never while paused.
  - The timer resets on resume.
- **Cross-check:**
  - When the judge agrees: recorded, and no exploration.
  - When it disagrees: the app queues a priority-3 exploration.
  - If the escalation fails: recorded, and nothing else changes.

**Commit:** `feat(monitor): repair, broken, stale and cross-check flows`.

### Task 6.4: Create, confirm, pause, check now, edit and delete; restart recovery

**Tests first:**

- **Create:** refuses IP-literal URLs, non-http(s) URLs and hosts that resolve to non-public addresses; stores `site`
  from `SiteOf`.
- **Confirm:** it refuses an interval below 5; Start monitoring sets the baseline without sending a notification.
- **Pause:** blocks scheduling and repair. Check now works while paused, and counts failures without repairing.
- **Edit condition:** re-evaluates through the judge as a baseline; the app refuses it while the month has no budget
  left.
- **Delete:** removes the monitor's rows and screenshot files, and the spend survives.
- **Start-up recovery:**
  - `exploring` becomes `exploration_failed` ("app restarted").
  - `repairing` becomes `active`, with the counter kept.

**Commit:** `feat(monitor): create, confirm, controls and restart recovery`.

---

## Phase 7: The scheduler (§7)

### Task 7.1: `internal/scheduler`

**Tests first** (with a fake clock):

- **Jitter:** `next_check_at` is within ±10% of the interval.
- **Due selection:** the scheduler picks due monitors, not paused ones.
- **Workers:** at most 2 routine checks at once.
- **The exploration queue:** 1 at a time, in this order: the ones the user started, repairs, and cross-check
  escalations.
- **Per-site spacing:** never two checks on one site at once; at least 10 s apart.
- **Browser down:** the check waits up to 60 s, then records a transient error.
- **Daily retention:** deletes `unchanged` routine checks older than 30 days.
- **Weekly cross-checks:** queued on time.
- **Recycling:** the hourly browser recycle runs only when idle.

**Commit:** `feat(scheduler): due checks, worker pools and per-site spacing`.

---

## Phase 8: Notifications (§7)

### Task 8.1: `internal/notify`

**Tests first** (with a fake `Sender`):

- **Retries** follow 1 m, 5 m, 30 m and 2 h, then `failed`, all with a fake clock.
- **Restart:** pending notifications resume after a restart (read from the database).
- **The override** replaces the defaults.
- **Redaction:** the app stores an error such as `Post "https://hooks.slack.com/services/T0/B0/SECRET": dial tcp …`
  as `Post "https://hooks.slack.com/***": dial tcp …`. It redacts credentials in `smtp://user:pass@…` too.
- **Send test:** delivers once and has no retry entry.
- **Budget alerts:** an 80% or 100% crossing reported by the budget gate (2.2) creates exactly one `budget`
  notification per crossing per month.

**Implementation:** the production `Sender` wraps `shoutrrr.Send`.

**Commit:** `feat(notify): shoutrrr delivery with retries and redaction`.

---

## Phase 9: The web UI (§6)

### Task 9.1: The server, its security and static files

**Files:** `internal/web/server.go`, `security.go`, `security_test.go`, `static.go`, `web/static/app.css`,
`web/static/datastar.js`, and `internal/web/components/layout.templ`.

`datastar.js` is the client release that matches the datastar-go protocol version, downloaded once and committed with
its version recorded.

**Tests first:**

- **The listener filter:** the server closes a connection from `172.30.0.5` (the sandbox subnet) before HTTP. It
  serves one from `172.31.0.5`.
- **Host:** `Host: evil.com` gives 403; `localhost:9999` and `127.0.0.1:9999` give 200.
- **Cross-origin:** `http.CrossOriginProtection` rejects a cross-origin POST and allows a same-origin one.
- **Static files:** the server serves `datastar.js` from the embed.
- **The start-up banner:** with no `ANTHROPIC_API_KEY`, every page shows a red banner, AI actions answer 409 with a
  message, and routine checks still run. A browser unreachable at start-up and a failed migration each show their own
  banner text and log line (§8).

**Commit:** `feat(web): server with listener filter, host and cross-origin checks`.

### Task 9.2: The dashboard and its live stream

**Files:** `internal/web/dashboard.go`, `components/dashboard.templ`, `stream.go`, `stream_test.go`.

**Tests first:**

- `GET /stream/dashboard` first sends the full summary and every row as `datastar-patch-elements` events.
- A published `CheckFinished` event sends exactly that row.
- Relative times are re-sent every 15 s (fake clock).
- **Page-derived text is never inside a `data-*` attribute value:** a render test with a question containing `');alert(1);//`
  shows it only escaped, in element content.

**Visual check:** run the app with seeded data, take a Playwright screenshot of `/`, and check it against the §6
layout.

**Commit:** `feat(web): live dashboard over Datastar SSE`.

### Task 9.3: The monitor pages and actions

**Files:** `internal/web/monitors.go`, `components/monitor_*.templ`, `monitors_test.go`.

**Tests first:**

- `POST /monitors` with a question and URL creates the monitor and redirects.
- The exploring view streams feed entries from step events.
- **Confirm:** after an edit to the condition and the interval, Start monitoring gives `active`.
- **Actions:** Pause, Resume, Check now, Re-explore and Delete each return 204, and the change arrives through the
  stream to **two** subscribers.
- Cancel stops an exploration.

**Visual check:** Playwright screenshots of each view: new, exploring, confirm, active, broken.

**Commit:** `feat(web): monitor pages and actions`.

### Task 9.4: Settings

**Tests first:**

- The page saves notification URLs.
- Send test reports success or a redacted failure.
- The page saves and validates the budget (a positive number).
- The API key shows only as "set" or "missing".

**Visual check:** a Playwright screenshot.

**Commit:** `feat(web): settings page`.

### Task 9.5: Playwright end-to-end

**Files:** `e2e/` (Playwright with TypeScript), run against `docker compose -f deploy/compose.test.yaml` with a fake
API server for Claude.

**Tests:**

1. Create a monitor against a test page.
2. Watch the live exploration feed.
3. Confirm.
4. Change the test page so the extract changes.
5. Click Check now.
6. See the row update without a reload, and a notification captured by the fake sender.

**Commit:** `test(e2e): end-to-end monitor flow`.

---

## Phase 10: Packaging and acceptance

### Task 10.1: The app image and the final compose file

**Files:**

- `deploy/app/Dockerfile`: a multi-stage build producing a static Go binary on a distroless base, running as
  non-root.
- `deploy/tests/isolation.sh`: add the check that the browser can't reach `app:9999`
- `deploy/compose.yaml`: the real `app` service on `127.0.0.1:${PORT:-9999}`, `env_file: .env`, volume `data`, and
  networks `sandbox` and `egress`.
- `deploy/compose.gvisor.yaml`
- `.env.example`
- `README.md`: install, run, gVisor, and requirements (Docker 28 or newer).

**Check:** `make up` on this VPS. `curl -H 'Host: localhost:9999' http://127.0.0.1:9999/` returns 200.
`isolation.sh` passes against the full stack.

**Commit:** `feat(deploy): app image and production compose`.

### Task 10.2: Live acceptance (opt-in, about $0.30; ask the user first)

**File:** `internal/acceptance/acceptance_live_test.go` (build tag `live`).

**The test:**

- Explore the Switch SE and the Switch X.
- Each `condition_met` must equal what the store's product JSON says at test time, fetched through the proxied
  browser.
- Each gets a working recipe, then one routine check that gives `unchanged`.

**Commit:** `test: live acceptance against firewalla.com`.

### Task 10.3: Hand-over

**Steps:**

1. Run the full suites: `make test`, `make test-integration`, `npx playwright test`. Report the results verbatim.
2. Walk the user through running it on their laptop with Docker Desktop.
3. Update the memory files with any lasting decisions.

---

## Order and gates

- **Phases run in order.**
- **Task 1.7 is a hard gate:** the user reviews the skeleton results before Phase 2.
- **Live API runs** (1.6, 10.2) and installing `runsc` need the user's approval each time.
- **Inside a phase:** tasks are sequential, except 3.2, 3.3 and 3.4, which may run in parallel after 3.1. Phases 7
  and 8 are independent of each other.
