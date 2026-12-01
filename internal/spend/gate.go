package spend

import (
	"context"
	"errors"
	"fmt"
	"time"

	"changedetection/internal/store/db"
)

// ErrBudgetExhausted is why a model call was refused: it could take the month's spend over the budget.
var ErrBudgetExhausted = errors.New("spend: the monthly AI budget is used up")

// thresholds are the shares of the budget, in percent, that Crossed reports.
var thresholds = []int{80, 100}

// Gate keeps model calls inside the monthly budget in settings.
type Gate struct {
	ledger *Ledger
	now    func() time.Time
}

func NewGate(l *Ledger, now func() time.Time) *Gate {
	return &Gate{ledger: l, now: now}
}

// Allow returns ErrBudgetExhausted if a call that costs worstCaseUSD could take this month's spend over the budget.
// The budget is read on every call, so a change in settings applies to the next one.
func (g *Gate) Allow(ctx context.Context, worstCaseUSD float64) error {
	spent, err := g.ledger.MonthSpend(ctx, g.now())
	if err != nil {
		return err
	}
	budget, err := g.budget(ctx)
	if err != nil {
		return err
	}
	if spent+worstCaseUSD > budget {
		return fmt.Errorf("%w: $%.2f of $%.2f spent this month, and the next call could cost up to $%.2f",
			ErrBudgetExhausted, spent, budget, worstCaseUSD)
	}
	return nil
}

// WorstCase is the most a request to model can cost, with estInputTokens of input and maxTokens of output.
func WorstCase(model string, estInputTokens, maxTokens int64) float64 {
	// Haiku has no server-side refusal fallback, so a Haiku request is billed at Haiku's rates. Every other request is
	// sent with fallbacks "default", where the server picks the fallback model by the refusal's category. So the
	// models it can be billed at are unknown, and the table's highest rates stand in for them. That errs high on
	// purpose.
	p := highestPrice()
	if model == haiku {
		p = prices[haiku]
	}
	// Top-level cache_control can write every input token to the cache, and a cache write costs more than input.
	return (float64(estInputTokens)*max(p.input, p.cacheWrite) + float64(maxTokens)*p.output) / million
}

// Crossed returns the thresholds that now's month's spend has reached and that no earlier call returned in that
// month (UTC), and records them as returned. Concurrent callers never both get the same threshold. Sending the
// notification is the caller's job.
func (g *Gate) Crossed(ctx context.Context, now time.Time) ([]int, error) {
	spent, err := g.ledger.MonthSpend(ctx, now)
	if err != nil {
		return nil, err
	}
	budget, err := g.budget(ctx)
	if err != nil {
		return nil, err
	}
	month := now.UTC().Format("2006-01")
	var crossed []int
	for _, threshold := range thresholds {
		if spent < budget*float64(threshold)/100 {
			continue
		}
		inserted, err := g.ledger.store.Q().InsertBudgetAlert(ctx, db.InsertBudgetAlertParams{
			Month: month, Threshold: int64(threshold),
		})
		if err != nil {
			return nil, fmt.Errorf("spend: record the %d%% alert for %s: %w", threshold, month, err)
		}
		if inserted == 1 {
			crossed = append(crossed, threshold)
		}
	}
	return crossed, nil
}

func (g *Gate) budget(ctx context.Context) (float64, error) {
	s, err := g.ledger.store.Q().GetSettings(ctx)
	if err != nil {
		return 0, fmt.Errorf("spend: read the budget: %w", err)
	}
	return s.MonthlyBudgetUsd, nil
}
