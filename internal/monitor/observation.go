package monitor

import (
	"context"
	"database/sql"
	"fmt"

	"changedetection/internal/events"
	"changedetection/internal/store/db"
)

// Source is the path that produced an observation.
type Source string

const (
	SourceRoutine              Source = "routine"
	SourceRepair               Source = "repair"
	SourceReexplore            Source = "reexplore"
	SourceCrosscheckEscalation Source = "crosscheck_escalation"
	// SourceStartMonitoring and SourceEditCondition are the baselines: what the person accepted or just set up, so
	// nothing in them is news.
	SourceStartMonitoring Source = "start_monitoring"
	SourceEditCondition   Source = "edit_condition"
)

func (src Source) baseline() bool {
	return src == SourceStartMonitoring || src == SourceEditCondition
}

const (
	ruleAnyChange = "any_change"

	notificationCondition = "condition"

	maxTitleQuestionChars = 60
)

// Observation is an answer to a monitor's question, from any path that produces one.
type Observation struct {
	Answer       string
	ConditionMet bool
	// AnswerChanged is the judge's answer_changed. Only a routine check has one; for the other sources
	// ApplyObservation asks the judge to compare the answers when the rule needs it.
	AnswerChanged *bool
	// Message is the judge's notification text. When it's empty the notification is built from the answer.
	Message string
	// CheckID is the check that made the observation, or 0 when there is none.
	CheckID int64
}

// ApplyObservation records o on its check, and sends a notification if the monitor's rule fires against m's earlier
// state. It also makes o the monitor's last answer. m must be the monitor as it was before o.
func (s *Service) ApplyObservation(ctx context.Context, m db.Monitor, o Observation, src Source) error {
	q := s.store.Q()
	if o.CheckID != 0 {
		if err := q.SetCheckObservation(ctx, db.SetCheckObservationParams{
			Answer: nullString(o.Answer), ConditionMet: nullBool(o.ConditionMet), ID: o.CheckID,
		}); err != nil {
			return fmt.Errorf("monitor %d: record the observation on check %d: %w", m.ID, o.CheckID, err)
		}
	}
	changed, err := s.answerChanged(ctx, m, o, src)
	if err != nil {
		return err
	}
	notify := shouldNotify(m.NotifyRule, m.LastConditionMet.Bool, o.ConditionMet, changed, src)
	if err := q.SetMonitorObservation(ctx, db.SetMonitorObservationParams{
		LastAnswer: nullString(o.Answer), LastConditionMet: nullBool(o.ConditionMet), ID: m.ID,
	}); err != nil {
		return fmt.Errorf("monitor %d: store the last answer: %w", m.ID, err)
	}
	if !notify {
		return nil
	}
	message := o.Message
	if message == "" {
		message = o.Answer + " — " + m.StartUrl
	}
	return s.notify(ctx, m, o.CheckID, notificationCondition, "✓ "+shortQuestion(m.Question), message)
}

// answerChanged reports whether o's answer means something new. Only the any_change rule uses it, so only then does
// it cost a model call.
func (s *Service) answerChanged(ctx context.Context, m db.Monitor, o Observation, src Source) (bool, error) {
	switch {
	case m.NotifyRule != ruleAnyChange || src.baseline():
		return false, nil
	case src == SourceRoutine:
		return *o.AnswerChanged, nil
	}
	differ, err := s.judge.AnswersDiffer(ctx, m.LastAnswer.String, o.Answer, m.Question, m.ID, o.CheckID)
	if err != nil {
		return false, fmt.Errorf("monitor %d: compare the answers: %w", m.ID, err)
	}
	return differ, nil
}

// shouldNotify is the notification rule. becomes_true fires when the condition goes from false to true, any_change
// when the answer means something new.
func shouldNotify(rule string, prevMet, newMet, answerChanged bool, src Source) bool {
	if src.baseline() {
		return false
	}
	if rule == ruleAnyChange {
		return answerChanged
	}
	return !prevMet && newMet
}

// notify stores a notification for m, for the sender to deliver unless m is muted.
func (s *Service) notify(ctx context.Context, m db.Monitor, checkID int64, kind, title, message string) error {
	now := s.clock.Now()
	status, nextAttempt := "pending", nullString(ts(now))
	if m.Muted {
		status, nextAttempt = "muted", sql.NullString{}
	}
	if _, err := s.store.Q().InsertNotification(ctx, db.InsertNotificationParams{
		MonitorID:     optionalID(m.ID),
		CheckID:       optionalID(checkID),
		Kind:          kind,
		Title:         title,
		Message:       message,
		Status:        status,
		NextAttemptAt: nextAttempt,
		CreatedAt:     ts(now),
	}); err != nil {
		return fmt.Errorf("monitor %d: store a %s notification: %w", m.ID, kind, err)
	}
	s.publish(events.KindNotificationChanged, m.ID)
	return nil
}

// shortQuestion fits a question into a notification title.
func shortQuestion(q string) string {
	n := 0
	for i := range q {
		if n == maxTitleQuestionChars {
			return q[:i] + "…"
		}
		n++
	}
	return q
}
