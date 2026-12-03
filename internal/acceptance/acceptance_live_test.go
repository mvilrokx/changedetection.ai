//go:build live

// Package acceptance holds the live acceptance test: real explorations with Claude against firewalla.com, through the
// production browser and proxy. Each run costs about $0.30, so it runs only with the live tag, through make acceptance.
package acceptance

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/monitor"
	"changedetection/internal/policy"
	"changedetection/internal/scheduler"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// The production stack's browser, as seen from a container on the sandbox network.
const cdpAddr = "browser:9223"

// perMonitorTimeout bounds one monitor's exploration, ground truth and routine check.
const perMonitorTimeout = 10 * time.Minute

func TestLiveAcceptance(t *testing.T) {
	apiKey := os.Getenv("ANTHROPIC_API_KEY")
	if apiKey == "" {
		t.Skip(
			"ANTHROPIC_API_KEY is empty. This test calls the real Claude API (about $0.30 a run); run it with make acceptance.",
		)
	}
	h := newHarness(t, apiKey)

	for _, tc := range []struct {
		name, url, handle, question string
	}{
		{
			name:     "SwitchSE",
			url:      "https://firewalla.com/products/firewalla-switch-se",
			handle:   "firewalla-switch-se",
			question: "Can the Firewalla Switch SE be bought right now?",
		},
		{
			name:     "SwitchX",
			url:      "https://firewalla.com/products/firewalla-switch-x",
			handle:   "firewalla-switch-x",
			question: "Can the Firewalla Switch X be bought right now?",
		},
	} {
		t.Run(tc.name, func(t *testing.T) { acceptMonitor(t, h, tc.url, tc.handle, tc.question) })
	}
}

// acceptMonitor takes one monitor of the product at url through its life: the exploration, the person's confirmation
// and a routine check. It compares the exploration's condition_met with the store's own product data for handle.
func acceptMonitor(t *testing.T, h *harness, url, handle, question string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), perMonitorTimeout)
	defer cancel()
	q := h.store.Q()

	// 1. Create and explore. The capturing queue holds the job the scheduler would have run.
	id, m, recipe := explore(ctx, t, h, url, question)

	// 2. Start monitoring with the proposal as it is, as the person would.
	if err := h.svc.Confirm(ctx, id, m.Condition.String, int(m.IntervalMinutes.Int64)); err != nil {
		t.Fatalf("Confirm: %v", err)
	}
	m = getMonitor(t, q, id)
	if m.Status != "active" {
		t.Fatalf("after Confirm the monitor is %s, want active", m.Status)
	}

	// 3. The ground truth: the store's own product data, fetched now through the proxied browser.
	truth := fetchProduct(ctx, t, h.browser, handle)
	available := truth.available()

	// 4. Both the question and the condition are "can be bought", so condition_met is the store's availability.
	checkConditionMet(t, m, truth)

	// 5. One routine check: the recipe's extract must match the exploration's.
	if err := h.svc.RunRoutineCheck(ctx, id); err != nil {
		t.Fatalf("RunRoutineCheck: %v", err)
	}
	routine := latestCheck(t, q, id)
	if routine.Kind != "routine" || routine.Outcome.String != "unchanged" {
		t.Errorf("the latest check is a %s check that ended %s (%s), want a routine check that ended unchanged",
			routine.Kind, routine.Outcome.String, routine.Error.String)
	}

	// 6. What happened, for the record.
	res := h.explorer.results[id]
	monitorSpend, err := h.ledger.MonitorMonthSpend(ctx, id, time.Now())
	if err != nil {
		t.Fatalf("MonitorMonthSpend: %v", err)
	}
	total, err := h.ledger.MonthSpend(ctx, time.Now())
	if err != nil {
		t.Fatalf("MonthSpend: %v", err)
	}
	t.Logf("answer: %s", m.LastAnswer.String)
	t.Logf("condition: %s (condition_met %v)", m.Condition.String, m.LastConditionMet.Bool)
	t.Logf("ground truth: available %v (%s)", available, truth.summary())
	t.Logf("recipe URL: %s", recipe.Url)
	t.Logf("recipe extract_js: %s", recipe.ExtractJs)
	t.Logf("extract: %s", m.LastExtract.String)
	t.Logf("interval: %d minutes", m.IntervalMinutes.Int64)
	t.Logf("turns: %d", res.Turns)
	t.Logf("routine check: %s %s", routine.Outcome.String, routine.Error.String)
	t.Logf("spend: $%.4f for this monitor, $%.4f in total", monitorSpend, total)
}

// explore creates a monitor for question about the page at url and runs its exploration, which must leave it awaiting
// confirmation with a recipe. It returns the monitor's ID, the monitor and its recipe.
func explore(ctx context.Context, t *testing.T, h *harness, url, question string) (int64, db.Monitor, db.Recipe) {
	t.Helper()
	q := h.store.Q()
	id, err := h.svc.Create(ctx, store.LocalUserID, question, url)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	job := h.queue.take(t, id)
	if err = h.svc.RunExploration(ctx, job); err != nil {
		t.Fatalf("RunExploration: %v", err)
	}
	m := getMonitor(t, q, id)
	if m.Status != "awaiting_confirmation" || !m.CurrentRecipeID.Valid {
		c := latestCheck(t, q, id)
		t.Fatalf(
			"after the exploration the monitor is %s (current recipe set: %v), want awaiting_confirmation "+
				"with a recipe. The %s check ended %s: %s",
			m.Status,
			m.CurrentRecipeID.Valid,
			c.Kind,
			c.Outcome.String,
			c.Error.String,
		)
	}
	recipe, err := q.GetCurrentRecipe(ctx, id)
	if err != nil {
		t.Fatalf("GetCurrentRecipe: %v", err)
	}
	return id, m, recipe
}

// checkConditionMet checks the monitor's condition_met against the store's availability, when its condition says
// plainly that the product can be bought.
func checkConditionMet(t *testing.T, m db.Monitor, truth product) {
	t.Helper()
	available := truth.available()
	if !m.LastConditionMet.Valid {
		t.Errorf("last_condition_met is null after Confirm")
	} else if err := checkConditionWording(m.Condition.String); err != nil {
		t.Errorf("can't compare condition_met with the store's availability: %v", err)
	} else if m.LastConditionMet.Bool != available {
		t.Errorf("last_condition_met = %v, but the store's product JSON says available = %v (%s)",
			m.LastConditionMet.Bool, available, truth.summary())
	}
}

// harness is the app's real services, wired as internal/app wires them, except for the exploration queue. That queue
// only captures jobs, so the test runs them itself.
type harness struct {
	store    *store.Store
	ledger   *spend.Ledger
	browser  *browser.Browser
	queue    *capturingQueue
	explorer *recordingExplorer
	svc      *monitor.Service
}

func newHarness(t *testing.T, apiKey string) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := st.Close(); closeErr != nil {
			t.Errorf("close the store: %v", closeErr)
		}
	})
	// Not t.Context(): it ends before cleanups run, and sessions must be closed while the connection is still up.
	connCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	br, err := browser.Connect(connCtx, cdpAddr)
	if err != nil {
		t.Fatalf("Connect(%q): %v. make acceptance needs the production stack up (make up).", cdpAddr, err)
	}

	bus := events.New()
	logger := slog.New(slog.NewTextHandler(t.Output(), nil))
	ledger := spend.NewLedger(st, time.Now, bus, logger)
	gate := spend.NewGate(ledger, time.Now)
	client := anthropic.NewClient(option.WithAPIKey(apiKey))
	explorer := &recordingExplorer{
		explorer: agent.NewExplorer(agent.Config{
			Client:        client,
			Browser:       br,
			Gate:          gate,
			Ledger:        ledger,
			Steps:         agent.NewStepLog(st, time.Now),
			Events:        bus,
			ScreenshotDir: dir,
			Out:           testWriter{t},
			Now:           time.Now,
		}),
		results: map[int64]agent.ExploreResult{},
	}
	queue := &capturingQueue{}
	runner := monitor.BrowserRunner{Browser: br, Logger: logger}
	svc := monitor.New(st, bus, runner, judge.New(client, gate, ledger), explorer, queue,
		net.DefaultResolver, scheduler.SystemClock{}, monitor.RandomJitter)
	return &harness{store: st, ledger: ledger, browser: br, queue: queue, explorer: explorer, svc: svc}
}

// capturingQueue records the jobs the service queues, for the test to run.
type capturingQueue struct {
	jobs []monitor.ExplorationJob
}

func (q *capturingQueue) Enqueue(job monitor.ExplorationJob) { q.jobs = append(q.jobs, job) }

func (q *capturingQueue) CancelExploration(int64) bool { return false }

// take removes and returns the explore job queued for monitorID.
func (q *capturingQueue) take(t *testing.T, monitorID int64) monitor.ExplorationJob {
	t.Helper()
	for i, job := range q.jobs {
		if job.MonitorID == monitorID && job.Kind == monitor.JobExplore {
			q.jobs = append(q.jobs[:i], q.jobs[i+1:]...)
			return job
		}
	}
	t.Fatalf("no explore job queued for monitor %d; queued: %+v", monitorID, q.jobs)
	return monitor.ExplorationJob{}
}

// recordingExplorer is the real explorer, keeping each monitor's last result so the test can log its turns.
type recordingExplorer struct {
	explorer *agent.Explorer
	results  map[int64]agent.ExploreResult
}

func (e *recordingExplorer) Explore(ctx context.Context, req agent.ExploreRequest) (agent.ExploreResult, error) {
	res, err := e.explorer.Explore(ctx, req)
	e.results[req.MonitorID] = res
	return res, err
}

// testWriter logs each line the explorer prints about its turns and tool calls.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(p), "\n"), "\n") {
		w.t.Log("agent: " + line)
	}
	return len(p), nil
}

// product is the part of a Shopify store's /products/<handle>.js that says whether it can be bought.
type product struct {
	Variants []struct {
		Title     string `json:"title"`
		Available bool   `json:"available"`
		Price     int    `json:"price"`
	} `json:"variants"`
}

func (p product) available() bool {
	for _, v := range p.Variants {
		if v.Available {
			return true
		}
	}
	return false
}

func (p product) summary() string {
	parts := make([]string, len(p.Variants))
	for i, v := range p.Variants {
		parts[i] = fmt.Sprintf("%q available=%v $%.2f", v.Title, v.Available, float64(v.Price)/100)
	}
	return strings.Join(parts, "; ")
}

// fetchProduct loads the store's product data for handle in a fresh session, through the proxy as every check does.
func fetchProduct(ctx context.Context, t *testing.T, b *browser.Browser, handle string) product {
	t.Helper()
	url := "https://firewalla.com/products/" + handle + ".js"
	site, err := policy.SiteOf(url)
	if err != nil {
		t.Fatalf("SiteOf(%q): %v", url, err)
	}
	sess, err := b.NewSession(ctx, site)
	if err != nil {
		t.Fatalf("open a browser session for the ground truth: %v", err)
	}
	defer func() {
		if closeErr := sess.Close(); closeErr != nil {
			t.Errorf("close the ground truth's browser session: %v", closeErr)
		}
	}()
	if err = sess.GoTo(ctx, url); err != nil {
		t.Fatalf("load the ground truth: %v", err)
	}
	if err = sess.CheckSite(ctx); err != nil {
		t.Fatalf("load the ground truth: %v", err)
	}
	// Chromium shows a script or JSON response as text in a <pre>.
	v, err := sess.Eval(ctx, `(document.querySelector("pre") || document.body).textContent`)
	if err != nil {
		t.Fatalf("read the ground truth: %v", err)
	}
	text, _ := v.(string)
	var p product
	dec := json.NewDecoder(strings.NewReader(text))
	if err := dec.Decode(&p); err != nil {
		t.Fatalf("parse %s as product JSON: %v; it starts %q", url, err, truncate(text, 300))
	}
	if len(p.Variants) == 0 {
		t.Fatalf("%s has no variants; it starts %q", url, truncate(text, 300))
	}
	return p
}

// checkConditionWording returns an error unless condition plainly says the product can be bought, the way the
// question asks. A negated or sold-out wording could mean the opposite, so its condition_met can't be compared with
// the store's availability without guessing.
func checkConditionWording(condition string) error {
	c := strings.ToLower(condition)
	for _, neg := range []string{"not ", "n't", "cannot", "sold out", "out of stock", "unavailable", "no longer"} {
		if strings.Contains(c, neg) {
			return fmt.Errorf(
				"the condition %q contains %q, so it may mean the product can't be bought",
				condition,
				neg,
			)
		}
	}
	for _, pos := range []string{"bought", "buy", "purchas", "available", "in stock", "order"} {
		if strings.Contains(c, pos) {
			return nil
		}
	}
	return fmt.Errorf("the condition %q doesn't say the product can be bought", condition)
}

func getMonitor(t *testing.T, q *db.Queries, id int64) db.Monitor {
	t.Helper()
	m, err := q.GetMonitor(context.Background(), id)
	if err != nil {
		t.Fatalf("GetMonitor(%d): %v", id, err)
	}
	return m
}

func latestCheck(t *testing.T, q *db.Queries, monitorID int64) db.Check {
	t.Helper()
	checks, err := q.ListRecentChecks(context.Background(), db.ListRecentChecksParams{MonitorID: monitorID, Limit: 1})
	if err != nil {
		t.Fatalf("ListRecentChecks(%d): %v", monitorID, err)
	}
	if len(checks) == 0 {
		t.Fatalf("monitor %d has no checks", monitorID)
	}
	return checks[0]
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
