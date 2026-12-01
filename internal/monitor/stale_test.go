package monitor

import (
	"context"
	"slices"
	"testing"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/store/db"
)

func (h *harness) checkStale() {
	h.t.Helper()
	if err := h.svc.CheckStale(context.Background()); err != nil {
		h.t.Fatalf("CheckStale: %v", err)
	}
}

func (h *harness) wantNotStale(m db.Monitor) {
	h.t.Helper()
	if got := h.monitor(m.ID); got.Stale {
		h.t.Error("stale = true, want false")
	}
	if ns := h.notifications(m.ID); len(ns) != 0 {
		h.t.Errorf("notifications = %+v, want none", ns)
	}
}

// wantStale checks that m is stale with exactly one stale notification.
func (h *harness) wantStale(m db.Monitor) {
	h.t.Helper()
	if got := h.monitor(m.ID); !got.Stale {
		h.t.Error("stale = false, want true")
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 || ns[0].Kind != "stale" || ns[0].Status != "pending" {
		h.t.Errorf("notifications = %+v, want one pending stale notification", ns)
	}
}

func TestStaleAfterNoSuccessForMaxOf24HoursAnd3Intervals(t *testing.T) {
	for name, tt := range map[string]struct {
		intervalMinutes int64
		after           time.Duration
	}{
		"24 hours for a short interval": {10, 24 * time.Hour},
		"3 intervals for a long one":    {12 * 60, 36 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			lastSuccess := t0.Add(-tt.after + time.Second)
			m := h.createMonitor(monitorSetup{
				intervalMinutes: tt.intervalMinutes,
				activeSince:     lastSuccess.Add(-72 * time.Hour),
				lastSuccessAt:   lastSuccess,
			})

			h.checkStale()
			h.wantNotStale(m)

			h.clock.t = t0.Add(time.Second)
			h.checkStale()
			h.checkStale()
			h.clock.t = t0.Add(time.Hour)
			h.checkStale()

			h.wantStale(m)
			if !slices.Contains(h.eventKinds(), events.KindStatusChanged) {
				t.Error("no status_changed event")
			}
		})
	}
}

func TestStaleWithoutAnySuccessCountsFromActiveSince(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{activeSince: t0.Add(-24 * time.Hour)})

	h.checkStale()

	h.wantStale(m)
}

func TestStaleTimerStartsAgainAtActiveSince(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(
		monitorSetup{lastSuccessAt: t0.Add(-30 * 24 * time.Hour), activeSince: t0.Add(-23 * time.Hour)},
	)

	h.checkStale()
	h.wantNotStale(m)

	h.clock.t = t0.Add(time.Hour)
	h.checkStale()
	h.wantStale(m)
}

func TestStaleNeverSetWhilePaused(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{
		status: "paused", lastSuccessAt: t0.Add(-30 * 24 * time.Hour), activeSince: t0.Add(-30 * 24 * time.Hour),
	})

	h.checkStale()

	h.wantNotStale(m)
}

func TestStaleClearedByTheNextSuccessfulRoutineCheck(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{stale: true, lastExtract: "Sold out", lastSuccessAt: t0.Add(-48 * time.Hour)})
	h.runner.outcomes = []browser.RecipeOutcome{ok("Sold out")}

	h.routineCheck(m)

	if got := h.monitor(m.ID); got.Stale || got.LastSuccessAt.String != ts(t0) {
		t.Errorf("stale=%v last_success_at=%v, want false, %s", got.Stale, got.LastSuccessAt, ts(t0))
	}
}
