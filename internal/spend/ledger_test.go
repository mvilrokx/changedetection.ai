package spend

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

// testLogger writes to the test's output, which go test shows only for a failed test or with -v.
func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(t.Output(), nil))
}

// clock is a settable time for a Ledger or Gate.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func record(t *testing.T, l *Ledger, costs ...float64) {
	t.Helper()
	var as []Attempt
	for _, c := range costs {
		as = append(as, Attempt{Model: "claude-opus-5-5", CostUSD: c})
	}
	if _, err := l.Record(context.Background(), nil, nil, as); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

func monthSpend(t *testing.T, l *Ledger, now time.Time) float64 {
	t.Helper()
	got, err := l.MonthSpend(context.Background(), now)
	if err != nil {
		t.Fatalf("MonthSpend: %v", err)
	}
	return got
}

func TestRecordWritesOneRowPerAttempt(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	m, err := s.Q().CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  store.LocalUserID,
		Question: "q", StartUrl: "https://example.com/", Site: "example.com", CreatedAt: at.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	c, err := s.Q().
		InsertCheck(ctx, db.InsertCheckParams{MonitorID: m.ID, Kind: "exploration", StartedAt: at.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("InsertCheck: %v", err)
	}
	l := NewLedger(s, (&clock{at}).now, events.New(), testLogger(t))
	attempts := []Attempt{
		{
			Model:            "claude-opus-5-5",
			InputTokens:      1,
			CacheWriteTokens: 2,
			CacheReadTokens:  3,
			OutputTokens:     4,
			CostUSD:          0.25,
		},
		{
			Model:            "claude-opus-5",
			InputTokens:      5,
			CacheWriteTokens: 6,
			CacheReadTokens:  7,
			OutputTokens:     8,
			CostUSD:          0.5,
		},
		{Model: "claude-haiku-5-5", InputTokens: 9, OutputTokens: 10, CostUSD: 0.125},
	}

	total, err := l.Record(ctx, &m.ID, &c.ID, attempts)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}

	if !near(total, 0.875) {
		t.Errorf("Record total = %v, want 0.875", total)
	}
	rows, err := s.Q().ListSpend(ctx)
	if err != nil {
		t.Fatalf("ListSpend: %v", err)
	}
	if len(rows) != len(attempts) {
		t.Fatalf("spend has %d rows, want %d", len(rows), len(attempts))
	}
	var sum float64
	for i, r := range rows {
		a := attempts[i]
		want := db.Spend{
			ID:               r.ID,
			At:               "2026-12-01T09:30:00Z",
			MonitorID:        sql.NullInt64{Int64: m.ID, Valid: true},
			CheckID:          sql.NullInt64{Int64: c.ID, Valid: true},
			Model:            a.Model,
			InputTokens:      a.InputTokens,
			CacheWriteTokens: a.CacheWriteTokens,
			CacheReadTokens:  a.CacheReadTokens,
			OutputTokens:     a.OutputTokens,
			CostUsd:          a.CostUSD,
		}
		if r != want {
			t.Errorf("row %d = %+v, want %+v", i, r, want)
		}
		sum += r.CostUsd
	}
	if !near(sum, total) {
		t.Errorf("rows sum to %v, Record returned %v", sum, total)
	}
}

func TestMonthSpendCountsOnlyTheCurrentUTCMonth(t *testing.T) {
	c := &clock{}
	l := NewLedger(openStore(t), c.now, events.New(), testLogger(t))
	for at, cost := range map[string]float64{
		"2026-11-30T23:59:59Z": 1,
		"2026-12-01T00:00:00Z": 2,
		"2026-12-31T23:59:59Z": 4,
		"2027-01-01T00:00:00Z": 8,
	} {
		ts, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		c.t = ts
		record(t, l, cost)
	}

	// 05:00 on 1 January in UTC+10 is still 31 December in UTC.
	now := time.Date(2027, 1, 1, 5, 0, 0, 0, time.FixedZone("UTC+10", 10*60*60))
	if got := monthSpend(t, l, now); !near(got, 6) {
		t.Errorf("MonthSpend = %v, want 6 (the two December rows)", got)
	}
}

func TestMonthSpendKeepsADeletedMonitorsSpend(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	m, err := s.Q().CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  store.LocalUserID,
		Question: "q", StartUrl: "https://example.com/", Site: "example.com", CreatedAt: at.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	l := NewLedger(s, (&clock{at}).now, events.New(), testLogger(t))
	if _, err := l.Record(ctx, &m.ID, nil, []Attempt{{Model: "claude-opus-5-5", CostUSD: 0.12}}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if err := s.Q().DeleteMonitor(ctx, m.ID); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}

	if got := monthSpend(t, l, at); !near(got, 0.12) {
		t.Errorf("MonthSpend after deleting the monitor = %v, want 0.12", got)
	}
}

// The dashboard's spend figure and an exploration's "cost so far" update from this event.
func TestRecordPublishesSpendChanged(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bus := events.New()
	ch, unsubscribe := bus.Subscribe()
	defer unsubscribe()
	l := NewLedger(s, (&clock{at}).now, bus, testLogger(t))
	m, err := s.Q().CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  store.LocalUserID,
		Question: "q", StartUrl: "https://example.com/", Site: "example.com", CreatedAt: at.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}

	if _, err := l.Record(ctx, &m.ID, nil, []Attempt{{Model: "claude-opus-5-5", CostUSD: 0.1}}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	select {
	case e := <-ch:
		if e.Kind != events.KindSpendChanged || e.MonitorID != m.ID {
			t.Errorf("event = %+v, want spend_changed for monitor %d", e, m.ID)
		}
	default:
		t.Fatal("Record published no event")
	}
}

func TestMonitorAndCheckSpend(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	at := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	newMonitor := func() int64 {
		t.Helper()
		m, err := s.Q().CreateMonitor(ctx, db.CreateMonitorParams{
			OwnerID:  store.LocalUserID,
			Question: "q", StartUrl: "https://example.com/", Site: "example.com", CreatedAt: at.Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("CreateMonitor: %v", err)
		}
		return m.ID
	}
	newCheck := func(monitorID int64) int64 {
		t.Helper()
		c, err := s.Q().
			InsertCheck(ctx, db.InsertCheckParams{MonitorID: monitorID, Kind: "exploration", StartedAt: at.Format(time.RFC3339)})
		if err != nil {
			t.Fatalf("InsertCheck: %v", err)
		}
		return c.ID
	}
	a, b := newMonitor(), newMonitor()
	aCheck, bCheck := newCheck(a), newCheck(b)
	c := &clock{at.AddDate(0, -1, 0)}
	l := NewLedger(s, c.now, events.New(), testLogger(t))
	spend := func(monitorID, checkID *int64, cost float64) {
		t.Helper()
		if _, err := l.Record(
			ctx,
			monitorID,
			checkID,
			[]Attempt{{Model: "claude-opus-5-5", CostUSD: cost}},
		); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	spend(&a, &aCheck, 1) // last month
	c.t = at
	spend(&a, &aCheck, 0.25)
	spend(&a, nil, 0.125)
	spend(&b, &bCheck, 2)
	spend(nil, nil, 4)

	month, err := l.MonitorMonthSpend(ctx, a, at)
	if err != nil || !near(month, 0.375) {
		t.Errorf("MonitorMonthSpend(a) = %v, %v; want 0.375", month, err)
	}
	check, err := l.CheckSpend(ctx, aCheck)
	if err != nil || !near(check, 1.25) {
		t.Errorf("CheckSpend(a's check) = %v, %v; want 1.25", check, err)
	}
	none, err := l.CheckSpend(ctx, 999)
	if err != nil || none != 0 {
		t.Errorf("CheckSpend(999) = %v, %v; want 0", none, err)
	}
}

// An [Attempt] at an unknown model is priced at the highest rates, which errs high, and the log says the price table
// lacks it.
func TestRecordLogsAnAttemptAtAModelWithNoPrice(t *testing.T) {
	var logs bytes.Buffer
	l := NewLedger(openStore(t), (&clock{}).now, events.New(), slog.New(slog.NewTextHandler(&logs, nil)))

	if _, err := l.Record(context.Background(), nil, nil, []Attempt{
		{Model: "claude-opus-5-5", CostUSD: 1},
		{Model: "claude-unknown-9", CostUSD: 2},
	}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	got := logs.String()
	if strings.Count(got, "no price for this model") != 1 || !strings.Contains(got, "model=claude-unknown-9") {
		t.Errorf("log = %q, want one line about claude-unknown-9's missing price", got)
	}
}
