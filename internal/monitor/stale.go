package monitor

import (
	"context"
	"fmt"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/store/db"
)

const (
	notificationStale = "stale"

	minStaleAfter = 24 * time.Hour
	// staleAfterIntervals is how many intervals without a success make a monitor stale, when that is over a day.
	staleAfterIntervals = 3
)

// CheckStale flags each active monitor whose routine checks haven't succeeded for max(24 h, 3 × interval), and sends
// one notification when it does. The time counts from the last success or from when monitoring last started or
// resumed, whichever is later. The flag stays until a check succeeds. The scheduler calls it periodically.
func (s *Service) CheckStale(ctx context.Context) error {
	ms, err := s.store.Q().ListStaleCandidates(ctx)
	if err != nil {
		return fmt.Errorf("monitor: list the stale candidates: %w", err)
	}
	now := s.clock.Now()
	for _, m := range ms {
		since, err := staleTimerStart(m)
		if err != nil {
			return err
		}
		interval := time.Duration(m.IntervalMinutes.Int64) * time.Minute
		quiet := now.Sub(since)
		if quiet < max(minStaleAfter, staleAfterIntervals*interval) {
			continue
		}
		if err := s.store.Q().MarkStale(ctx, m.ID); err != nil {
			return fmt.Errorf("monitor %d: flag it stale: %w", m.ID, err)
		}
		s.publish(events.KindStatusChanged, m.ID)
		message := fmt.Sprintf("No check has succeeded for %d hours. The page may be down or blocking checks; open "+
			"the app.", int(quiet.Hours()))
		if err := s.notify(ctx, m, 0, notificationStale, "⚠ "+shortQuestion(m.Question), message); err != nil {
			return err
		}
	}
	return nil
}

// staleTimerStart is the later of the monitor's last success and the time it last became active.
func staleTimerStart(m db.Monitor) (time.Time, error) {
	since, err := parseTS(m.ActiveSince.String)
	if err != nil {
		return time.Time{}, fmt.Errorf("monitor %d: active_since: %w", m.ID, err)
	}
	if !m.LastSuccessAt.Valid {
		return since, nil
	}
	last, err := parseTS(m.LastSuccessAt.String)
	if err != nil {
		return time.Time{}, fmt.Errorf("monitor %d: last_success_at: %w", m.ID, err)
	}
	if last.After(since) {
		return last, nil
	}
	return since, nil
}
