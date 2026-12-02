// Package monitor is the monitor lifecycle. It covers the person's actions on a monitor, routine checks, explorations
// and cross-checks. It also covers the stale flag, applying observations and the notification rules, and recovery after
// a restart. The web handlers and the scheduler call it. It reaches the browser, the judge, the explorer, the
// exploration queue and DNS through small interfaces, so tests use fakes. It never starts goroutines: the scheduler's
// workers call it.
package monitor

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// Runner works in a fresh browser session locked to site. BrowserRunner is the real one.
type Runner interface {
	RunRecipe(ctx context.Context, site policy.Site, r browser.Recipe) browser.RecipeOutcome
	// PageText loads url and returns the page's visible text.
	PageText(ctx context.Context, site policy.Site, url string) (string, error)
}

// Judge is the part of *judge.Judge the lifecycle uses.
type Judge interface {
	JudgeChange(ctx context.Context, in judge.ChangeInput) (judge.ChangeVerdict, error)
	ConditionMet(ctx context.Context, in judge.ConditionInput) (bool, string, error)
	AnswersDiffer(ctx context.Context, oldAnswer, newAnswer, question string, monitorID, checkID int64) (bool, error)
}

// Explorer runs one exploration with Claude. *agent.Explorer is the real one.
type Explorer interface {
	Explore(ctx context.Context, req agent.ExploreRequest) (agent.ExploreResult, error)
}

// Queue is the scheduler's prioritised exploration queue; its workers run each job with RunExploration. Enqueue drops
// a job when one for the same monitor is already queued or running, so callers queue without checking.
type Queue interface {
	Enqueue(job ExplorationJob)
	// CancelExploration removes the monitor's queued job, or cancels its running one. It reports whether it removed a
	// queued job.
	CancelExploration(monitorID int64) (queued bool)
}

// Resolver looks up a host's addresses. *[net.Resolver] is the real one.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type Clock interface {
	Now() time.Time
}

// Jitter returns a random offset within ±10% of interval, so that monitors created together don't stay in step.
type Jitter func(interval time.Duration) time.Duration

// RandomJitter spreads its jitter evenly from -maxJitter to +maxJitter, as shares of the interval.
const (
	maxJitter   = 0.1
	jitterRange = 2 * maxJitter
)

// RandomJitter is the production Jitter.
func RandomJitter(interval time.Duration) time.Duration {
	//nolint:gosec // Jitter only spreads check times apart; nothing depends on it being unpredictable.
	return time.Duration((rand.Float64()*jitterRange - maxJitter) * float64(interval))
}

// Service holds the monitor lifecycle's domain logic.
type Service struct {
	store    *store.Store
	bus      *events.Bus
	runner   Runner
	judge    Judge
	explorer Explorer
	queue    Queue
	resolver Resolver
	clock    Clock
	jitter   Jitter
	// allowCIDRs holds private ranges that Create accepts besides public addresses. See AllowCIDRs.
	allowCIDRs []netip.Prefix
}

func New(st *store.Store, bus *events.Bus, runner Runner, j Judge, explorer Explorer, queue Queue, resolver Resolver,
	clock Clock, jitter Jitter,
) *Service {
	return &Service{
		store: st, bus: bus, runner: runner, judge: j, explorer: explorer, queue: queue, resolver: resolver,
		clock: clock, jitter: jitter,
	}
}

// AllowCIDRs makes Create accept a host whose addresses are each public or inside cidrs. It is test-only, set from
// MONITOR_ALLOW_CIDRS, so the end-to-end test can monitor a page on the sandbox network; production never sets it.
func (s *Service) AllowCIDRs(cidrs []netip.Prefix) { s.allowCIDRs = cidrs }

func (s *Service) publish(kind events.Kind, monitorID int64) {
	s.bus.Publish(events.Event{Kind: kind, MonitorID: monitorID, At: s.clock.Now()})
}

// The monitor statuses.
const (
	statusExploring            = "exploring"
	statusAwaitingConfirmation = "awaiting_confirmation"
	statusExplorationFailed    = "exploration_failed"
	statusActive               = "active"
	statusPaused               = "paused"
	statusRepairing            = "repairing"
	statusBroken               = "broken"
)

func (s *Service) setStatus(ctx context.Context, monitorID int64, status string) error {
	if err := s.store.Q().
		UpdateMonitorStatus(ctx, db.UpdateMonitorStatusParams{Status: status, ID: monitorID}); err != nil {
		return fmt.Errorf("monitor %d: set the status to %s: %w", monitorID, status, err)
	}
	s.publish(events.KindStatusChanged, monitorID)
	return nil
}

// settleStatus is setStatus for the end of a repair or re-explore. A monitor paused meanwhile stays paused, and
// status becomes the one Resume restores.
func (s *Service) settleStatus(ctx context.Context, monitorID int64, status string) error {
	if err := s.store.Q().
		SettleMonitorStatus(ctx, db.SettleMonitorStatusParams{Status: status, ID: monitorID}); err != nil {
		return fmt.Errorf("monitor %d: settle the status at %s: %w", monitorID, status, err)
	}
	s.publish(events.KindStatusChanged, monitorID)
	return nil
}

// startCheck adds a running check of kind and announces it.
func (s *Service) startCheck(ctx context.Context, monitorID int64, kind string) (int64, error) {
	c, err := s.store.Q().
		InsertCheck(ctx, db.InsertCheckParams{MonitorID: monitorID, Kind: kind, StartedAt: ts(s.clock.Now())})
	if err != nil {
		return 0, fmt.Errorf("monitor %d: start a %s check: %w", monitorID, kind, err)
	}
	s.publish(events.KindCheckStarted, monitorID)
	return c.ID, nil
}

// finishCheck records how a check ended and announces it. reason is stored only when it isn't empty.
func (s *Service) finishCheck(ctx context.Context, monitorID, checkID int64, outcome, reason string) error {
	if err := s.store.Q().FinishCheckOutcome(ctx, db.FinishCheckOutcomeParams{
		FinishedAt: nullString(ts(s.clock.Now())),
		Outcome:    nullString(outcome),
		Error:      sql.NullString{String: reason, Valid: reason != ""},
		ID:         checkID,
	}); err != nil {
		return fmt.Errorf("monitor %d: finish check %d: %w", monitorID, checkID, err)
	}
	s.publish(events.KindCheckFinished, monitorID)
	return nil
}

// ts is the store's one time format.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func parseTS(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

func nullBool(b bool) sql.NullBool { return sql.NullBool{Bool: b, Valid: true} }

// optionalID is how the store takes an ID that a caller leaves 0.
func optionalID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }
