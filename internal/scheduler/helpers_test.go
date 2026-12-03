package scheduler

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/monitor"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// The production types the scheduler is wired with.
var (
	_ monitor.Queue = (*Scheduler)(nil)
	_ Service       = (*monitor.Service)(nil)
	_ Browser       = (*browser.Browser)(nil)
	_ Store         = (*db.Queries)(nil)
	_ Clock         = SystemClock{}
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// later is a next check time that no test reaches.
var later = t0.Add(365 * 24 * time.Hour)

const waitLimit = 5 * time.Second

type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	every time.Duration
	// ticks is every ticker's channel. A test sends on it to make Run's loop tick.
	ticks chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = t
}

func (c *fakeClock) NewTicker(d time.Duration) (<-chan time.Time, func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.every = d
	return c.ticks, func() {}
}

type call struct {
	kind      string
	monitorID int64
	job       monitor.ExplorationJob
	// at is the clock's time when the job started.
	at time.Time
}

// fakeService records the jobs it runs. While it is blocked, each job it starts waits until it is unblocked or its ctx
// is done.
type fakeService struct {
	t     *testing.T
	q     *db.Queries
	clock *fakeClock

	mu      sync.Mutex
	release chan struct{}
	calls   []call
	events  []string
	// running maps each running job's monitor to the job's kind.
	running    map[int64]string
	peak       map[string]int
	overlaps   map[[2]int64]bool
	staleRuns  int
	recoverErr error
	lastCtxErr error
}

func newFakeService(t *testing.T, q *db.Queries, clock *fakeClock) *fakeService {
	t.Helper()
	return &fakeService{
		t: t, q: q, clock: clock,
		running: map[int64]string{}, peak: map[string]int{}, overlaps: map[[2]int64]bool{},
	}
}

func (f *fakeService) RunRoutineCheck(ctx context.Context, monitorID int64) error {
	f.job(ctx, kindRoutine, monitorID, monitor.ExplorationJob{})
	// Like the real check, schedule the next one, so that the monitor is no longer due.
	if err := f.q.ScheduleAfterRoutineCheck(context.Background(), db.ScheduleAfterRoutineCheckParams{
		NextCheckAt: nullTime(f.clock.Now().Add(time.Hour)), ID: monitorID,
	}); err != nil {
		f.t.Errorf("ScheduleAfterRoutineCheck: %v", err)
	}
	return nil
}

func (f *fakeService) RunCrossCheck(ctx context.Context, monitorID int64) error {
	f.job(ctx, kindCrossCheck, monitorID, monitor.ExplorationJob{})
	if err := f.q.SetLastCrosscheckAt(context.Background(), db.SetLastCrosscheckAtParams{
		LastCrosscheckAt: nullTime(f.clock.Now()), ID: monitorID,
	}); err != nil {
		f.t.Errorf("SetLastCrosscheckAt: %v", err)
	}
	return nil
}

func (f *fakeService) RunExploration(ctx context.Context, job monitor.ExplorationJob) error {
	f.job(ctx, kindExploration, job.MonitorID, job)
	return nil
}

func (f *fakeService) CheckStale(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.staleRuns++
	return nil
}

func (f *fakeService) RecoverAfterRestart(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, "recover")
	return f.recoverErr
}

func (f *fakeService) job(ctx context.Context, kind string, monitorID int64, job monitor.ExplorationJob) {
	f.mu.Lock()
	f.calls = append(f.calls, call{kind: kind, monitorID: monitorID, job: job, at: f.clock.Now()})
	f.events = append(f.events, fmt.Sprintf("start %s %d", kind, monitorID))
	for other := range f.running {
		f.overlaps[pair(monitorID, other)] = true
	}
	f.running[monitorID] = kind
	n := 0
	for _, k := range f.running {
		if k == kind {
			n++
		}
	}
	f.peak[kind] = max(f.peak[kind], n)
	release := f.release
	f.mu.Unlock()

	if release != nil {
		select {
		case <-release:
		case <-ctx.Done():
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.running, monitorID)
	f.events = append(f.events, fmt.Sprintf("return %s %d", kind, monitorID))
	f.lastCtxErr = ctx.Err()
}

func pair(a, b int64) [2]int64 {
	if a > b {
		a, b = b, a
	}
	return [2]int64{a, b}
}

func (f *fakeService) block() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.release = make(chan struct{})
}

func (f *fakeService) unblock() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.release != nil {
		close(f.release)
		f.release = nil
	}
}

// waitRunning waits until n jobs are running.
func (f *fakeService) waitRunning(n int) {
	f.t.Helper()
	deadline := time.Now().Add(waitLimit)
	for {
		f.mu.Lock()
		got := len(f.running)
		f.mu.Unlock()
		if got == n {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%d jobs running, want %d", got, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// started returns the monitors and start times of the jobs of kind, in the order they started.
func (f *fakeService) started(kind string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var calls []call
	for _, c := range f.calls {
		if c.kind == kind {
			calls = append(calls, c)
		}
	}
	return calls
}

func (f *fakeService) overlapped(a, b int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.overlaps[pair(a, b)]
}

func (f *fakeService) peakOf(kind string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.peak[kind]
}

func (f *fakeService) eventLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

type fakeBrowser struct {
	mu       sync.Mutex
	waitErr  error
	waits    []time.Duration
	recycles int
}

func (b *fakeBrowser) WaitHealthy(_ context.Context, maxWait time.Duration) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.waits = append(b.waits, maxWait)
	return b.waitErr
}

func (b *fakeBrowser) Recycle(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.recycles++
	return nil
}

func (b *fakeBrowser) recycled() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.recycles
}

type fakeAlerts struct {
	mu     sync.Mutex
	checks int
}

func (a *fakeAlerts) CheckBudget(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.checks++
	return nil
}

type harness struct {
	t      *testing.T
	ctx    context.Context
	q      *db.Queries
	clock  *fakeClock
	svc    *fakeService
	br     *fakeBrowser
	alerts *fakeAlerts
	s      *Scheduler
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "scheduler.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	clock := &fakeClock{now: t0, ticks: make(chan time.Time)}
	h := &harness{
		t: t, ctx: t.Context(), q: st.Q(), clock: clock, svc: newFakeService(t, st.Q(), clock),
		br: &fakeBrowser{}, alerts: &fakeAlerts{},
	}
	h.s = New(h.br, st.Q(), h.alerts, clock, slog.New(slog.NewTextHandler(t.Output(), nil)))
	// Runs before the store closes: no job may outlive the test.
	t.Cleanup(func() {
		h.svc.unblock()
		h.s.jobs.Wait()
	})
	return h
}

// tick makes one scheduler tick at the given time.
func (h *harness) tick(at time.Time) {
	h.clock.set(at)
	h.s.tick(h.ctx, h.svc)
}

// waitJobs waits until every job the scheduler started has returned.
func (h *harness) waitJobs() {
	h.t.Helper()
	done := make(chan struct{})
	go func() {
		h.s.jobs.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(waitLimit):
		h.t.Fatal("the scheduler's jobs didn't return")
	}
}

// addMonitor adds an active monitor on site, active since t0.
func (h *harness) addMonitor(site string, nextCheck time.Time) int64 {
	h.t.Helper()
	m, err := h.q.CreateMonitor(h.ctx, db.CreateMonitorParams{
		OwnerID:  store.LocalUserID,
		Question: "Is it in stock?", StartUrl: "https://" + site + "/", Site: site, CreatedAt: ts(t0),
	})
	if err != nil {
		h.t.Fatalf("CreateMonitor: %v", err)
	}
	if err := h.q.StartMonitoring(h.ctx, db.StartMonitoringParams{
		Condition:       sql.NullString{String: "it is in stock", Valid: true},
		IntervalMinutes: sql.NullInt64{Int64: 60, Valid: true},
		ActiveSince:     nullTime(t0),
		NextCheckAt:     nullTime(nextCheck),
		ID:              m.ID,
	}); err != nil {
		h.t.Fatalf("StartMonitoring: %v", err)
	}
	return m.ID
}

func (h *harness) pause(id int64) {
	h.t.Helper()
	if err := h.q.PauseMonitor(h.ctx, id); err != nil {
		h.t.Fatalf("PauseMonitor: %v", err)
	}
}

func (h *harness) requestCheck(id int64) {
	h.t.Helper()
	if err := h.q.RequestCheck(h.ctx, id); err != nil {
		h.t.Fatalf("RequestCheck: %v", err)
	}
}

func (h *harness) setActiveSince(id int64, at time.Time) {
	h.t.Helper()
	if err := h.q.SetActiveSince(h.ctx, db.SetActiveSinceParams{ActiveSince: nullTime(at), ID: id}); err != nil {
		h.t.Fatalf("SetActiveSince: %v", err)
	}
}

func (h *harness) setLastCrosscheck(id int64, at time.Time) {
	h.t.Helper()
	if err := h.q.SetLastCrosscheckAt(
		h.ctx,
		db.SetLastCrosscheckAtParams{LastCrosscheckAt: nullTime(at), ID: id},
	); err != nil {
		h.t.Fatalf("SetLastCrosscheckAt: %v", err)
	}
}

// addCheck adds a finished check.
func (h *harness) addCheck(monitorID int64, kind, outcome string, startedAt time.Time) int64 {
	h.t.Helper()
	c, err := h.q.InsertCheck(h.ctx, db.InsertCheckParams{MonitorID: monitorID, Kind: kind, StartedAt: ts(startedAt)})
	if err != nil {
		h.t.Fatalf("InsertCheck: %v", err)
	}
	if err := h.q.FinishCheckOutcome(h.ctx, db.FinishCheckOutcomeParams{
		FinishedAt: nullTime(startedAt.Add(time.Second)),
		Outcome:    sql.NullString{String: outcome, Valid: true},
		ID:         c.ID,
	}); err != nil {
		h.t.Fatalf("FinishCheckOutcome: %v", err)
	}
	return c.ID
}

// checkIDs returns the IDs of the monitor's checks, in ascending order.
func (h *harness) checkIDs(monitorID int64) []int64 {
	h.t.Helper()
	checks, err := h.q.ListRecentChecks(h.ctx, db.ListRecentChecksParams{MonitorID: monitorID, Limit: 100})
	if err != nil {
		h.t.Fatalf("ListRecentChecks: %v", err)
	}
	var ids []int64
	for _, c := range checks {
		ids = append(ids, c.ID)
	}
	slices.Sort(ids)
	return ids
}

func nullTime(t time.Time) sql.NullString { return sql.NullString{String: ts(t), Valid: true} }

func explorationJob(monitorID int64, kind monitor.JobKind, priority int, reason string) monitor.ExplorationJob {
	return monitor.ExplorationJob{MonitorID: monitorID, Kind: kind, Priority: priority, Reason: reason}
}

// startedAt describes calls as "monitor@offset from t0", so that a failure shows what ran when. Jobs that start
// together race to call the fake, so calls are sorted by start time, then monitor.
func startedAt(calls []call) []string {
	calls = slices.Clone(calls)
	slices.SortStableFunc(calls, func(a, b call) int {
		return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.monitorID, b.monitorID))
	})
	var out []string
	for _, c := range calls {
		out = append(out, fmt.Sprintf("%d@%s", c.monitorID, c.at.Sub(t0)))
	}
	return out
}

func want(entries ...string) []string { return entries }

func entry(monitorID int64, offset time.Duration) string {
	return fmt.Sprintf("%d@%s", monitorID, offset)
}
