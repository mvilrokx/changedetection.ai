package monitor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
	"changedetection/internal/store/db"
)

const (
	outcomeUnchanged      = "unchanged"
	outcomeChanged        = "changed"
	outcomeRecipeFailure  = "recipe_failure"
	outcomeTransientError = "transient_error"

	notificationBudgetExhaustedChange = "budget_exhausted_change"

	repairAfterFailures = 2
)

// RunRoutineCheck runs the monitor's current recipe and records the outcome on a new routine check. Only a changed
// extract that a second run confirms goes to the judge. Whatever happens, the check is finished and the next one is
// scheduled; an error means something other than the page went wrong, and the check then ends as a transient error.
func (s *Service) RunRoutineCheck(ctx context.Context, monitorID int64) error {
	q := s.store.Q()
	m, err := q.GetMonitor(ctx, monitorID)
	if err != nil {
		return fmt.Errorf("monitor %d: routine check: %w", monitorID, err)
	}
	recipe, err := q.GetCurrentRecipe(ctx, monitorID)
	if err != nil {
		return fmt.Errorf("monitor %d: routine check: get the current recipe: %w", monitorID, err)
	}
	check, err := q.InsertCheck(
		ctx,
		db.InsertCheckParams{MonitorID: m.ID, Kind: "routine", StartedAt: ts(s.clock.Now())},
	)
	if err != nil {
		return fmt.Errorf("monitor %d: routine check: start it: %w", monitorID, err)
	}
	s.publish(events.KindCheckStarted, m.ID)

	outcome, reason, err := s.routineCheck(
		ctx,
		m,
		browser.Recipe{URL: recipe.Url, ExtractJS: recipe.ExtractJs},
		check.ID,
	)
	if err != nil {
		err = fmt.Errorf("routine check %d: %w", check.ID, err)
		outcome, reason = outcomeTransientError, err.Error()
	}
	// A cancelled ctx must not leave the check open or the monitor unscheduled.
	return errors.Join(err, s.finishRoutineCheck(context.WithoutCancel(ctx), m, check.ID, outcome, reason))
}

// routineCheck returns the check's outcome and, for any outcome but a judged change or no change, the reason.
func (s *Service) routineCheck(
	ctx context.Context,
	m db.Monitor,
	r browser.Recipe,
	checkID int64,
) (string, string, error) {
	site := policy.Site{Domain: m.Site}
	first := s.runner.RunRecipe(ctx, site, r)
	switch first.Kind {
	case browser.OK:
	case browser.Transient:
		return outcomeTransientError, first.Err, nil
	case browser.RecipeFailure:
		return s.recipeFailure(ctx, m, first.Err)
	}
	extract := strings.TrimSpace(first.Extract)
	if extract == m.LastExtract.String {
		return outcomeUnchanged, "", s.recordSuccess(ctx, m.ID)
	}

	// A page that is still rendering or that rotates its content would otherwise cost a judge call, and maybe a false
	// notification, on every check.
	second := s.runner.RunRecipe(ctx, site, r)
	if second.Kind != browser.OK {
		return outcomeTransientError, "page still loading or flapping: the second run failed: " + second.Err, nil
	}
	if strings.TrimSpace(second.Extract) != extract {
		return outcomeTransientError, "page still loading or flapping", nil
	}

	verdict, err := s.judge.JudgeChange(ctx, judge.ChangeInput{
		Question:       m.Question,
		Condition:      m.Condition.String,
		PreviousAnswer: m.LastAnswer.String,
		Extract:        extract,
		MonitorID:      m.ID,
		CheckID:        checkID,
	})
	if errors.Is(err, spend.ErrBudgetExhausted) {
		return s.unjudgedChange(ctx, m, extract, checkID)
	}
	if err != nil {
		return "", "", err
	}
	if !verdict.ExtractAnswersQuestion {
		// The extract is page text, so it stays out of the reason, which reaches a repair's prompt.
		return s.recipeFailure(ctx, m, "the judge says the extract doesn't answer the question")
	}
	if err := s.ApplyObservation(ctx, m, Observation{
		Answer:        verdict.Answer,
		ConditionMet:  verdict.ConditionMet,
		AnswerChanged: &verdict.AnswerChanged,
		Message:       verdict.Message,
		CheckID:       checkID,
	}, SourceRoutine); err != nil {
		return "", "", err
	}
	if err := s.store.Q().
		SetLastExtract(ctx, db.SetLastExtractParams{LastExtract: nullString(extract), ID: m.ID}); err != nil {
		return "", "", fmt.Errorf("store the extract: %w", err)
	}
	return outcomeChanged, "", s.recordSuccess(ctx, m.ID)
}

// recipeFailure counts a recipe failure and queues a repair once they repeat. A paused monitor, checked with Check
// now, keeps counting, but its repair waits until it is resumed. It returns the check's outcome and reason.
func (s *Service) recipeFailure(ctx context.Context, m db.Monitor, reason string) (string, string, error) {
	failures, err := s.store.Q().CountRecipeFailure(ctx, m.ID)
	if err != nil {
		return "", "", fmt.Errorf("count the recipe failure: %w", err)
	}
	if failures >= repairAfterFailures && m.Status != statusPaused {
		s.queue.Enqueue(ExplorationJob{MonitorID: m.ID, Kind: JobRepair, Priority: PriorityRepair, Reason: reason})
	}
	return outcomeRecipeFailure, reason, nil
}

// unjudgedChange handles a confirmed change that the budget can't pay to judge. last_extract keeps the old extract, so
// the change is judged once the budget allows it, and the extract's hash makes sure each distinct change is announced
// only once meanwhile. It returns the check's outcome and reason.
func (s *Service) unjudgedChange(
	ctx context.Context,
	m db.Monitor,
	extract string,
	checkID int64,
) (string, string, error) {
	sum := sha256.Sum256([]byte(extract))
	hash := hex.EncodeToString(sum[:])
	if hash != m.LastUnjudgedExtractHash.String {
		message := fmt.Sprintf(
			"Something changed on %s, but the AI budget is used up; open the app.",
			shortQuestion(m.Question),
		)
		if err := s.notify(
			ctx,
			m,
			checkID,
			notificationBudgetExhaustedChange,
			"AI budget used up",
			message,
		); err != nil {
			return "", "", err
		}
		if err := s.store.Q().SetUnjudgedExtractHash(ctx, db.SetUnjudgedExtractHashParams{
			LastUnjudgedExtractHash: nullString(hash), ID: m.ID,
		}); err != nil {
			return "", "", fmt.Errorf("store the unjudged extract's hash: %w", err)
		}
	}
	// The check itself worked; only the judging is put off.
	return outcomeChanged, "not judged: budget used up", s.recordSuccess(ctx, m.ID)
}

func (s *Service) recordSuccess(ctx context.Context, monitorID int64) error {
	if err := s.store.Q().RecordCheckSuccess(ctx, db.RecordCheckSuccessParams{
		LastSuccessAt: nullString(ts(s.clock.Now())), ID: monitorID,
	}); err != nil {
		return fmt.Errorf("record the success: %w", err)
	}
	return nil
}

func (s *Service) finishRoutineCheck(ctx context.Context, m db.Monitor, checkID int64, outcome, reason string) error {
	q := s.store.Q()
	now := s.clock.Now()
	if err := q.FinishCheckOutcome(ctx, db.FinishCheckOutcomeParams{
		FinishedAt: nullString(ts(now)),
		Outcome:    nullString(outcome),
		Error:      sql.NullString{String: reason, Valid: reason != ""},
		ID:         checkID,
	}); err != nil {
		return fmt.Errorf("monitor %d: finish routine check %d: %w", m.ID, checkID, err)
	}
	interval := time.Duration(m.IntervalMinutes.Int64) * time.Minute
	// Also clears a Check now request, which this check answered.
	if err := q.ScheduleAfterRoutineCheck(ctx, db.ScheduleAfterRoutineCheckParams{
		NextCheckAt: nullString(ts(now.Add(interval + s.jitter(interval)))), ID: m.ID,
	}); err != nil {
		return fmt.Errorf("monitor %d: schedule the next check: %w", m.ID, err)
	}
	s.publish(events.KindCheckFinished, m.ID)
	return nil
}
