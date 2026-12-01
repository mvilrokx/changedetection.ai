package monitor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"changedetection/internal/events"
)

var (
	nonBaselines = []Source{SourceRoutine, SourceRepair, SourceReexplore, SourceCrosscheckEscalation}
	baselines    = []Source{SourceStartMonitoring, SourceEditCondition}
)

func TestShouldNotifyBecomesTrue(t *testing.T) {
	tests := []struct {
		prevMet, newMet bool
		want            bool
	}{
		{prevMet: false, newMet: true, want: true},
		{prevMet: true, newMet: true, want: false},
		{prevMet: true, newMet: false, want: false},
		{prevMet: false, newMet: false, want: false},
	}
	for _, src := range nonBaselines {
		for _, tt := range tests {
			// becomes_true looks only at the condition, so a changed answer must not make it fire.
			for _, answerChanged := range []bool{false, true} {
				got := shouldNotify("becomes_true", tt.prevMet, tt.newMet, answerChanged, src)
				if got != tt.want {
					t.Errorf("shouldNotify(becomes_true, %v→%v, answerChanged=%v, %s) = %v, want %v",
						tt.prevMet, tt.newMet, answerChanged, src, got, tt.want)
				}
			}
		}
	}
}

func TestShouldNotifyAnyChange(t *testing.T) {
	for _, src := range nonBaselines {
		for _, met := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
			for _, answerChanged := range []bool{false, true} {
				got := shouldNotify("any_change", met[0], met[1], answerChanged, src)
				if got != answerChanged {
					t.Errorf("shouldNotify(any_change, %v→%v, answerChanged=%v, %s) = %v, want %v",
						met[0], met[1], answerChanged, src, got, answerChanged)
				}
			}
		}
	}
}

func TestShouldNotifyNeverForBaselines(t *testing.T) {
	for _, src := range baselines {
		for _, rule := range []string{"becomes_true", "any_change"} {
			if shouldNotify(rule, false, true, true, src) {
				t.Errorf("shouldNotify(%s, false→true, answerChanged, %s) = true, want false", rule, src)
			}
		}
	}
}

func TestApplyObservationBecomesTrueNotifies(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastAnswer: "Sold out", lastMet: false})
	c := h.insertCheck(m.ID, "routine")

	err := h.svc.ApplyObservation(context.Background(), m, Observation{
		Answer: "In stock", ConditionMet: true, AnswerChanged: boolPtr(true), Message: "The Gold Pro is back in stock.",
		CheckID: c.ID,
	}, SourceRoutine)
	if err != nil {
		t.Fatalf("ApplyObservation: %v", err)
	}

	got := h.monitor(m.ID)
	if got.LastAnswer.String != "In stock" || !got.LastConditionMet.Bool {
		t.Errorf("monitor last_answer=%q last_condition_met=%v, want \"In stock\", true",
			got.LastAnswer.String, got.LastConditionMet.Bool)
	}
	check := h.checks(m.ID)[0]
	if check.Answer.String != "In stock" || !check.ConditionMet.Valid || !check.ConditionMet.Bool {
		t.Errorf("check answer=%v condition_met=%v, want \"In stock\", true", check.Answer, check.ConditionMet)
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 {
		t.Fatalf("got %d notifications, want 1", len(ns))
	}
	n := ns[0]
	if n.Kind != "condition" || n.Status != "pending" || n.CheckID.Int64 != c.ID {
		t.Errorf(
			"notification kind=%q status=%q check_id=%v, want condition, pending, %d",
			n.Kind,
			n.Status,
			n.CheckID,
			c.ID,
		)
	}
	if n.Title != "✓ "+question {
		t.Errorf("title = %q, want %q", n.Title, "✓ "+question)
	}
	if n.Message != "The Gold Pro is back in stock." {
		t.Errorf("message = %q, want the judge's message", n.Message)
	}
	// The sender picks up pending notifications whose next attempt is due.
	if n.NextAttemptAt.String != ts(t0) || n.CreatedAt != ts(t0) {
		t.Errorf("next_attempt_at=%v created_at=%q, want both %s", n.NextAttemptAt, n.CreatedAt, ts(t0))
	}
	if kinds := h.eventKinds(); !slices.Equal(kinds, []events.Kind{events.KindNotificationChanged}) {
		t.Errorf("events = %v, want [%s]", kinds, events.KindNotificationChanged)
	}
}

func TestApplyObservationBecomesTrueOtherTransitionsDontNotify(t *testing.T) {
	for _, tt := range []struct{ prevMet, newMet bool }{{true, true}, {true, false}, {false, false}} {
		h := newHarness(t)
		m := h.createMonitor(monitorSetup{lastAnswer: "before", lastMet: tt.prevMet})

		err := h.svc.ApplyObservation(context.Background(), m, Observation{
			Answer: "after", ConditionMet: tt.newMet, AnswerChanged: boolPtr(true), Message: "msg",
		}, SourceRoutine)
		if err != nil {
			t.Fatalf("ApplyObservation(%v→%v): %v", tt.prevMet, tt.newMet, err)
		}
		if ns := h.notifications(m.ID); len(ns) != 0 {
			t.Errorf("%v→%v: got %d notifications, want 0", tt.prevMet, tt.newMet, len(ns))
		}
		got := h.monitor(m.ID)
		if got.LastAnswer.String != "after" || got.LastConditionMet.Bool != tt.newMet {
			t.Errorf("%v→%v: monitor last_answer=%q last_condition_met=%v, want \"after\", %v",
				tt.prevMet, tt.newMet, got.LastAnswer.String, got.LastConditionMet.Bool, tt.newMet)
		}
		if kinds := h.eventKinds(); len(kinds) != 0 {
			t.Errorf("%v→%v: events = %v, want none", tt.prevMet, tt.newMet, kinds)
		}
	}
}

func TestApplyObservationAnyChangeRoutineUsesJudgeVerdict(t *testing.T) {
	for _, changed := range []bool{true, false} {
		h := newHarness(t)
		m := h.createMonitor(monitorSetup{rule: "any_change", lastAnswer: "$199", lastMet: true})

		err := h.svc.ApplyObservation(context.Background(), m, Observation{
			Answer: "$179", ConditionMet: true, AnswerChanged: boolPtr(changed), Message: "Now $179.",
		}, SourceRoutine)
		if err != nil {
			t.Fatalf("ApplyObservation: %v", err)
		}
		if n := len(h.notifications(m.ID)); (n == 1) != changed || n > 1 {
			t.Errorf("AnswerChanged=%v: got %d notifications", changed, n)
		}
		if len(h.judge.differCalls) != 0 {
			t.Errorf("AnswerChanged=%v: AnswersDiffer called %d times, want 0", changed, len(h.judge.differCalls))
		}
	}
}

func TestApplyObservationAnyChangeRepairAsksAnswersDiffer(t *testing.T) {
	for _, differ := range []bool{true, false} {
		h := newHarness(t)
		h.judge.differ = differ
		m := h.createMonitor(monitorSetup{rule: "any_change", lastAnswer: "$199", lastMet: true})
		c := h.insertCheck(m.ID, "repair")

		err := h.svc.ApplyObservation(context.Background(), m, Observation{
			Answer: "$179", ConditionMet: true, CheckID: c.ID,
		}, SourceRepair)
		if err != nil {
			t.Fatalf("ApplyObservation: %v", err)
		}
		want := differCall{oldAnswer: "$199", newAnswer: "$179", question: question, monitorID: m.ID, checkID: c.ID}
		if !slices.Equal(h.judge.differCalls, []differCall{want}) {
			t.Errorf("AnswersDiffer calls = %+v, want [%+v]", h.judge.differCalls, want)
		}
		if n := len(h.notifications(m.ID)); (n == 1) != differ || n > 1 {
			t.Errorf("AnswersDiffer=%v: got %d notifications", differ, n)
		}
	}
}

func TestApplyObservationBecomesTrueDoesntAskAnswersDiffer(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastAnswer: "Sold out"})

	if err := h.svc.ApplyObservation(context.Background(), m, Observation{Answer: "In stock", ConditionMet: true},
		SourceReexplore); err != nil {
		t.Fatalf("ApplyObservation: %v", err)
	}
	if len(h.judge.differCalls) != 0 {
		t.Errorf("AnswersDiffer called %d times for a becomes_true monitor, want 0", len(h.judge.differCalls))
	}
	if n := len(h.notifications(m.ID)); n != 1 {
		t.Errorf("got %d notifications, want 1", n)
	}
}

func TestApplyObservationBaselinesNeverNotify(t *testing.T) {
	for _, src := range baselines {
		for _, rule := range []string{"becomes_true", "any_change"} {
			h := newHarness(t)
			h.judge.differ = true
			m := h.createMonitor(monitorSetup{rule: rule, lastAnswer: "Sold out", lastMet: false})

			err := h.svc.ApplyObservation(context.Background(), m, Observation{
				Answer: "In stock", ConditionMet: true, Message: "msg",
			}, src)
			if err != nil {
				t.Fatalf("%s, %s: ApplyObservation: %v", src, rule, err)
			}
			if n := len(h.notifications(m.ID)); n != 0 {
				t.Errorf("%s, %s: got %d notifications, want 0", src, rule, n)
			}
			if len(h.judge.differCalls) != 0 {
				t.Errorf("%s, %s: AnswersDiffer called, want no model call for a baseline", src, rule)
			}
			got := h.monitor(m.ID)
			if got.LastAnswer.String != "In stock" || !got.LastConditionMet.Bool {
				t.Errorf("%s, %s: baseline not stored: last_answer=%q last_condition_met=%v",
					src, rule, got.LastAnswer.String, got.LastConditionMet.Bool)
			}
		}
	}
}

func TestApplyObservationMutedStoresMutedNotification(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{muted: true})

	if err := h.svc.ApplyObservation(context.Background(), m, Observation{
		Answer: "In stock", ConditionMet: true, AnswerChanged: boolPtr(true), Message: "Back in stock.",
	}, SourceRoutine); err != nil {
		t.Fatalf("ApplyObservation: %v", err)
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 {
		t.Fatalf("got %d notifications, want 1", len(ns))
	}
	if ns[0].Status != "muted" || ns[0].NextAttemptAt.Valid {
		t.Errorf("status=%q next_attempt_at=%v, want muted with no next attempt", ns[0].Status, ns[0].NextAttemptAt)
	}
}

func TestApplyObservationMessageFallsBackToAnswerAndURL(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{})

	if err := h.svc.ApplyObservation(context.Background(), m, Observation{Answer: "In stock", ConditionMet: true},
		SourceRepair); err != nil {
		t.Fatalf("ApplyObservation: %v", err)
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 {
		t.Fatalf("got %d notifications, want 1", len(ns))
	}
	if !strings.Contains(ns[0].Message, "In stock") || !strings.Contains(ns[0].Message, startURL) {
		t.Errorf("message = %q, want the answer and %s", ns[0].Message, startURL)
	}
	// With no check, there is no check row to write and the notification belongs to no check.
	if ns[0].CheckID.Valid {
		t.Errorf("check_id = %v, want NULL", ns[0].CheckID)
	}
}

func TestApplyObservationTruncatesLongQuestionInTitle(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{})
	m.Question = strings.Repeat("Is there a free parking space near the station tonight? ", 5)

	if err := h.svc.ApplyObservation(context.Background(), m, Observation{
		Answer: "Yes", ConditionMet: true, AnswerChanged: boolPtr(true), Message: "msg",
	}, SourceRoutine); err != nil {
		t.Fatalf("ApplyObservation: %v", err)
	}
	title := h.notifications(m.ID)[0].Title
	if !strings.HasPrefix(title, "✓ Is there a free parking space") || utf8.RuneCountInString(title) > 64 {
		t.Errorf("title = %q (%d characters), want a ✓ and the start of the question, at most 64 characters",
			title, utf8.RuneCountInString(title))
	}
}

func TestApplyObservationReturnsAnswersDifferError(t *testing.T) {
	h := newHarness(t)
	h.judge.differErr = errors.New("api down")
	m := h.createMonitor(monitorSetup{rule: "any_change", lastAnswer: "$199"})

	err := h.svc.ApplyObservation(context.Background(), m, Observation{Answer: "$179"}, SourceReexplore)
	if !errors.Is(err, h.judge.differErr) {
		t.Fatalf("ApplyObservation = %v, want the AnswersDiffer error", err)
	}
	if got := h.monitor(m.ID); got.LastAnswer.String != "$199" {
		t.Errorf("last_answer = %q after a failed comparison, want it unchanged", got.LastAnswer.String)
	}
}
