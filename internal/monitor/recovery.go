package monitor

import (
	"context"
	"fmt"

	"changedetection/internal/store/db"
)

const restartReason = "app restarted"

// RecoverAfterRestart settles what the last run of the app left unfinished, before the scheduler starts. Its queue
// was in memory, so every exploration it held, queued or running, is gone. It settles what is left as follows:
//   - A new monitor's exploration failed, and the person can retry it.
//   - A repair ended, and the monitor is active with its failure count kept. So its next recipe failure queues the
//     repair again.
//   - Every check still open ended, a routine one as a transient error and any other as failed.
func (s *Service) RecoverAfterRestart(ctx context.Context) error {
	q := s.store.Q()
	now := ts(s.clock.Now())
	exploring, err := q.ListMonitorsByStatus(ctx, statusExploring)
	if err != nil {
		return fmt.Errorf("monitor: recover: list the exploring monitors: %w", err)
	}
	for _, m := range exploring {
		open, err := q.CountUnfinishedChecks(ctx, m.ID)
		if err != nil {
			return fmt.Errorf("monitor %d: recover: count its open checks: %w", m.ID, err)
		}
		// An exploration that was still queued has no check, and the person needs one that says why it failed.
		if open == 0 {
			if _, err := q.InsertCheck(
				ctx,
				db.InsertCheckParams{MonitorID: m.ID, Kind: "exploration", StartedAt: now},
			); err != nil {
				return fmt.Errorf("monitor %d: recover: add the failed exploration's check: %w", m.ID, err)
			}
		}
	}
	if err := q.FinishInterruptedChecks(ctx, db.FinishInterruptedChecksParams{
		FinishedAt: nullString(now), Error: nullString(restartReason),
	}); err != nil {
		return fmt.Errorf("monitor: recover: finish the open checks: %w", err)
	}
	if err := q.FailInterruptedExplorations(ctx); err != nil {
		return fmt.Errorf("monitor: recover: fail the explorations: %w", err)
	}
	if err := q.EndInterruptedRepairs(ctx); err != nil {
		return fmt.Errorf("monitor: recover: end the repairs: %w", err)
	}
	return nil
}
