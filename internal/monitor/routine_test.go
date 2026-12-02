package monitor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
	"changedetection/internal/store/db"
)

func ok(extract string) browser.RecipeOutcome {
	return browser.RecipeOutcome{Kind: browser.OK, Extract: extract}
}

// 10 minutes plus testJitter's 5%.
var wantNextCheckAt = ts(t0.Add(10*time.Minute + 30*time.Second))

// routineCheck runs a routine check that must succeed, and returns the finished check row.
func (h *harness) routineCheck(m db.Monitor) db.Check {
	h.t.Helper()
	if err := h.svc.RunRoutineCheck(context.Background(), m.ID); err != nil {
		h.t.Fatalf("RunRoutineCheck: %v", err)
	}
	return h.lastCheck(m.ID)
}

// lastCheck is the monitor's latest check, which must be a finished routine check.
func (h *harness) lastCheck(monitorID int64) db.Check {
	h.t.Helper()
	cs := h.checks(monitorID)
	if len(cs) == 0 {
		h.t.Fatal("no check row")
	}
	c := cs[0]
	if c.Kind != "routine" || c.StartedAt != ts(t0) || c.FinishedAt.String != ts(t0) || !c.Outcome.Valid {
		h.t.Errorf(
			"check kind=%q started_at=%q finished_at=%v outcome=%v, want a routine check started and finished at %s",
			c.Kind,
			c.StartedAt,
			c.FinishedAt,
			c.Outcome,
			ts(t0),
		)
	}
	return c
}

// wantScheduled checks what every routine check must leave behind. These are the next check time from the injected
// jitter, and the started and finished events around whatever else was published.
func (h *harness) wantScheduled(m db.Monitor) {
	h.t.Helper()
	if got := h.monitor(m.ID).NextCheckAt.String; got != wantNextCheckAt {
		h.t.Errorf("next_check_at = %q, want %q", got, wantNextCheckAt)
	}
	if !slices.Contains(h.jittered, 10*time.Minute) {
		h.t.Errorf("jitter called with %v, want the 10-minute interval", h.jittered)
	}
	kinds := h.eventKinds()
	if len(kinds) < 2 || kinds[0] != events.KindCheckStarted || kinds[len(kinds)-1] != events.KindCheckFinished {
		h.t.Errorf("events = %v, want check_started first and check_finished last", kinds)
	}
}

func TestRoutineCheckUnchanged(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "Sold out", failures: 1})
	h.runner.outcomes = []browser.RecipeOutcome{ok("  Sold out\n")}

	c := h.routineCheck(m)

	if c.Outcome.String != "unchanged" || c.Error.Valid {
		t.Errorf("outcome=%v error=%v, want unchanged with no error", c.Outcome, c.Error)
	}
	if len(h.judge.changeCalls) != 0 {
		t.Errorf("JudgeChange called %d times, want 0", len(h.judge.changeCalls))
	}
	got := h.monitor(m.ID)
	if got.ConsecutiveFailures != 0 || got.LastSuccessAt.String != ts(t0) {
		t.Errorf("consecutive_failures=%d last_success_at=%v, want 0, %s",
			got.ConsecutiveFailures, got.LastSuccessAt, ts(t0))
	}
	wantSite := []policy.Site{{Domain: "firewalla.com"}}
	wantRecipe := []browser.Recipe{{URL: recipeURL, ExtractJS: recipeJS}}
	if !slices.Equal(h.runner.sites, wantSite) || !slices.Equal(h.runner.recipes, wantRecipe) {
		t.Errorf(
			"RunRecipe got sites %v and recipes %v, want %v and %v",
			h.runner.sites,
			h.runner.recipes,
			wantSite,
			wantRecipe,
		)
	}
	h.wantScheduled(m)
}

func TestRoutineCheckChangedButSecondRunDiffers(t *testing.T) {
	for name, second := range map[string]browser.RecipeOutcome{
		"another extract": ok("In stock: 2"),
		"a failed run":    {Kind: browser.Transient, Err: "HTTP 503"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(monitorSetup{lastExtract: "Sold out", failures: 1})
			h.runner.outcomes = []browser.RecipeOutcome{ok("In stock: 1"), second}

			c := h.routineCheck(m)

			if c.Outcome.String != "transient_error" ||
				!strings.Contains(c.Error.String, "page still loading or flapping") {
				t.Errorf(
					"outcome=%v error=%v, want transient_error, page still loading or flapping",
					c.Outcome,
					c.Error,
				)
			}
			if len(h.judge.changeCalls) != 0 {
				t.Errorf("JudgeChange called %d times, want 0", len(h.judge.changeCalls))
			}
			got := h.monitor(m.ID)
			if got.ConsecutiveFailures != 1 || got.LastExtract.String != "Sold out" || got.LastSuccessAt.Valid {
				t.Errorf("consecutive_failures=%d last_extract=%q last_success_at=%v, want 1, \"Sold out\", NULL",
					got.ConsecutiveFailures, got.LastExtract.String, got.LastSuccessAt)
			}
			h.wantScheduled(m)
		})
	}
}

func TestRoutineCheckChangedAndConfirmedIsJudgedAndApplied(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{
		lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 1, unjudgedHash: "old-hash",
	})
	h.runner.outcomes = []browser.RecipeOutcome{ok("In stock "), ok(" In stock")}
	h.judge.verdict = judge.ChangeVerdict{
		ConditionMet: true, Answer: "It is in stock.", AnswerChanged: true, Message: "The Gold Pro is back in stock.",
		ExtractAnswersQuestion: true,
	}

	c := h.routineCheck(m)

	want := judge.ChangeInput{
		Question: question, Condition: "it is in stock", PreviousAnswer: "It is sold out.", Extract: "In stock",
		MonitorID: m.ID, CheckID: c.ID,
	}
	if !slices.Equal(h.judge.changeCalls, []judge.ChangeInput{want}) {
		t.Errorf("JudgeChange calls = %+v, want [%+v]", h.judge.changeCalls, want)
	}
	if c.Outcome.String != "changed" || c.Error.Valid || c.Answer.String != "It is in stock." || !c.ConditionMet.Bool {
		t.Errorf(
			"check outcome=%v error=%v answer=%v condition_met=%v, want changed, no error, the judge's answer, true",
			c.Outcome,
			c.Error,
			c.Answer,
			c.ConditionMet,
		)
	}
	got := h.monitor(m.ID)
	if got.LastExtract.String != "In stock" || got.LastAnswer.String != "It is in stock." ||
		!got.LastConditionMet.Bool {
		t.Errorf("monitor last_extract=%q last_answer=%q last_condition_met=%v, want the new extract and verdict",
			got.LastExtract.String, got.LastAnswer.String, got.LastConditionMet.Bool)
	}
	if got.LastUnjudgedExtractHash.Valid || got.ConsecutiveFailures != 0 || got.LastSuccessAt.String != ts(t0) {
		t.Errorf("last_unjudged_extract_hash=%v consecutive_failures=%d last_success_at=%v, want NULL, 0, %s",
			got.LastUnjudgedExtractHash, got.ConsecutiveFailures, got.LastSuccessAt, ts(t0))
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 || ns[0].Kind != "condition" || ns[0].Message != "The Gold Pro is back in stock." {
		t.Errorf("notifications = %+v, want one condition notification with the judge's message", ns)
	}
	h.wantScheduled(m)
}

func TestRoutineCheckExtractNotAnsweringIsRecipeFailure(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.runner.outcomes = []browser.RecipeOutcome{ok("Please sign in"), ok("Please sign in")}
	h.judge.verdict = judge.ChangeVerdict{ConditionMet: true, Answer: "?", AnswerChanged: true, Message: "msg"}

	c := h.routineCheck(m)

	if c.Outcome.String != "recipe_failure" || !strings.Contains(c.Error.String, "doesn't answer the question") {
		t.Errorf(
			"outcome=%v error=%v, want recipe_failure saying the extract doesn't answer the question",
			c.Outcome,
			c.Error,
		)
	}
	got := h.monitor(m.ID)
	if got.LastExtract.String != "Sold out" || got.LastAnswer.String != "It is sold out." ||
		got.ConsecutiveFailures != 1 {
		t.Errorf("last_extract=%q last_answer=%q consecutive_failures=%d, want \"Sold out\", unchanged answer, 1",
			got.LastExtract.String, got.LastAnswer.String, got.ConsecutiveFailures)
	}
	if ns := h.notifications(m.ID); len(ns) != 0 {
		t.Errorf("got %d notifications, want 0", len(ns))
	}
	if len(h.queue.jobs) != 0 {
		t.Errorf("jobs queued after one failure: %v", h.queue.jobs)
	}
	h.wantScheduled(m)
}

func TestRoutineCheckTransientLeavesCounter(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", failures: 1})
	h.runner.outcomes = []browser.RecipeOutcome{{Kind: browser.Transient, Err: "HTTP 503"}}

	c := h.routineCheck(m)

	if c.Outcome.String != "transient_error" || c.Error.String != "HTTP 503" {
		t.Errorf("outcome=%v error=%v, want transient_error, HTTP 503", c.Outcome, c.Error)
	}
	if got := h.monitor(m.ID); got.ConsecutiveFailures != 1 || got.LastSuccessAt.Valid {
		t.Errorf("consecutive_failures=%d last_success_at=%v, want 1, NULL", got.ConsecutiveFailures, got.LastSuccessAt)
	}
	if len(h.queue.jobs) != 0 {
		t.Errorf("jobs queued after a transient error: %v", h.queue.jobs)
	}
	h.wantScheduled(m)
}

func TestRoutineCheckTwoRecipeFailuresQueueRepair(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out"})
	failure := browser.RecipeOutcome{Kind: browser.RecipeFailure, Err: "extract_js returned nothing for 15s"}
	h.runner.outcomes = []browser.RecipeOutcome{failure, failure}

	c := h.routineCheck(m)
	if c.Outcome.String != "recipe_failure" || c.Error.String != failure.Err {
		t.Errorf("first check outcome=%v error=%v, want recipe_failure, %q", c.Outcome, c.Error, failure.Err)
	}
	if got := h.monitor(m.ID).ConsecutiveFailures; got != 1 || len(h.queue.jobs) != 0 {
		t.Errorf("after one failure: consecutive_failures=%d jobs=%v, want 1 and none", got, h.queue.jobs)
	}

	h.routineCheck(m)
	if got := h.monitor(m.ID).ConsecutiveFailures; got != 2 {
		t.Errorf("after two failures: consecutive_failures=%d, want 2", got)
	}
	want := []ExplorationJob{{MonitorID: m.ID, Kind: JobRepair, Priority: PriorityRepair, Reason: failure.Err}}
	if !slices.Equal(h.queue.jobs, want) {
		t.Errorf("jobs queued = %v, want %v", h.queue.jobs, want)
	}
}

// Check now runs on a paused monitor and counts its failures, but its repair waits until it is resumed.
func TestRoutineCheckOnPausedMonitorQueuesNoRepair(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "paused", lastExtract: "Sold out", failures: 1})
	h.runner.outcomes = []browser.RecipeOutcome{{Kind: browser.RecipeFailure, Err: "HTTP 404"}}

	c := h.routineCheck(m)

	if c.Outcome.String != "recipe_failure" {
		t.Errorf("outcome = %v, want recipe_failure", c.Outcome)
	}
	if got := h.monitor(m.ID); got.ConsecutiveFailures != 2 || got.Status != "paused" {
		t.Errorf("consecutive_failures=%d status=%q, want 2, paused", got.ConsecutiveFailures, got.Status)
	}
	if len(h.queue.jobs) != 0 {
		t.Errorf("jobs queued for a paused monitor: %v", h.queue.jobs)
	}
}

func TestRoutineCheckBudgetExhaustedNotifiesOncePerExtract(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 1})
	h.judge.changeErr = fmt.Errorf("judge: change: %w", spend.ErrBudgetExhausted)
	h.runner.outcomes = []browser.RecipeOutcome{
		ok("In stock"), ok("In stock"),
		ok("In stock"), ok("In stock"),
		ok("Back order"), ok("Back order"),
	}

	for range 2 {
		c := h.routineCheck(m)
		if c.Outcome.String != "changed" || c.Error.String != "not judged: budget used up" {
			t.Errorf("outcome=%v error=%v, want changed, not judged: budget used up", c.Outcome, c.Error)
		}
	}

	got := h.monitor(m.ID)
	sum := sha256.Sum256([]byte("In stock"))
	if got.LastExtract.String != "Sold out" || got.LastUnjudgedExtractHash.String != hex.EncodeToString(sum[:]) {
		t.Errorf("last_extract=%q last_unjudged_extract_hash=%v, want \"Sold out\" and the new extract's sha256",
			got.LastExtract.String, got.LastUnjudgedExtractHash)
	}
	if got.ConsecutiveFailures != 0 || got.LastSuccessAt.String != ts(t0) ||
		got.LastAnswer.String != "It is sold out." {
		t.Errorf("consecutive_failures=%d last_success_at=%v last_answer=%q, want 0, %s, unchanged",
			got.ConsecutiveFailures, got.LastSuccessAt, got.LastAnswer.String, ts(t0))
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 {
		t.Fatalf("got %d notifications for the same extract twice, want 1", len(ns))
	}
	n := ns[0]
	if n.Kind != "budget_exhausted_change" || n.Status != "pending" ||
		n.Message != "Something changed on "+question+", but the AI budget is used up; open the app." {
		t.Errorf("notification kind=%q status=%q message=%q, want the fixed budget_exhausted_change text",
			n.Kind, n.Status, n.Message)
	}

	h.routineCheck(m)
	if ns := h.notifications(m.ID); len(ns) != 2 {
		t.Errorf("got %d notifications after a second distinct extract, want 2", len(ns))
	}
}

func TestRoutineCheckUnexpectedJudgeErrorIsReturnedAndCheckFinished(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", failures: 1})
	h.runner.outcomes = []browser.RecipeOutcome{ok("In stock"), ok("In stock")}
	h.judge.changeErr = errors.New("judge: change: 400 invalid request")

	err := h.svc.RunRoutineCheck(context.Background(), m.ID)
	if !errors.Is(err, h.judge.changeErr) {
		t.Fatalf("RunRoutineCheck = %v, want the judge's error", err)
	}

	c := h.lastCheck(m.ID)
	if c.Outcome.String != "transient_error" || !strings.Contains(c.Error.String, "400 invalid request") {
		t.Errorf("outcome=%v error=%v, want transient_error with the judge's error", c.Outcome, c.Error)
	}
	if got := h.monitor(m.ID); got.LastExtract.String != "Sold out" || got.ConsecutiveFailures != 1 {
		t.Errorf(
			"last_extract=%q consecutive_failures=%d, want both unchanged",
			got.LastExtract.String,
			got.ConsecutiveFailures,
		)
	}
	h.wantScheduled(m)
}

func TestRandomJitterStaysWithinTenPercent(t *testing.T) {
	interval := 10 * time.Minute
	for range 1000 {
		if j := RandomJitter(interval); j < -interval/10 || j > interval/10 {
			t.Fatalf("RandomJitter(%v) = %v, want within ±%v", interval, j, interval/10)
		}
	}
}
