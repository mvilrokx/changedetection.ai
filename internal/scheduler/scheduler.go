// Package scheduler runs the monitors' browser work and the app's periodic tasks. Due routine checks and weekly
// cross-checks share two workers, and queued explorations run one at a time, by priority. A site never has two jobs
// at once, and its jobs start at least 10 s apart. The periodic tasks are the stale flag, the budget alerts, the
// retention of old checks and the hourly browser recycle.
package scheduler

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"changedetection/internal/monitor"
	"changedetection/internal/store/db"
)

const (
	tickEvery      = 5 * time.Second
	routineWorkers = 2
	siteSpacing    = 10 * time.Second
	// browserWait gives Docker time to restart a browser that exited.
	browserWait = 60 * time.Second

	staleEvery      = 5 * time.Minute
	budgetEvery     = time.Minute
	retentionEvery  = 24 * time.Hour
	keepUnchanged   = 30 * 24 * time.Hour
	recycleEvery    = time.Hour
	crossCheckEvery = 7 * 24 * time.Hour
)

// Service is the part of *monitor.Service that the scheduler runs.
type Service interface {
	RunRoutineCheck(ctx context.Context, monitorID int64) error
	RunExploration(ctx context.Context, job monitor.ExplorationJob) error
	RunCrossCheck(ctx context.Context, monitorID int64) error
	CheckStale(ctx context.Context) error
	RecoverAfterRestart(ctx context.Context) error
}

// Browser is the part of *browser.Browser that the scheduler uses.
type Browser interface {
	WaitHealthy(ctx context.Context, maxWait time.Duration) error
	Recycle(ctx context.Context) error
}

// Store is the part of *db.Queries that the scheduler uses.
type Store interface {
	ListDueMonitors(ctx context.Context, now string) ([]db.Monitor, error)
	ListMonitorsByStatus(ctx context.Context, status string) ([]db.Monitor, error)
	GetMonitor(ctx context.Context, id int64) (db.Monitor, error)
	DeleteOldUnchangedChecks(ctx context.Context, before string) (int64, error)
}

// BudgetAlerts sends the person a notification when the month's spend crosses 80% and 100% of the budget.
type BudgetAlerts interface {
	CheckBudget(ctx context.Context) error
}

type Clock interface {
	Now() time.Time
	// NewTicker returns a channel that receives a tick every d, and a func that stops it.
	NewTicker(d time.Duration) (<-chan time.Time, func())
}

// SystemClock is the production Clock.
type SystemClock struct{}

func (SystemClock) Now() time.Time { return time.Now() }

func (SystemClock) NewTicker(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(d)
	return t.C, t.Stop
}

// The kinds of job.
const (
	kindRoutine     = "routine"
	kindCrossCheck  = "crosscheck"
	kindExploration = "exploration"
)

type job struct {
	kind      string
	monitorID int64
	site      string
	run       func(ctx context.Context) error
}

type queuedJob struct {
	job monitor.ExplorationJob
	// site is empty until a dispatch pass looks it up. Enqueue can't: a caller may be in the middle of using the
	// store's only connection.
	site string
}

type siteState struct {
	busy      bool
	lastStart time.Time
}

// Scheduler implements monitor.Queue.
type Scheduler struct {
	browser Browser
	store   Store
	alerts  BudgetAlerts
	clock   Clock
	log     *slog.Logger

	// mu guards the fields below. A dispatch pass holds it from reading the due monitors to starting their jobs.
	// Otherwise, a job that finished meanwhile could free its site for a monitor that the pass read as due, before the
	// job rescheduled it.
	mu    sync.Mutex
	queue []queuedJob
	// explorations holds the monitors with an exploration queued or running.
	explorations       map[int64]bool
	explorationRunning bool
	// runningMonitor and cancelRunning are the running exploration's monitor and the func that cancels it.
	runningMonitor int64
	cancelRunning  context.CancelCauseFunc
	routineRunning int
	sites          map[string]siteState

	// When each periodic task last ran. Only the loop uses them.
	lastStale, lastBudget, lastRetention, lastRecycle time.Time

	jobs sync.WaitGroup
}

// New returns a scheduler. Run takes the service, which needs the scheduler as its queue first. The stale and budget
// checks and the recycle first run one interval after New. That gives monitors that are overdue after downtime a
// check before they can be flagged stale. Retention runs on the first tick, so that an app restarted daily still
// runs it.
func New(br Browser, st Store, alerts BudgetAlerts, clock Clock, log *slog.Logger) *Scheduler {
	now := clock.Now()
	return &Scheduler{
		browser: br, store: st, alerts: alerts, clock: clock, log: log,
		explorations: map[int64]bool{},
		sites:        map[string]siteState{},
		lastStale:    now, lastBudget: now, lastRecycle: now,
	}
}

// Enqueue queues an exploration job. Jobs run by priority, and within a priority in the order they arrived. A job for
// a monitor that already has one queued or running is dropped.
func (s *Scheduler) Enqueue(job monitor.ExplorationJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.explorations[job.MonitorID] {
		s.log.Debug("scheduler: dropped an exploration job: the monitor already has one queued or running",
			"monitor", job.MonitorID, "kind", job.Kind, "reason", job.Reason)
		return
	}
	s.explorations[job.MonitorID] = true
	s.queue = append(s.queue, queuedJob{job: job})
	slices.SortStableFunc(s.queue, func(a, b queuedJob) int { return cmp.Compare(a.job.Priority, b.job.Priority) })
}

// errCancelled is the cause a cancelled exploration's context ends with.
var errCancelled = errors.New("scheduler: the exploration was cancelled")

// CancelExploration stops the monitor's exploration: a queued job is removed, and a running one has its context
// cancelled, so that it ends as cancelled. It reports whether it removed a queued job, which never started, so nothing
// records its end.
func (s *Scheduler) CancelExploration(monitorID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.queue, func(q queuedJob) bool { return q.job.MonitorID == monitorID }); i >= 0 {
		s.queue = slices.Delete(s.queue, i, i+1)
		delete(s.explorations, monitorID)
		return true
	}
	if s.explorationRunning && s.runningMonitor == monitorID {
		s.cancelRunning(errCancelled)
	}
	return false
}

// Run settles what the app's last run left unfinished, then ticks every 5 s until ctx is cancelled. It then waits for
// the running jobs, which see the cancellation, and returns nil.
func (s *Scheduler) Run(ctx context.Context, svc Service) error {
	if err := svc.RecoverAfterRestart(ctx); err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
	ticks, stop := s.clock.NewTicker(tickEvery)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			s.jobs.Wait()
			return nil
		case <-ticks:
			// select picks at random when both are ready.
			if ctx.Err() == nil {
				s.tick(ctx, svc)
			}
		}
	}
}

func (s *Scheduler) tick(ctx context.Context, svc Service) {
	now := s.clock.Now()
	s.runPeriodic(ctx, svc, now)
	if err := s.dispatch(ctx, svc, now); err != nil {
		s.log.ErrorContext(ctx, "scheduler: dispatch", "err", err)
	}
}

// runPeriodic runs each periodic task whose interval has passed. A task that fails is logged and tried again after
// its next interval.
func (s *Scheduler) runPeriodic(ctx context.Context, svc Service, now time.Time) {
	if now.Sub(s.lastStale) >= staleEvery {
		s.lastStale = now
		if err := svc.CheckStale(ctx); err != nil {
			s.log.ErrorContext(ctx, "scheduler: check for stale monitors", "err", err)
		}
	}
	if now.Sub(s.lastBudget) >= budgetEvery {
		s.lastBudget = now
		if err := s.alerts.CheckBudget(ctx); err != nil {
			s.log.ErrorContext(ctx, "scheduler: check the budget", "err", err)
		}
	}
	if now.Sub(s.lastRetention) >= retentionEvery {
		s.lastRetention = now
		n, err := s.store.DeleteOldUnchangedChecks(ctx, ts(now.Add(-keepUnchanged)))
		if err != nil {
			s.log.ErrorContext(ctx, "scheduler: delete old unchanged checks", "err", err)
		} else {
			s.log.InfoContext(ctx, "scheduler: deleted old unchanged checks", "count", n)
		}
	}
	// A recycle would break a running job's session. Only this loop starts jobs, so none starts while it recycles. A
	// busy browser is tried again on the next tick.
	if now.Sub(s.lastRecycle) >= recycleEvery && s.idle() {
		s.lastRecycle = now
		if err := s.browser.Recycle(ctx); err != nil {
			s.log.ErrorContext(ctx, "scheduler: recycle the browser; trying again in an hour", "err", err)
		}
	}
}

func (s *Scheduler) idle() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.routineRunning == 0 && !s.explorationRunning
}

// dispatch starts the jobs that have a free worker and a free site. The exploration goes first, so that routine checks
// on its site can't keep it waiting, then routine checks, then cross-checks.
func (s *Scheduler) dispatch(ctx context.Context, svc Service, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return errors.Join(
		s.dispatchExploration(ctx, svc, now),
		s.dispatchRoutineChecks(ctx, svc, now),
		s.dispatchCrossChecks(ctx, svc, now),
	)
}

// dispatchExploration starts the first queued exploration whose site is free.
func (s *Scheduler) dispatchExploration(ctx context.Context, svc Service, now time.Time) error {
	if s.explorationRunning {
		return nil
	}
	if err := s.lookUpQueuedSites(ctx); err != nil {
		return err
	}
	i := slices.IndexFunc(s.queue, func(q queuedJob) bool { return s.siteFree(q.site, now) })
	if i < 0 {
		return nil
	}
	q := s.queue[i]
	s.queue = slices.Delete(s.queue, i, i+1)
	s.start(ctx, job{
		kind: kindExploration, monitorID: q.job.MonitorID, site: q.site,
		run: func(ctx context.Context) error { return svc.RunExploration(ctx, q.job) },
	}, now)
	return nil
}

// lookUpQueuedSites fills in the site of each queued job that doesn't have one yet. A job whose monitor was deleted is
// dropped.
func (s *Scheduler) lookUpQueuedSites(ctx context.Context) error {
	for i := 0; i < len(s.queue); i++ {
		q := &s.queue[i]
		if q.site != "" {
			continue
		}
		m, err := s.store.GetMonitor(ctx, q.job.MonitorID)
		if errors.Is(err, sql.ErrNoRows) {
			s.log.InfoContext(ctx, "scheduler: dropped an exploration job: its monitor was deleted",
				"monitor", q.job.MonitorID, "kind", q.job.Kind)
			delete(s.explorations, q.job.MonitorID)
			s.queue = slices.Delete(s.queue, i, i+1)
			i--
			continue
		}
		if err != nil {
			return fmt.Errorf("scheduler: look up the site of monitor %d: %w", q.job.MonitorID, err)
		}
		q.site = m.Site
	}
	return nil
}

func (s *Scheduler) dispatchRoutineChecks(ctx context.Context, svc Service, now time.Time) error {
	if s.routineRunning == routineWorkers {
		return nil
	}
	due, err := s.store.ListDueMonitors(ctx, ts(now))
	if err != nil {
		return fmt.Errorf("scheduler: list the due monitors: %w", err)
	}
	for _, m := range due {
		if s.routineRunning == routineWorkers {
			break
		}
		if !s.siteFree(m.Site, now) {
			continue
		}
		s.start(ctx, job{
			kind: kindRoutine, monitorID: m.ID, site: m.Site,
			run: func(ctx context.Context) error { return svc.RunRoutineCheck(ctx, m.ID) },
		}, now)
	}
	return nil
}

func (s *Scheduler) dispatchCrossChecks(ctx context.Context, svc Service, now time.Time) error {
	if s.routineRunning == routineWorkers {
		return nil
	}
	active, err := s.store.ListMonitorsByStatus(ctx, "active")
	if err != nil {
		return fmt.Errorf("scheduler: list the active monitors: %w", err)
	}
	for _, m := range active {
		if s.routineRunning == routineWorkers {
			break
		}
		due, err := crossCheckDue(m, now)
		if err != nil {
			return err
		}
		if !due || !s.siteFree(m.Site, now) {
			continue
		}
		s.start(ctx, job{
			kind: kindCrossCheck, monitorID: m.ID, site: m.Site,
			run: func(ctx context.Context) error { return svc.RunCrossCheck(ctx, m.ID) },
		}, now)
	}
	return nil
}

// crossCheckDue reports whether a week has passed since m's last cross-check or, if it has had none, since it became
// active.
func crossCheckDue(m db.Monitor, now time.Time) (bool, error) {
	last := m.LastCrosscheckAt
	if !last.Valid {
		last = m.ActiveSince
	}
	t, err := time.Parse(time.RFC3339, last.String)
	if err != nil {
		return false, fmt.Errorf("scheduler: monitor %d: the time its cross-check week started: %w", m.ID, err)
	}
	return now.Sub(t) >= crossCheckEvery, nil
}

func (s *Scheduler) siteFree(site string, now time.Time) bool {
	st := s.sites[site]
	return !st.busy && now.Sub(st.lastStart) >= siteSpacing
}

// start takes a worker and the job's site, and runs the job. The caller holds mu.
func (s *Scheduler) start(ctx context.Context, j job, now time.Time) {
	s.sites[j.site] = siteState{busy: true, lastStart: now}
	ctx, cancel := context.WithCancelCause(ctx)
	if j.kind == kindExploration {
		s.explorationRunning = true
		s.runningMonitor, s.cancelRunning = j.monitorID, cancel
	} else {
		s.routineRunning++
	}
	s.jobs.Go(func() {
		s.run(ctx, j)
		cancel(nil)
		s.finish(j)
	})
}

func (s *Scheduler) run(ctx context.Context, j job) {
	if err := s.browser.WaitHealthy(ctx, browserWait); err != nil {
		// The job runs anyway and records the browser's failure as a transient error. A browser that stays down then
		// surfaces through the stale flag.
		s.log.ErrorContext(ctx, "scheduler: the browser is down; running the job anyway", "kind", j.kind,
			"monitor", j.monitorID, "err", err)
	}
	if err := j.run(ctx); err != nil {
		s.log.ErrorContext(ctx, "scheduler: job failed", "kind", j.kind, "monitor", j.monitorID, "err", err)
	}
}

func (s *Scheduler) finish(j job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sites[j.site]
	st.busy = false
	s.sites[j.site] = st
	if j.kind == kindExploration {
		s.explorationRunning = false
		s.runningMonitor, s.cancelRunning = 0, nil
		delete(s.explorations, j.monitorID)
	} else {
		s.routineRunning--
	}
}

// ts is the store's one time format.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }
