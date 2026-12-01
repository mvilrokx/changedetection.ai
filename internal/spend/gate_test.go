package spend

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

var december = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// newGate returns a gate over a fresh store with the default $10 budget, and the ledger and clock it shares.
func newGate(t *testing.T) (*Gate, *Ledger, *store.Store, *clock) {
	t.Helper()
	s := openStore(t)
	c := &clock{december}
	l := NewLedger(s, c.now, events.New(), testLogger(t))
	return NewGate(l, c.now), l, s, c
}

func setBudget(t *testing.T, s *store.Store, usd float64) {
	t.Helper()
	ctx := context.Background()
	cur, err := s.Q().GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if err := s.Q().UpdateSettings(ctx, db.UpdateSettingsParams{
		DefaultNotifyUrls: cur.DefaultNotifyUrls, MonthlyBudgetUsd: usd,
	}); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
}

func TestAllowRefusesAWorstCaseThatWouldExceedTheBudget(t *testing.T) {
	g, l, _, _ := newGate(t)
	record(t, l, 9.80)

	if err := g.Allow(context.Background(), 0.25); !errors.Is(err, ErrBudgetExhausted) {
		t.Errorf("Allow($0.25) with $9.80 of $10 spent = %v, want ErrBudgetExhausted", err)
	}
	if err := g.Allow(context.Background(), 0.15); err != nil {
		t.Errorf("Allow($0.15) with $9.80 of $10 spent = %v, want nil", err)
	}
}

func TestAllowReadsTheBudgetFromSettingsEachTime(t *testing.T) {
	g, l, s, _ := newGate(t)
	record(t, l, 9.80)
	if err := g.Allow(context.Background(), 0.25); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("Allow($0.25) at the $10 budget = %v, want ErrBudgetExhausted", err)
	}

	setBudget(t, s, 20)

	if err := g.Allow(context.Background(), 0.25); err != nil {
		t.Errorf("Allow($0.25) after raising the budget to $20 = %v, want nil", err)
	}
}

func TestWorstCase(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  float64
	}{
		// The table's highest rates, both Fable 5.1's: a $12.50 cache write for the input and $50 for the output.
		{"claude-opus-5-5", 12.50 + 50},
		{"claude-unknown", 12.50 + 50},
		// Haiku has no server-side fallback, so its own rates.
		{"claude-haiku-5-5", 0.10 + 0.50},
	} {
		if got := WorstCase(tc.model, 1_000_000, 1_000_000); !near(got, tc.want) {
			t.Errorf("WorstCase(%s, 1M, 1M) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func crossed(t *testing.T, g *Gate, now time.Time) []int {
	t.Helper()
	got, err := g.Crossed(context.Background(), now)
	if err != nil {
		t.Fatalf("Crossed: %v", err)
	}
	return got
}

func TestCrossedReportsEachThresholdOncePerMonth(t *testing.T) {
	g, l, _, c := newGate(t)

	if got := crossed(t, g, december); len(got) != 0 {
		t.Errorf("Crossed with nothing spent = %v, want none", got)
	}

	record(t, l, 8.50)
	if got := crossed(t, g, december); !slices.Equal(got, []int{80}) {
		t.Errorf("Crossed at 85%% = %v, want [80]", got)
	}
	if got := crossed(t, g, december); len(got) != 0 {
		t.Errorf("Crossed at 85%% again = %v, want none", got)
	}

	record(t, l, 1.50)
	if got := crossed(t, g, december); !slices.Equal(got, []int{100}) {
		t.Errorf("Crossed at 100%% = %v, want [100]", got)
	}
	if got := crossed(t, g, december); len(got) != 0 {
		t.Errorf("Crossed at 100%% again = %v, want none", got)
	}

	january := time.Date(2027, 1, 3, 8, 0, 0, 0, time.UTC)
	c.t = january
	record(t, l, 10)
	if got := crossed(t, g, january); !slices.Equal(got, []int{80, 100}) {
		t.Errorf("Crossed at 100%% in a new month = %v, want [80 100]", got)
	}
}

func TestCrossedConcurrentCallsReportEachThresholdOnce(t *testing.T) {
	g, l, _, _ := newGate(t)
	record(t, l, 10)

	var mu sync.Mutex
	var all []int
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			got, err := g.Crossed(context.Background(), december)
			if err != nil {
				t.Errorf("Crossed: %v", err)
			}
			mu.Lock()
			all = append(all, got...)
			mu.Unlock()
		})
	}
	wg.Wait()

	slices.Sort(all)
	if !slices.Equal(all, []int{80, 100}) {
		t.Errorf("concurrent Crossed calls returned %v in total, want [80 100]", all)
	}
}
