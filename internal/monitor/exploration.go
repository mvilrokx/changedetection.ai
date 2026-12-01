package monitor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/policy"
	"changedetection/internal/store/db"
)

// JobKind is what an exploration job is for.
type JobKind string

const (
	// JobExplore answers a new monitor's question, for the person to confirm.
	JobExplore JobKind = "explore"
	// JobRepair looks for a new recipe after the current one failed twice in a row.
	JobRepair JobKind = "repair"
	// JobReexplore answers the question again from scratch, at the user's request.
	JobReexplore JobKind = "reexplore"
	// JobCrosscheckEscalation answers the question again from scratch after the weekly cross-check disagreed with the
	// last check.
	JobCrosscheckEscalation JobKind = "crosscheck_escalation"
)

// Job priorities. The scheduler runs a lower number first.
const (
	PriorityUser                 = 1
	PriorityRepair               = 2
	PriorityCrosscheckEscalation = 3
)

// ExplorationJob is one entry in the scheduler's exploration queue.
type ExplorationJob struct {
	MonitorID int64
	Kind      JobKind
	Priority  int
	// Reason is why the job was queued. A repair gives it to Claude as the reason the recipe failed.
	Reason string
}

const (
	outcomeSucceeded = "succeeded"
	outcomeFailed    = "failed"

	notificationBroken = "broken"

	brokenAfterRepairFailures = 2
	// More than maxRepairsInWindow repairs within repairWindow make a monitor broken, so that a flapping site can't
	// burn the budget.
	maxRepairsInWindow = 3
	repairWindow       = 7 * 24 * time.Hour

	escalationNote = "triggered by cross-check"
)

// RunExploration runs one job from the exploration queue on a check of its own, which it always finishes. An
// exploration that ends without an answer is recorded on the check, not returned. An error means something else went
// wrong, and the check then ends as failed with it.
func (s *Service) RunExploration(ctx context.Context, job ExplorationJob) error {
	// A job cancelled before it got here, such as while it waited for the browser, still starts its check. That way,
	// the explorer ends it as cancelled, instead of the monitor staying in exploring.
	setupCtx := context.WithoutCancel(ctx)
	m, err := s.store.Q().GetMonitor(setupCtx, job.MonitorID)
	if err != nil {
		return fmt.Errorf("monitor %d: %s: %w", job.MonitorID, job.Kind, err)
	}
	// The store has no check kind for an escalation: it is a re-explore that the cross-check asked for.
	checkKind := "reexplore"
	switch job.Kind {
	case JobExplore:
		if m.Status != statusExploring {
			return fmt.Errorf("monitor %d: explore: the monitor is %s, not exploring", m.ID, m.Status)
		}
		checkKind = "exploration"
	case JobRepair:
		// Paused, or otherwise out of active, since the repair was queued. The monitor keeps its failure count, so
		// resuming it queues the repair again.
		if m.Status != statusActive {
			return nil
		}
		if refused, refuseErr := s.refuseRepair(setupCtx, m); refuseErr != nil || refused {
			return refuseErr
		}
		checkKind = "repair"
	case JobReexplore, JobCrosscheckEscalation:
	default:
		return fmt.Errorf("monitor %d: unknown exploration job kind %q", m.ID, job.Kind)
	}

	checkID, err := s.startCheck(setupCtx, m.ID, checkKind)
	if err != nil {
		return err
	}
	var outcome, reason string
	switch job.Kind {
	case JobExplore:
		outcome, reason, err = s.firstExploration(ctx, m, checkID)
	case JobRepair:
		outcome, reason, err = s.repair(ctx, m, checkID, job.Reason)
	case JobReexplore:
		outcome, reason, err = s.reexplore(ctx, m, checkID)
	case JobCrosscheckEscalation:
		outcome, reason, err = s.escalate(ctx, m, checkID)
	}
	if err != nil {
		err = fmt.Errorf("%s check %d: %w", checkKind, checkID, err)
		outcome, reason = outcomeFailed, err.Error()
	}
	if job.Kind == JobCrosscheckEscalation {
		reason = escalationNote + ": " + reason
	}
	// A cancelled ctx, such as a cancelled exploration's, must not leave the check open or the monitor exploring.
	ctx = context.WithoutCancel(ctx)
	if job.Kind == JobExplore && outcome == outcomeFailed {
		err = errors.Join(err, s.setStatus(ctx, m.ID, statusExplorationFailed))
	}
	return errors.Join(err, s.finishCheck(ctx, m.ID, checkID, outcome, reason))
}

// firstExploration answers a new monitor's question. An answer is a proposal: it waits, with its recipe, condition and
// interval, for the person to confirm it. So it isn't applied as an observation and sends no notification.
// RunExploration marks a failed one. It returns the check's outcome and reason.
func (s *Service) firstExploration(ctx context.Context, m db.Monitor, checkID int64) (string, string, error) {
	res, answered, err := s.explore(ctx, freshRequest(agent.KindExploration, m, checkID))
	if err != nil {
		return "", "", err
	}
	if !answered {
		return outcomeFailed, res.Failure, nil
	}
	if err := s.adoptRecipe(ctx, m, checkID, res); err != nil {
		return "", "", err
	}
	q := s.store.Q()
	if err := q.SetCheckObservation(ctx, db.SetCheckObservationParams{
		Answer: nullString(res.Answer), ConditionMet: nullBool(res.ConditionMet), ID: checkID,
	}); err != nil {
		return "", "", fmt.Errorf("record the answer: %w", err)
	}
	if err := q.RecordProposal(ctx, db.RecordProposalParams{
		Condition:        nullString(res.Condition),
		IntervalMinutes:  sql.NullInt64{Int64: int64(res.IntervalMinutes), Valid: true},
		IntervalReason:   nullString(res.IntervalReason),
		LastExtract:      nullString(strings.TrimSpace(res.Extract)),
		LastAnswer:       nullString(res.Answer),
		LastConditionMet: nullBool(res.ConditionMet),
		ID:               m.ID,
	}); err != nil {
		return "", "", fmt.Errorf("record the proposal: %w", err)
	}
	s.publish(events.KindStatusChanged, m.ID)
	return outcomeSucceeded, "", nil
}

// refuseRepair makes m broken instead of giving it one repair too many within the window. Only repairs that ran are
// checks, so the count is of real repairs.
func (s *Service) refuseRepair(ctx context.Context, m db.Monitor) (bool, error) {
	recent, err := s.store.Q().CountChecksSince(ctx, db.CountChecksSinceParams{
		MonitorID: m.ID, Kind: "repair", Since: ts(s.clock.Now().Add(-repairWindow)),
	})
	if err != nil {
		return false, fmt.Errorf("monitor %d: count the recent repairs: %w", m.ID, err)
	}
	if recent < maxRepairsInWindow {
		return false, nil
	}
	message := fmt.Sprintf("Its page needed more than %d repairs in 7 days, so repairs stopped to save the AI budget. "+
		"Re-explore it or delete it in the app.", maxRepairsInWindow)
	return true, s.markBroken(ctx, m, 0, message)
}

// repair looks for a new recipe after the current one failed with failureReason. It returns the check's outcome and
// reason.
func (s *Service) repair(
	ctx context.Context,
	m db.Monitor,
	checkID int64,
	failureReason string,
) (string, string, error) {
	recipe, err := s.store.Q().GetCurrentRecipe(ctx, m.ID)
	if err != nil {
		return "", "", fmt.Errorf("get the current recipe: %w", err)
	}
	if err = s.setStatus(ctx, m.ID, statusRepairing); err != nil {
		return "", "", err
	}
	res, answered, err := s.explore(ctx, agent.ExploreRequest{
		Kind:          agent.KindRepair,
		Question:      m.Question,
		StartURL:      recipe.Url,
		Site:          policy.Site{Domain: m.Site},
		PrevRecipe:    &browser.Recipe{URL: recipe.Url, ExtractJS: recipe.ExtractJs},
		PrevAnswer:    m.LastAnswer.String,
		FailureReason: failureReason,
		MonitorID:     m.ID,
		CheckID:       checkID,
	})
	if err != nil {
		// Not the page's doing, such as the API being down, so it doesn't count toward broken.
		return "", "", errors.Join(err, s.settleStatus(ctx, m.ID, statusActive))
	}
	if !answered {
		return outcomeFailed, res.Failure, s.repairFailed(ctx, m, checkID)
	}
	if err := s.adoptRecipe(ctx, m, checkID, res); err != nil {
		return "", "", err
	}
	if err := s.settleStatus(ctx, m.ID, statusActive); err != nil {
		return "", "", err
	}
	if err := s.applyExploration(ctx, m, checkID, res, SourceRepair); err != nil {
		return "", "", err
	}
	return outcomeSucceeded, "", nil
}

// repairFailed counts a failed repair. The second in a row makes the monitor broken. Otherwise it goes back to active
// with its old recipe, and its next recipe failure queues another repair.
func (s *Service) repairFailed(ctx context.Context, m db.Monitor, checkID int64) error {
	failures, err := s.store.Q().CountRepairFailure(ctx, m.ID)
	if err != nil {
		return fmt.Errorf("count the failed repair: %w", err)
	}
	if failures >= brokenAfterRepairFailures {
		message := fmt.Sprintf("Its recipe stopped working and %d repairs in a row failed. Re-explore it or delete it "+
			"in the app.", failures)
		return s.markBroken(ctx, m, checkID, message)
	}
	return s.settleStatus(ctx, m.ID, statusActive)
}

func (s *Service) markBroken(ctx context.Context, m db.Monitor, checkID int64, message string) error {
	if err := s.settleStatus(ctx, m.ID, statusBroken); err != nil {
		return err
	}
	return s.notify(ctx, m, checkID, notificationBroken, "✗ "+shortQuestion(m.Question), message)
}

// reexplore keeps the monitor's status and recipe until the exploration answers. Then a broken monitor becomes
// active, and a paused one resumes as active, whatever it was before the pause. It returns the check's outcome and
// reason.
func (s *Service) reexplore(ctx context.Context, m db.Monitor, checkID int64) (string, string, error) {
	res, answered, err := s.explore(ctx, freshRequest(agent.KindReexplore, m, checkID))
	if err != nil {
		return "", "", err
	}
	if !answered {
		return outcomeFailed, res.Failure, nil
	}
	if err := s.adoptRecipe(ctx, m, checkID, res); err != nil {
		return "", "", err
	}
	if m.Status != statusActive {
		if err := s.settleStatus(ctx, m.ID, statusActive); err != nil {
			return "", "", err
		}
	}
	if err := s.applyExploration(ctx, m, checkID, res, SourceReexplore); err != nil {
		return "", "", err
	}
	return outcomeSucceeded, "", nil
}

// escalate settles a disagreement between the weekly cross-check and the last check. Only an exploration that
// confirms the disagreement replaces the recipe; one that agrees with the last check is recorded and changes nothing.
// It returns the check's outcome and reason.
func (s *Service) escalate(ctx context.Context, m db.Monitor, checkID int64) (string, string, error) {
	res, answered, err := s.explore(ctx, freshRequest(agent.KindCrosscheck, m, checkID))
	if err != nil {
		return "", "", err
	}
	if !answered {
		return outcomeFailed, res.Failure, nil
	}
	if res.ConditionMet == m.LastConditionMet.Bool {
		if err := s.store.Q().SetCheckObservation(ctx, db.SetCheckObservationParams{
			Answer: nullString(res.Answer), ConditionMet: nullBool(res.ConditionMet), ID: checkID,
		}); err != nil {
			return "", "", fmt.Errorf("record the answer: %w", err)
		}
		return outcomeSucceeded, "the exploration agreed with the last check, so the recipe was kept", nil
	}
	if err := s.adoptRecipe(ctx, m, checkID, res); err != nil {
		return "", "", err
	}
	if err := s.applyExploration(ctx, m, checkID, res, SourceCrosscheckEscalation); err != nil {
		return "", "", err
	}
	return outcomeSucceeded, "the exploration confirmed the disagreement, so its recipe replaced the old one", nil
}

func freshRequest(kind agent.Kind, m db.Monitor, checkID int64) agent.ExploreRequest {
	return agent.ExploreRequest{
		Kind: kind, Question: m.Question, StartURL: m.StartUrl, Site: policy.Site{Domain: m.Site},
		MonitorID: m.ID, CheckID: checkID,
	}
}

// explore runs req and records an answered exploration's screenshot on its check. It returns the result and whether
// the exploration answered. One that ended without an answer isn't an error: the result's Failure says why.
func (s *Service) explore(ctx context.Context, req agent.ExploreRequest) (agent.ExploreResult, bool, error) {
	res, err := s.explorer.Explore(ctx, req)
	if errors.Is(err, agent.ErrExplorationFailed) {
		return res, false, nil
	}
	if err != nil {
		return res, false, err
	}
	if err := s.store.Q().SetCheckScreenshot(ctx, db.SetCheckScreenshotParams{
		ScreenshotPath: nullString(res.ScreenshotPath), ID: req.CheckID,
	}); err != nil {
		return res, false, fmt.Errorf("record the screenshot: %w", err)
	}
	return res, true, nil
}

// adoptRecipe makes res's recipe m's current one. The old recipe, if there is one, is kept, retired.
func (s *Service) adoptRecipe(ctx context.Context, m db.Monitor, checkID int64, res agent.ExploreResult) error {
	q := s.store.Q()
	now := ts(s.clock.Now())
	r, err := q.CreateRecipe(ctx, db.CreateRecipeParams{
		MonitorID: m.ID, Url: res.Recipe.URL, ExtractJs: res.Recipe.ExtractJS, CreatedByCheckID: optionalID(checkID),
		CreatedAt: now,
	})
	if err != nil {
		return fmt.Errorf("store the new recipe: %w", err)
	}
	if m.CurrentRecipeID.Valid {
		if err := q.RetireRecipe(
			ctx,
			db.RetireRecipeParams{RetiredAt: nullString(now), ID: m.CurrentRecipeID.Int64},
		); err != nil {
			return fmt.Errorf("retire recipe %d: %w", m.CurrentRecipeID.Int64, err)
		}
	}
	if err := q.SetMonitorRecipe(
		ctx,
		db.SetMonitorRecipeParams{CurrentRecipeID: optionalID(r.ID), ID: m.ID},
	); err != nil {
		return fmt.Errorf("make recipe %d current: %w", r.ID, err)
	}
	return nil
}

// applyExploration applies an answered exploration's observation, then makes the new recipe's extract the one routine
// checks compare with. In that order, so that if applying fails, the next routine check sees a changed extract and
// judges it.
func (s *Service) applyExploration(
	ctx context.Context,
	m db.Monitor,
	checkID int64,
	res agent.ExploreResult,
	src Source,
) error {
	if err := s.ApplyObservation(ctx, m, Observation{
		Answer: res.Answer, ConditionMet: res.ConditionMet, CheckID: checkID,
	}, src); err != nil {
		return err
	}
	if err := s.store.Q().RecordExplorationSuccess(ctx, db.RecordExplorationSuccessParams{
		LastExtract:   nullString(strings.TrimSpace(res.Extract)),
		LastSuccessAt: nullString(ts(s.clock.Now())),
		ID:            m.ID,
	}); err != nil {
		return fmt.Errorf("record the new recipe's extract: %w", err)
	}
	return nil
}
