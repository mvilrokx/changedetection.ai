package monitor

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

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
}

func (j *fakeJudge) JudgeChange(_ context.Context, in judge.ChangeInput) (judge.ChangeVerdict, error) {
	j.changeCalls = append(j.changeCalls, in)
	return j.verdict, j.changeErr
}

func (j *fakeJudge) AnswersDiffer(_ context.Context, oldAnswer, newAnswer, question string, monitorID, checkID int64) (bool, error) {
	j.differCalls = append(j.differCalls, differCall{oldAnswer, newAnswer, question, monitorID, checkID})
	return j.differ, j.differErr
}

type queuedRepair struct {
	monitorID int64
	reason    string
}

type fakeRepairs struct{ queued []queuedRepair }

func (r *fakeRepairs) QueueRepair(monitorID int64, reason string) {
	r.queued = append(r.queued, queuedRepair{monitorID, reason})
}

type harness struct {
	t       *testing.T
	store   *store.Store
	events  <-chan events.Event
	runner  *fakeRunner
	judge   *fakeJudge
	repairs *fakeRepairs
	clock   *fakeClock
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
		t:       t,
		store:   st,
		events:  ch,
		runner:  &fakeRunner{t: t},
		judge:   &fakeJudge{},
		repairs: &fakeRepairs{},
		clock:   &fakeClock{t: t0},
	}
	jitter := func(interval time.Duration) time.Duration {
		h.jittered = append(h.jittered, interval)
		return testJitter(interval)
	}
	h.svc = New(st, bus, h.runner, h.judge, h.repairs, h.clock, jitter)
	return h
}

// monitorSetup is an active monitor's state before the code under test runs. The zero value is a becomes_true
// monitor whose condition was false at the baseline.
type monitorSetup struct {
	rule         string
	muted        bool
	lastExtract  string
	lastAnswer   string
	lastMet      bool
	failures     int64
	unjudgedHash string
}

const (
	recipeURL = "https://firewalla.com/products/gold-pro?variant=1"
	recipeJS  = "document.querySelector('.stock').innerText"
)

// createMonitor stores an active monitor with a 10-minute interval and a current recipe.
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
	if s.rule == "" {
		s.rule = "becomes_true"
	}
	if err := q.UpdateMonitorSettings(ctx, db.UpdateMonitorSettingsParams{
		Condition:       sql.NullString{String: "it is in stock", Valid: true},
		IntervalMinutes: sql.NullInt64{Int64: 10, Valid: true},
		NotifyRule:      s.rule,
		Muted:           s.muted,
		ID:              m.ID,
	}); err != nil {
		h.t.Fatalf("UpdateMonitorSettings: %v", err)
	}
	if err := q.UpdateMonitorStatus(ctx, db.UpdateMonitorStatusParams{Status: "active", ID: m.ID}); err != nil {
		h.t.Fatalf("UpdateMonitorStatus: %v", err)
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
		LastUnjudgedExtractHash: sql.NullString{String: s.unjudgedHash, Valid: s.unjudgedHash != ""},
		ID:                      m.ID,
	}); err != nil {
		h.t.Fatalf("UpdateMonitorAfterCheck: %v", err)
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
	c, err := h.store.Q().InsertCheck(context.Background(), db.InsertCheckParams{
		MonitorID: monitorID, Kind: kind, StartedAt: ts(t0),
	})
	if err != nil {
		h.t.Fatalf("InsertCheck: %v", err)
	}
	return c
}

func (h *harness) checks(monitorID int64) []db.Check {
	h.t.Helper()
	cs, err := h.store.Q().ListRecentChecks(context.Background(), db.ListRecentChecksParams{MonitorID: monitorID, Limit: 100})
	if err != nil {
		h.t.Fatalf("ListRecentChecks: %v", err)
	}
	return cs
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
