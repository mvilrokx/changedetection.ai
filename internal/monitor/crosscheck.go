package monitor

import (
	"context"
	"errors"
	"fmt"

	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
	"changedetection/internal/store/db"
)

// RunCrossCheck is the weekly cross-check, which costs one Haiku call instead of an Opus exploration. The judge reads
// the start page's visible text, and if its verdict disagrees with the last check, an escalation is queued to settle
// it. The check is always finished. An error means something other than the page or the budget went wrong, and the
// check then ends as failed with it.
func (s *Service) RunCrossCheck(ctx context.Context, monitorID int64) error {
	m, err := s.store.Q().GetMonitor(ctx, monitorID)
	if err != nil {
		return fmt.Errorf("monitor %d: cross-check: %w", monitorID, err)
	}
	checkID, err := s.startCheck(ctx, m.ID, "crosscheck")
	if err != nil {
		return err
	}
	outcome, reason, err := s.crossCheck(ctx, m, checkID)
	if err != nil {
		err = fmt.Errorf("cross-check %d: %w", checkID, err)
		outcome, reason = outcomeFailed, err.Error()
	}
	// A cancelled ctx must not leave the check open. last_crosscheck_at moves even when the check failed. This way, a
	// page that can't be read, or a used-up budget, is tried again next week, not on every scheduler tick.
	ctx = context.WithoutCancel(ctx)
	if serr := s.store.Q().SetLastCrosscheckAt(ctx, db.SetLastCrosscheckAtParams{
		LastCrosscheckAt: nullString(ts(s.clock.Now())), ID: m.ID,
	}); serr != nil {
		err = errors.Join(err, fmt.Errorf("monitor %d: record the cross-check's time: %w", m.ID, serr))
	}
	return errors.Join(err, s.finishCheck(ctx, m.ID, checkID, outcome, reason))
}

// crossCheck returns the check's outcome and the reason. A page that can't be read or a used-up budget is a failed
// outcome, not an error.
func (s *Service) crossCheck(ctx context.Context, m db.Monitor, checkID int64) (string, string, error) {
	text, err := s.runner.PageText(ctx, policy.Site{Domain: m.Site}, m.StartUrl)
	if err != nil {
		return outcomeFailed, fmt.Sprintf("couldn't read the page: %v", err), nil
	}
	met, answer, err := s.judge.ConditionMet(ctx, judge.ConditionInput{
		Question: m.Question, Condition: m.Condition.String, PageText: text, MonitorID: m.ID, CheckID: checkID,
	})
	if errors.Is(err, spend.ErrBudgetExhausted) {
		return outcomeFailed, "not judged: budget used up", nil
	}
	if err != nil {
		return "", "", err
	}
	if err := s.store.Q().SetCheckObservation(ctx, db.SetCheckObservationParams{
		Answer: nullString(answer), ConditionMet: nullBool(met), ID: checkID,
	}); err != nil {
		return "", "", fmt.Errorf("record the verdict: %w", err)
	}
	if met == m.LastConditionMet.Bool {
		return outcomeSucceeded, "cross-check OK", nil
	}
	s.queue.Enqueue(ExplorationJob{
		MonitorID: m.ID,
		Kind:      JobCrosscheckEscalation,
		Priority:  PriorityCrosscheckEscalation,
		Reason: fmt.Sprintf(
			"the weekly cross-check found condition_met %t, the last check %t",
			met,
			m.LastConditionMet.Bool,
		),
	})
	return outcomeSucceeded, "disagreed, escalated", nil
}
