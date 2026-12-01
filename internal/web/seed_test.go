package web

import (
	"os"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/spend"
	"changedetection/internal/store"
)

// TestSeedForVisualCheck fills the database at $WEB_SEED_DB with the dashboard tests' monitors, timed from now, so the
// real app can be run on it and screenshotted. It runs only when WEB_SEED_DB is set.
func TestSeedForVisualCheck(t *testing.T) {
	path := os.Getenv("WEB_SEED_DB")
	if path == "" {
		t.Skip("set WEB_SEED_DB to a database path to seed it")
	}
	st, err := store.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	seedDashboardAt(t, st, time.Now())
	ledger := spend.NewLedger(st, time.Now, events.New())
	if _, err := ledger.Record(t.Context(), nil, nil, []spend.Attempt{{Model: "claude-haiku-5-5", CostUSD: 0.37}}); err != nil {
		t.Fatal(err)
	}
}
