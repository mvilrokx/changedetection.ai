package monitor

import (
	"context"
	"testing"
	"time"

	"changedetection/internal/store/db"
)

func TestRecoverAfterRestart(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	exploring := h.createMonitor(monitorSetup{status: "exploring"})
	exploration := h.insertCheck(exploring.ID, "exploration")
	// Its exploration was still queued, so it has no check yet.
	queued := h.createMonitor(monitorSetup{status: "exploring"})
	repairing := h.createMonitor(monitorSetup{status: "repairing", failures: 2, repairFailures: 1})
	repair := h.insertCheck(repairing.ID, "repair")
	active := h.createMonitor(monitorSetup{})
	routine := h.insertCheck(active.ID, "routine")
	done := h.insertCheck(active.ID, "routine")
	if err := h.svc.finishCheck(ctx, active.ID, done.ID, "unchanged", ""); err != nil {
		t.Fatalf("finishCheck: %v", err)
	}
	restart := t0.Add(time.Hour)
	h.clock.t = restart

	if err := h.svc.RecoverAfterRestart(ctx); err != nil {
		t.Fatalf("RecoverAfterRestart: %v", err)
	}

	for _, m := range []db.Monitor{exploring, queued} {
		if got := h.monitor(m.ID).Status; got != "exploration_failed" {
			t.Errorf("exploring monitor %d: status = %q, want exploration_failed", m.ID, got)
		}
		cs := h.checks(m.ID)
		if len(cs) != 1 || cs[0].Kind != "exploration" {
			t.Fatalf("exploring monitor %d: checks = %+v, want one exploration check", m.ID, cs)
		}
		wantFinishedAtRestart(t, cs[0], restart, "failed")
	}
	if cs := h.checks(exploring.ID); cs[0].ID != exploration.ID {
		t.Errorf("the running exploration's check is %d, want the one that was running, %d", cs[0].ID, exploration.ID)
	}

	got := h.monitor(repairing.ID)
	if got.Status != "active" || got.ConsecutiveFailures != 2 || got.ConsecutiveRepairFailures != 1 {
		t.Errorf("repairing monitor: status=%q consecutive_failures=%d consecutive_repair_failures=%d, want active "+
			"with the counters kept", got.Status, got.ConsecutiveFailures, got.ConsecutiveRepairFailures)
	}
	if cs := h.checks(repairing.ID); len(cs) != 1 || cs[0].ID != repair.ID {
		t.Errorf("repairing monitor: checks = %+v, want only the repair's", cs)
	} else {
		wantFinishedAtRestart(t, cs[0], restart, "failed")
	}

	if got := h.monitor(active.ID).Status; got != "active" {
		t.Errorf("active monitor: status = %q, want active", got)
	}
	for _, c := range h.checks(active.ID) {
		switch c.ID {
		case routine.ID:
			wantFinishedAtRestart(t, c, restart, "transient_error")
		case done.ID:
			wantUntouched(t, c)
		}
	}
}

// wantFinishedAtRestart fails unless recovery finished c at restart with outcome, because the app restarted.
func wantFinishedAtRestart(t *testing.T, c db.Check, restart time.Time, outcome string) {
	t.Helper()
	if c.FinishedAt.String != ts(restart) || c.Outcome.String != outcome || c.Error.String != "app restarted" {
		t.Errorf("%s check finished_at=%v outcome=%v error=%v, want finished at %s as %s: app restarted",
			c.Kind, c.FinishedAt, c.Outcome, c.Error, ts(restart), outcome)
	}
}

// wantUntouched fails unless c is still the unchanged check that finished at t0, before the restart.
func wantUntouched(t *testing.T, c db.Check) {
	t.Helper()
	if c.FinishedAt.String != ts(t0) || c.Outcome.String != "unchanged" || c.Error.Valid {
		t.Errorf("finished check = %+v, want it untouched", c)
	}
}
