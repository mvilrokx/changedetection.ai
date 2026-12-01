package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const (
	question = "Is the Firewalla Gold Pro in stock?"
	startURL = "https://firewalla.com/products/gold-pro"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

// fakeRunner returns its outcomes in order, one per run.
type fakeRunner struct {
	t        *testing.T
	outcomes []browser.RecipeOutcome
	sites    []policy.Site
	recipes  []browser.Recipe

	pageText      string
	pageTextErr   error
	pageTextCalls []pageTextCall
}

func (r *fakeRunner) RunRecipe(_ context.Context, site policy.Site, rec browser.Recipe) browser.RecipeOutcome {
	r.sites = append(r.sites, site)
	r.recipes = append(r.recipes, rec)
	if len(r.outcomes) == 0 {
		r.t.Fatalf("RunRecipe call %d, but the test gave no more outcomes", len(r.recipes))
	}
	o := r.outcomes[0]
	r.outcomes = r.outcomes[1:]
	return o
}

type pageTextCall struct {
	site policy.Site
	url  string
}

func (r *fakeRunner) PageText(_ context.Context, site policy.Site, url string) (string, error) {
	r.pageTextCalls = append(r.pageTextCalls, pageTextCall{site, url})
	return r.pageText, r.pageTextErr
}

type differCall struct {
	oldAnswer, newAnswer, question string
	monitorID, checkID             int64
}

type fakeJudge struct {
	verdict     judge.ChangeVerdict
	changeErr   error
	changeCalls []judge.ChangeInput

	differ      bool
	differErr   error
	differCalls []differCall

	met            bool
	metAnswer      string
	metErr         error
	conditionCalls []judge.ConditionInput
}

func (j *fakeJudge) ConditionMet(_ context.Context, in judge.ConditionInput) (bool, string, error) {
	j.conditionCalls = append(j.conditionCalls, in)
	return j.met, j.metAnswer, j.metErr
}

func (j *fakeJudge) JudgeChange(_ context.Context, in judge.ChangeInput) (judge.ChangeVerdict, error) {
	j.changeCalls = append(j.changeCalls, in)
	return j.verdict, j.changeErr
}

func (j *fakeJudge) AnswersDiffer(
	_ context.Context,
	oldAnswer, newAnswer, question string,
	monitorID, checkID int64,
) (bool, error) {
	j.differCalls = append(j.differCalls, differCall{oldAnswer, newAnswer, question, monitorID, checkID})
	return j.differ, j.differErr
}

// fakeQueue records the jobs queued and the explorations cancelled. CancelExploration reports queued.
type fakeQueue struct {
	jobs      []ExplorationJob
	queued    bool
	cancelled []int64
}

func (q *fakeQueue) Enqueue(job ExplorationJob) { q.jobs = append(q.jobs, job) }

func (q *fakeQueue) CancelExploration(monitorID int64) bool {
	q.cancelled = append(q.cancelled, monitorID)
	return q.queued
}

// fakeResolver resolves the hosts in addrs, and no others.
type fakeResolver struct {
	addrs map[string][]netip.Addr
	hosts []string
}

func (r *fakeResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	r.hosts = append(r.hosts, host)
	if network != "ip" {
		return nil, fmt.Errorf("network %q, want ip", network)
	}
	addrs, ok := r.addrs[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return addrs, nil
}

type exploration struct {
	res agent.ExploreResult
	err error
}

// fakeExplorer returns its explorations in order, one per call. during, if set, runs inside each call, so a test can
// look at the store while the exploration is running.
type fakeExplorer struct {
	t      *testing.T
	runs   []exploration
	reqs   []agent.ExploreRequest
	during func()
}

func (e *fakeExplorer) Explore(_ context.Context, req agent.ExploreRequest) (agent.ExploreResult, error) {
	e.reqs = append(e.reqs, req)
	if len(e.runs) == 0 {
		e.t.Fatalf("Explore call %d, but the test gave no more explorations", len(e.reqs))
	}
	if e.during != nil {
		e.during()
	}
	r := e.runs[0]
	e.runs = e.runs[1:]
	return r.res, r.err
}

type harness struct {
	t        *testing.T
	store    *store.Store
	events   <-chan events.Event
	runner   *fakeRunner
	judge    *fakeJudge
	explorer *fakeExplorer
	queue    *fakeQueue
	resolver *fakeResolver
	clock    *fakeClock
	// jittered records the intervals the service asked to jitter.
	jittered []time.Duration
	svc      *Service
}

// testJitter is a fixed +5%, so tests can tell that next_check_at includes it.
func testJitter(interval time.Duration) time.Duration { return interval / 20 }

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	bus := events.New()
	ch, unsubscribe := bus.Subscribe()
	t.Cleanup(unsubscribe)

	h := &harness{
		t:        t,
		store:    st,
		events:   ch,
		runner:   &fakeRunner{t: t},
		judge:    &fakeJudge{},
		explorer: &fakeExplorer{t: t},
		queue:    &fakeQueue{},
		resolver: &fakeResolver{addrs: map[string][]netip.Addr{
			"firewalla.com": {netip.MustParseAddr("104.18.10.30"), netip.MustParseAddr("2606:4700::6812:a1e")},
		}},
		clock: &fakeClock{t: t0},
	}
	jitter := func(interval time.Duration) time.Duration {
		h.jittered = append(h.jittered, interval)
		return testJitter(interval)
	}
	h.svc = New(st, bus, h.runner, h.judge, h.explorer, h.queue, h.resolver, h.clock, jitter)
	return h
}

// monitorSetup is a monitor's state before the code under test runs. The zero value is an active becomes_true
// monitor with a 10-minute interval, whose condition was false at the baseline and which became active, and was
// created, 24 hours before t0.
type monitorSetup struct {
	status          string
	rule            string
	muted           bool
	intervalMinutes int64
	lastExtract     string
	lastAnswer      string
	lastMet         bool
	failures        int64
	repairFailures  int
	unjudgedHash    string
	stale           bool
	lastSuccessAt   time.Time
	activeSince     time.Time
}

const (
	recipeURL = "https://firewalla.com/products/gold-pro?variant=1"
	recipeJS  = "document.querySelector('.stock').innerText"
)

// createMonitor stores a monitor with a current recipe.
func (h *harness) createMonitor(s monitorSetup) db.Monitor {
	h.t.Helper()
	ctx := context.Background()
	q := h.store.Q()
	m, err := q.CreateMonitor(ctx, db.CreateMonitorParams{
		Question: question, StartUrl: startURL, Site: "firewalla.com", CreatedAt: ts(t0.Add(-24 * time.Hour)),
	})
	if err != nil {
		h.t.Fatalf("CreateMonitor: %v", err)
	}
	if s.status == "" {
		s.status = "active"
	}
	if s.rule == "" {
		s.rule = "becomes_true"
	}
	if s.intervalMinutes == 0 {
		s.intervalMinutes = 10
	}
	if s.activeSince.IsZero() {
		s.activeSince = t0.Add(-24 * time.Hour)
	}
	if err := q.UpdateMonitorSettings(ctx, db.UpdateMonitorSettingsParams{
		Condition:       sql.NullString{String: "it is in stock", Valid: true},
		IntervalMinutes: sql.NullInt64{Int64: s.intervalMinutes, Valid: true},
		NotifyRule:      s.rule,
		Muted:           s.muted,
		ID:              m.ID,
	}); err != nil {
		h.t.Fatalf("UpdateMonitorSettings: %v", err)
	}
	// A paused monitor was paused while active, so Resume makes it active.
	status := s.status
	if status == "paused" {
		status = "active"
	}
	if err := q.UpdateMonitorStatus(ctx, db.UpdateMonitorStatusParams{Status: status, ID: m.ID}); err != nil {
		h.t.Fatalf("UpdateMonitorStatus: %v", err)
	}
	if s.status == "paused" {
		if err := q.PauseMonitor(ctx, m.ID); err != nil {
			h.t.Fatalf("PauseMonitor: %v", err)
		}
	}
	if err := q.SetActiveSince(
		ctx,
		db.SetActiveSinceParams{ActiveSince: nullString(ts(s.activeSince)), ID: m.ID},
	); err != nil {
		h.t.Fatalf("SetActiveSince: %v", err)
	}
	r, err := q.CreateRecipe(ctx, db.CreateRecipeParams{
		MonitorID: m.ID, Url: recipeURL, ExtractJs: recipeJS, CreatedAt: ts(t0.Add(-24 * time.Hour)),
	})
	if err != nil {
		h.t.Fatalf("CreateRecipe: %v", err)
	}
	if err := q.SetMonitorRecipe(ctx, db.SetMonitorRecipeParams{
		CurrentRecipeID: sql.NullInt64{Int64: r.ID, Valid: true}, ID: m.ID,
	}); err != nil {
		h.t.Fatalf("SetMonitorRecipe: %v", err)
	}
	if err := q.UpdateMonitorAfterCheck(ctx, db.UpdateMonitorAfterCheckParams{
		LastExtract:             sql.NullString{String: s.lastExtract, Valid: true},
		LastAnswer:              sql.NullString{String: s.lastAnswer, Valid: true},
		LastConditionMet:        sql.NullBool{Bool: s.lastMet, Valid: true},
		ConsecutiveFailures:     s.failures,
		Stale:                   s.stale,
		LastSuccessAt:           sql.NullString{String: ts(s.lastSuccessAt), Valid: !s.lastSuccessAt.IsZero()},
		LastUnjudgedExtractHash: sql.NullString{String: s.unjudgedHash, Valid: s.unjudgedHash != ""},
		ID:                      m.ID,
	}); err != nil {
		h.t.Fatalf("UpdateMonitorAfterCheck: %v", err)
	}
	for range s.repairFailures {
		if _, err := q.CountRepairFailure(ctx, m.ID); err != nil {
			h.t.Fatalf("CountRepairFailure: %v", err)
		}
	}
	return h.monitor(m.ID)
}

func (h *harness) monitor(id int64) db.Monitor {
	h.t.Helper()
	m, err := h.store.Q().GetMonitor(context.Background(), id)
	if err != nil {
		h.t.Fatalf("GetMonitor: %v", err)
	}
	return m
}

// insertCheck starts a check row of kind, as the flows that call ApplyObservation do.
func (h *harness) insertCheck(monitorID int64, kind string) db.Check {
	h.t.Helper()
	return h.insertCheckAt(monitorID, kind, t0)
}

func (h *harness) insertCheckAt(monitorID int64, kind string, at time.Time) db.Check {
	h.t.Helper()
	c, err := h.store.Q().InsertCheck(context.Background(), db.InsertCheckParams{
		MonitorID: monitorID, Kind: kind, StartedAt: ts(at),
	})
	if err != nil {
		h.t.Fatalf("InsertCheck: %v", err)
	}
	return c
}

func (h *harness) checks(monitorID int64) []db.Check {
	h.t.Helper()
	cs, err := h.store.Q().
		ListRecentChecks(context.Background(), db.ListRecentChecksParams{MonitorID: monitorID, Limit: 100})
	if err != nil {
		h.t.Fatalf("ListRecentChecks: %v", err)
	}
	return cs
}

func (h *harness) recipes(monitorID int64) []db.Recipe {
	h.t.Helper()
	rs, err := h.store.Q().ListMonitorRecipes(context.Background(), monitorID)
	if err != nil {
		h.t.Fatalf("ListMonitorRecipes: %v", err)
	}
	return rs
}

func (h *harness) notifications(monitorID int64) []db.Notification {
	h.t.Helper()
	ns, err := h.store.Q().ListMonitorNotifications(context.Background(), sql.NullInt64{Int64: monitorID, Valid: true})
	if err != nil {
		h.t.Fatalf("ListMonitorNotifications: %v", err)
	}
	return ns
}

// eventKinds drains the events published so far.
func (h *harness) eventKinds() []events.Kind {
	var kinds []events.Kind
	for {
		select {
		case e := <-h.events:
			kinds = append(kinds, e.Kind)
		default:
			return kinds
		}
	}
}

func boolPtr(b bool) *bool { return &b }
