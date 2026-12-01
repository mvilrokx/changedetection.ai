// Package monitor is the monitor lifecycle: routine checks, applying observations and the notify rules. The web
// handlers and the scheduler call it; it reaches the browser, the judge and the repair queue through small
// interfaces, so tests use fakes.
package monitor

import (
	"context"
	"database/sql"
	"math/rand/v2"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/store"
)

// Runner runs a recipe in a fresh browser session locked to site. BrowserRunner is the real one.
type Runner interface {
	RunRecipe(ctx context.Context, site policy.Site, r browser.Recipe) browser.RecipeOutcome
}

// Judge is the part of *judge.Judge the lifecycle uses.
type Judge interface {
	JudgeChange(ctx context.Context, in judge.ChangeInput) (judge.ChangeVerdict, error)
	AnswersDiffer(ctx context.Context, oldAnswer, newAnswer, question string, monitorID, checkID int64) (bool, error)
}

// Repairs queues a repair exploration. The scheduler implements it, because repairs share its exploration queue.
type Repairs interface {
	QueueRepair(monitorID int64, reason string)
}

type Clock interface {
	Now() time.Time
}

// Jitter returns a random offset within ±10% of interval, so that monitors created together don't stay in step.
type Jitter func(interval time.Duration) time.Duration

// RandomJitter is the production Jitter.
func RandomJitter(interval time.Duration) time.Duration {
	return time.Duration((rand.Float64()*0.2 - 0.1) * float64(interval))
}

// Service holds the monitor lifecycle's domain logic.
type Service struct {
	store   *store.Store
	bus     *events.Bus
	runner  Runner
	judge   Judge
	repairs Repairs
	clock   Clock
	jitter  Jitter
}

func New(st *store.Store, bus *events.Bus, runner Runner, j Judge, repairs Repairs, clock Clock, jitter Jitter) *Service {
	return &Service{store: st, bus: bus, runner: runner, judge: j, repairs: repairs, clock: clock, jitter: jitter}
}

func (s *Service) publish(kind events.Kind, monitorID int64) {
	s.bus.Publish(events.Event{Kind: kind, MonitorID: monitorID, At: s.clock.Now()})
}

// ts is the store's one time format.
func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func nullString(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

func nullBool(b bool) sql.NullBool { return sql.NullBool{Bool: b, Valid: true} }

// optionalID is how the store takes an ID that a caller leaves 0.
func optionalID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }
