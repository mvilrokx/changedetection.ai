package spend

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// Publisher is where the ledger announces new spend, so live pages can show it.
type Publisher interface {
	Publish(events.Event)
}

// Ledger writes each priced [Attempt] to the append-only spend table and sums their costs.
type Ledger struct {
	store *store.Store
	now   func() time.Time
	bus   Publisher
	log   *slog.Logger
}

func NewLedger(s *store.Store, now func() time.Time, bus Publisher, log *slog.Logger) *Ledger {
	return &Ledger{store: s, now: now, bus: bus, log: log}
}

// Record writes one spend row per [Attempt] and returns their total cost. monitorID and checkID may be nil. An
// [Attempt] at a model with no price is logged, so that the price table gets updated.
func (l *Ledger) Record(ctx context.Context, monitorID, checkID *int64, attempts []Attempt) (float64, error) {
	at := l.now().UTC().Format(time.RFC3339)
	var total float64
	for _, a := range attempts {
		if _, ok := prices[a.Model]; !ok {
			l.log.ErrorContext(ctx, "spend: no price for this model; it is priced at the highest rates",
				"model", a.Model)
		}
		if _, err := l.store.Q().InsertSpend(ctx, db.InsertSpendParams{
			At:               at,
			MonitorID:        nullInt64(monitorID),
			CheckID:          nullInt64(checkID),
			Model:            a.Model,
			InputTokens:      a.InputTokens,
			CacheWriteTokens: a.CacheWriteTokens,
			CacheReadTokens:  a.CacheReadTokens,
			OutputTokens:     a.OutputTokens,
			CostUsd:          a.CostUSD,
		}); err != nil {
			return 0, fmt.Errorf("spend: record %s attempt: %w", a.Model, err)
		}
		total += a.CostUSD
	}
	if len(attempts) > 0 {
		var id int64
		if monitorID != nil {
			id = *monitorID
		}
		l.bus.Publish(events.Event{Kind: events.KindSpendChanged, MonitorID: id, At: l.now()})
	}
	return total, nil
}

// MonthSpend is the total spend in now's calendar month, in UTC.
func (l *Ledger) MonthSpend(ctx context.Context, now time.Time) (float64, error) {
	start := monthStart(now)
	total, err := l.store.Q().SumSpend(ctx, db.SumSpendParams{
		Since: start.Format(time.RFC3339),
		Until: start.AddDate(0, 1, 0).Format(time.RFC3339),
	})
	if err != nil {
		return 0, fmt.Errorf("spend: sum %s: %w", start.Format("2006-01"), err)
	}
	return total, nil
}

// MonitorMonthSpend is one monitor's spend in now's calendar month, in UTC.
func (l *Ledger) MonitorMonthSpend(ctx context.Context, monitorID int64, now time.Time) (float64, error) {
	start := monthStart(now)
	total, err := l.store.Q().SumMonitorSpend(ctx, db.SumMonitorSpendParams{
		MonitorID: sql.NullInt64{Int64: monitorID, Valid: true},
		Since:     start.Format(time.RFC3339),
		Until:     start.AddDate(0, 1, 0).Format(time.RFC3339),
	})
	if err != nil {
		return 0, fmt.Errorf("spend: sum monitor %d's %s: %w", monitorID, start.Format("2006-01"), err)
	}
	return total, nil
}

// CheckSpend is everything one check has cost so far.
func (l *Ledger) CheckSpend(ctx context.Context, checkID int64) (float64, error) {
	total, err := l.store.Q().SumCheckSpend(ctx, sql.NullInt64{Int64: checkID, Valid: true})
	if err != nil {
		return 0, fmt.Errorf("spend: sum check %d: %w", checkID, err)
	}
	return total, nil
}

func monthStart(now time.Time) time.Time {
	now = now.UTC()
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func nullInt64(p *int64) sql.NullInt64 {
	if p == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: *p, Valid: true}
}
