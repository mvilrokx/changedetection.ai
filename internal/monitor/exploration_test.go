package monitor

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/policy"
	"changedetection/internal/store/db"
)

var newRecipe = browser.Recipe{
	URL:       "https://firewalla.com/products/gold-pro.js",
	ExtractJS: `JSON.parse(document.body.innerText).available ? "in stock" : "sold out"`,
}

const (
	screenshotPath = "/data/screenshots/7-1796115600.png"
	repairReason   = "extract_js returned nothing for 15s"
)

// answered is an exploration that answered with newRecipe.
func answered(answer string, met bool, extract string) exploration {
	r := newRecipe
	return exploration{res: agent.ExploreResult{
		Outcome: agent.OutcomeAnswered, Answer: answer, ConditionMet: met, Recipe: &r, Extract: extract,
		ScreenshotPath: screenshotPath,
	}}
}

func failedExploration(reason string) exploration {
	return exploration{
		res: agent.ExploreResult{Failure: reason},
		err: fmt.Errorf("%w: %s", agent.ErrExplorationFailed, reason),
	}
}

func repairJob(monitorID int64) ExplorationJob {
	return ExplorationJob{MonitorID: monitorID, Kind: JobRepair, Priority: PriorityRepair, Reason: repairReason}
}

func reexploreJob(monitorID int64) ExplorationJob {
	return ExplorationJob{MonitorID: monitorID, Kind: JobReexplore, Priority: PriorityUser, Reason: "the user asked"}
}

func escalationJob(monitorID int64) ExplorationJob {
	return ExplorationJob{
		MonitorID: monitorID, Kind: JobCrosscheckEscalation, Priority: PriorityCrosscheckEscalation,
		Reason: "the weekly cross-check disagreed with the last check",
	}
}

func (h *harness) runExploration(job ExplorationJob) {
	h.t.Helper()
	if err := h.svc.RunExploration(context.Background(), job); err != nil {
		h.t.Fatalf("RunExploration(%+v): %v", job, err)
	}
}

// lastFinished is the monitor's latest check, which must be of kind, started and finished at t0, and announced.
func (h *harness) lastFinished(monitorID int64, kind string) db.Check {
	h.t.Helper()
	cs := h.checks(monitorID)
	if len(cs) == 0 {
		h.t.Fatal("no check row")
	}
	c := cs[0]
	if c.Kind != kind || c.StartedAt != ts(t0) || c.FinishedAt.String != ts(t0) || !c.Outcome.Valid {
		h.t.Errorf("check kind=%q started_at=%q finished_at=%v outcome=%v, want a %s check started and finished at %s",
			c.Kind, c.StartedAt, c.FinishedAt, c.Outcome, kind, ts(t0))
	}
	kinds := h.eventKinds()
	if len(kinds) < 2 || kinds[0] != events.KindCheckStarted || kinds[len(kinds)-1] != events.KindCheckFinished {
		h.t.Errorf("events = %v, want check_started first and check_finished last", kinds)
	}
	return c
}

// wantFreshRequest is the request of an exploration that starts from nothing at the monitor's start URL.
func wantFreshRequest(kind agent.Kind, monitorID, checkID int64) agent.ExploreRequest {
	return agent.ExploreRequest{
		Kind: kind, Question: question, StartURL: startURL, Site: policy.Site{Domain: "firewalla.com"},
		MonitorID: monitorID, CheckID: checkID,
	}
}

func (h *harness) wantRequests(want ...agent.ExploreRequest) {
	h.t.Helper()
	if !reflect.DeepEqual(h.explorer.reqs, want) {
		h.t.Errorf("Explore requests = %+v, want %+v", h.explorer.reqs, want)
	}
}

// wantRecipeReplaced checks that newRecipe, from checkID, replaced m's recipe, which is kept, retired.
func (h *harness) wantRecipeReplaced(m db.Monitor, checkID int64) {
	h.t.Helper()
	rs := h.recipes(m.ID)
	if len(rs) != 2 {
		h.t.Fatalf("got %d recipes, want the old one and the new one", len(rs))
	}
	old, cur := rs[0], rs[1]
	if old.ID != m.CurrentRecipeID.Int64 || old.RetiredAt.String != ts(t0) {
		h.t.Errorf(
			"old recipe id=%d retired_at=%v, want id %d retired at %s",
			old.ID,
			old.RetiredAt,
			m.CurrentRecipeID.Int64,
			ts(t0),
		)
	}
	if cur.Url != newRecipe.URL || cur.ExtractJs != newRecipe.ExtractJS || cur.CreatedByCheckID.Int64 != checkID ||
		cur.CreatedAt != ts(t0) || cur.RetiredAt.Valid {
		h.t.Errorf("new recipe = %+v, want %+v created by check %d at %s, not retired", cur, newRecipe, checkID, ts(t0))
	}
	if got := h.monitor(m.ID).CurrentRecipeID.Int64; got != cur.ID {
		h.t.Errorf("current_recipe_id = %d, want the new recipe %d", got, cur.ID)
	}
}

func (h *harness) wantRecipeKept(m db.Monitor) {
	h.t.Helper()
	rs := h.recipes(m.ID)
	if len(rs) != 1 || rs[0].RetiredAt.Valid || h.monitor(m.ID).CurrentRecipeID != m.CurrentRecipeID {
		h.t.Errorf("recipes = %+v, current = %v, want only the old recipe, current and not retired",
			rs, h.monitor(m.ID).CurrentRecipeID)
	}
}

func TestRepairSuccessReplacesTheRecipeAndNotifies(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{
		lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 2, repairFailures: 1, stale: true,
	})
	// Untrimmed, as the agent returns it; routine checks compare trimmed extracts.
	h.explorer.runs = []exploration{answered("It is in stock.", true, " In stock\n")}
	var statusDuring string
	h.explorer.during = func() { statusDuring = h.monitor(m.ID).Status }

	h.runExploration(repairJob(m.ID))

	c := h.lastFinished(m.ID, "repair")
	h.wantRequests(agent.ExploreRequest{
		Kind: agent.KindRepair, Question: question, StartURL: recipeURL, Site: policy.Site{Domain: "firewalla.com"},
		PrevRecipe: &browser.Recipe{URL: recipeURL, ExtractJS: recipeJS}, PrevAnswer: "It is sold out.",
		FailureReason: repairReason, MonitorID: m.ID, CheckID: c.ID,
	})
	if statusDuring != "repairing" {
		t.Errorf("status during the repair = %q, want repairing", statusDuring)
	}
	if c.Outcome.String != "succeeded" || c.Error.Valid || c.Answer.String != "It is in stock." ||
		!c.ConditionMet.Bool ||
		c.ScreenshotPath.String != screenshotPath {
		t.Errorf(
			"check outcome=%v error=%v answer=%v condition_met=%v screenshot_path=%v, want succeeded with the answer and %s",
			c.Outcome,
			c.Error,
			c.Answer,
			c.ConditionMet,
			c.ScreenshotPath,
			screenshotPath,
		)
	}
	h.wantRecipeReplaced(m, c.ID)
	got := h.monitor(m.ID)
	if got.Status != "active" || got.LastExtract.String != "In stock" || got.LastAnswer.String != "It is in stock." ||
		!got.LastConditionMet.Bool {
		t.Errorf("status=%q last_extract=%q last_answer=%q last_condition_met=%v, want active and the repair's answer",
			got.Status, got.LastExtract.String, got.LastAnswer.String, got.LastConditionMet)
	}
	if got.ConsecutiveFailures != 0 || got.ConsecutiveRepairFailures != 0 || got.LastSuccessAt.String != ts(t0) ||
		got.Stale {
		t.Errorf(
			"consecutive_failures=%d consecutive_repair_failures=%d last_success_at=%v stale=%v, want 0, 0, %s, false",
			got.ConsecutiveFailures,
			got.ConsecutiveRepairFailures,
			got.LastSuccessAt,
			got.Stale,
			ts(t0),
		)
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 || ns[0].Kind != "condition" || ns[0].Status != "pending" || ns[0].CheckID.Int64 != c.ID {
		t.Errorf("notifications = %+v, want one pending condition notification for check %d", ns, c.ID)
	}
}

func TestTwoFailedRepairsInARowTurnTheMonitorBroken(t *testing.T) {
	for name, muted := range map[string]bool{"notified": false, "muted": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(
				monitorSetup{muted: muted, lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 2},
			)
			h.explorer.runs = []exploration{
				failedExploration("a bot check didn't clear"), failedExploration("reached the 25-turn limit"),
			}

			h.runExploration(repairJob(m.ID))

			h.wantFirstRepairFailed(m.ID)

			h.runExploration(repairJob(m.ID))

			h.wantSecondRepairBroke(m.ID, muted)
			h.wantRecipeKept(m)
		})
	}
}

// wantFirstRepairFailed checks the monitor after the first of two failed repairs: still active, one repair failure
// counted, and no notification sent.
func (h *harness) wantFirstRepairFailed(monitorID int64) {
	h.t.Helper()
	c := h.lastFinished(monitorID, "repair")
	if c.Outcome.String != "failed" || c.Error.String != "a bot check didn't clear" || c.ScreenshotPath.Valid {
		h.t.Errorf(
			"first check outcome=%v error=%v screenshot_path=%v, want failed with the exploration's reason",
			c.Outcome,
			c.Error,
			c.ScreenshotPath,
		)
	}
	got := h.monitor(monitorID)
	if got.Status != "active" || got.ConsecutiveRepairFailures != 1 || got.ConsecutiveFailures != 2 {
		h.t.Errorf(
			"after one failed repair: status=%q consecutive_repair_failures=%d consecutive_failures=%d, want active, 1, 2",
			got.Status,
			got.ConsecutiveRepairFailures,
			got.ConsecutiveFailures,
		)
	}
	if ns := h.notifications(monitorID); len(ns) != 0 {
		h.t.Errorf("notifications after one failed repair = %+v, want none", ns)
	}
}

// wantSecondRepairBroke checks the monitor after the second failed repair in a row. The monitor must be broken, with
// one broken notification for that repair's check, muted if the monitor is.
func (h *harness) wantSecondRepairBroke(monitorID int64, muted bool) {
	h.t.Helper()
	c := h.lastFinished(monitorID, "repair")
	if c.Outcome.String != "failed" || c.Error.String != "reached the 25-turn limit" {
		h.t.Errorf(
			"second check outcome=%v error=%v, want failed with the exploration's reason",
			c.Outcome,
			c.Error,
		)
	}
	got := h.monitor(monitorID)
	if got.Status != "broken" || got.ConsecutiveRepairFailures != 2 {
		h.t.Errorf("after two failed repairs: status=%q consecutive_repair_failures=%d, want broken, 2",
			got.Status, got.ConsecutiveRepairFailures)
	}
	wantStatus := "pending"
	if muted {
		wantStatus = "muted"
	}
	ns := h.notifications(monitorID)
	if len(ns) != 1 || ns[0].Kind != "broken" || ns[0].Status != wantStatus || ns[0].CheckID.Int64 != c.ID {
		h.t.Errorf("notifications = %+v, want one %s broken notification for check %d", ns, wantStatus, c.ID)
	}
}

func TestFourthRepairWithinSevenDaysIsRefused(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 2})
	for _, ago := range []time.Duration{7 * 24 * time.Hour, 3 * 24 * time.Hour, time.Hour} {
		h.insertCheckAt(m.ID, "repair", t0.Add(-ago))
	}

	h.runExploration(repairJob(m.ID))

	if len(h.explorer.reqs) != 0 {
		t.Errorf("Explore called %d times, want the fourth repair refused", len(h.explorer.reqs))
	}
	if got := h.monitor(m.ID).Status; got != "broken" {
		t.Errorf("status = %q, want broken", got)
	}
	ns := h.notifications(m.ID)
	if len(ns) != 1 || ns[0].Kind != "broken" || ns[0].Status != "pending" ||
		!strings.Contains(ns[0].Message, "more than 3 repairs in 7 days") {
		t.Errorf("notifications = %+v, want one pending broken notification about more than 3 repairs in 7 days", ns)
	}
	// Only repairs that ran are checks, so the 7-day count stays a count of repairs.
	if cs := h.checks(m.ID); len(cs) != 3 {
		t.Errorf("got %d checks, want the 3 earlier repairs only", len(cs))
	}
	if !slices.Contains(h.eventKinds(), events.KindStatusChanged) {
		t.Error("no status_changed event")
	}
	h.wantRecipeKept(m)
}

func TestRepairsOutsideTheWindowDontCount(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 2})
	h.insertCheckAt(m.ID, "repair", t0.Add(-7*24*time.Hour-time.Second))
	h.insertCheckAt(m.ID, "repair", t0.Add(-24*time.Hour))
	h.insertCheckAt(m.ID, "repair", t0.Add(-time.Hour))
	h.insertCheckAt(m.ID, "reexplore", t0.Add(-time.Hour))
	h.explorer.runs = []exploration{answered("It is sold out.", false, "Sold out")}

	h.runExploration(repairJob(m.ID))

	if got := h.monitor(m.ID).Status; len(h.explorer.reqs) != 1 || got != "active" {
		t.Errorf(
			"Explore called %d times and status = %q, want the repair run and the monitor active",
			len(h.explorer.reqs),
			got,
		)
	}
}

// A monitor paused after its repair was queued keeps its failures; resuming it queues the repair again.
func TestRepairOfAPausedMonitorDoesNothing(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "paused", lastExtract: "Sold out", failures: 2})

	h.runExploration(repairJob(m.ID))

	if len(h.explorer.reqs) != 0 || len(h.checks(m.ID)) != 0 {
		t.Errorf("Explore called %d times, %d checks, want neither", len(h.explorer.reqs), len(h.checks(m.ID)))
	}
	if got := h.monitor(m.ID); got != m {
		t.Errorf("monitor changed:\n got %+v\nwant %+v", got, m)
	}
}

func TestReexploreSuccessReplacesTheRecipeAndRevivesABrokenMonitor(t *testing.T) {
	for _, tt := range []struct{ status, want string }{
		{"broken", "active"},
		{"active", "active"},
		{"paused", "paused"},
	} {
		t.Run(tt.status, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(monitorSetup{
				status:         tt.status,
				lastExtract:    "Sold out",
				lastAnswer:     "It is sold out.",
				failures:       3,
				repairFailures: 2,
			})
			h.explorer.runs = []exploration{answered("It is in stock.", true, "In stock")}
			var statusDuring string
			h.explorer.during = func() { statusDuring = h.monitor(m.ID).Status }

			h.runExploration(reexploreJob(m.ID))

			c := h.lastFinished(m.ID, "reexplore")
			h.wantRequests(wantFreshRequest(agent.KindReexplore, m.ID, c.ID))
			if statusDuring != tt.status {
				t.Errorf("status during the re-explore = %q, want it kept as %q", statusDuring, tt.status)
			}
			if c.Outcome.String != "succeeded" || c.Error.Valid || c.Answer.String != "It is in stock." ||
				c.ScreenshotPath.String != screenshotPath {
				t.Errorf(
					"check outcome=%v error=%v answer=%v screenshot_path=%v, want succeeded with the answer and %s",
					c.Outcome,
					c.Error,
					c.Answer,
					c.ScreenshotPath,
					screenshotPath,
				)
			}
			h.wantRecipeReplaced(m, c.ID)
			got := h.monitor(m.ID)
			if got.Status != tt.want || got.LastExtract.String != "In stock" ||
				got.LastAnswer.String != "It is in stock." {
				t.Errorf("status=%q last_extract=%q last_answer=%q, want %s and the re-explore's answer",
					got.Status, got.LastExtract.String, got.LastAnswer.String, tt.want)
			}
			if got.ConsecutiveFailures != 0 || got.ConsecutiveRepairFailures != 0 ||
				got.LastSuccessAt.String != ts(t0) {
				t.Errorf("consecutive_failures=%d consecutive_repair_failures=%d last_success_at=%v, want 0, 0, %s",
					got.ConsecutiveFailures, got.ConsecutiveRepairFailures, got.LastSuccessAt, ts(t0))
			}
			if ns := h.notifications(m.ID); len(ns) != 1 || ns[0].Kind != "condition" {
				t.Errorf("notifications = %+v, want one condition notification", ns)
			}
		})
	}
}

func TestReexploreFailureChangesNothingElse(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{
		status: "broken", lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 3, repairFailures: 2,
	})
	h.explorer.runs = []exploration{failedExploration("the page doesn't contain what the question asks about")}

	h.runExploration(reexploreJob(m.ID))

	c := h.lastFinished(m.ID, "reexplore")
	if c.Outcome.String != "failed" || c.Error.String != "the page doesn't contain what the question asks about" {
		t.Errorf("check outcome=%v error=%v, want failed with the exploration's reason", c.Outcome, c.Error)
	}
	if got := h.monitor(m.ID); got != m {
		t.Errorf("monitor changed:\n got %+v\nwant %+v", got, m)
	}
	h.wantRecipeKept(m)
	if ns := h.notifications(m.ID); len(ns) != 0 {
		t.Errorf("notifications = %+v, want none", ns)
	}
}

func TestExplorationErrorIsReturnedAndTheCheckFinished(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "broken", lastExtract: "Sold out", lastAnswer: "It is sold out."})
	boom := errors.New("agent: turn 1: 400 invalid request")
	h.explorer.runs = []exploration{{err: boom}}

	err := h.svc.RunExploration(context.Background(), reexploreJob(m.ID))
	if !errors.Is(err, boom) {
		t.Fatalf("RunExploration = %v, want the explorer's error", err)
	}

	c := h.lastFinished(m.ID, "reexplore")
	if c.Outcome.String != "failed" || !strings.Contains(c.Error.String, "400 invalid request") {
		t.Errorf("check outcome=%v error=%v, want failed with the explorer's error", c.Outcome, c.Error)
	}
	if got := h.monitor(m.ID); got != m {
		t.Errorf("monitor changed:\n got %+v\nwant %+v", got, m)
	}
}

// An error that isn't the page's doing, such as the API being down, doesn't count toward broken.
func TestRepairErrorReturnsTheMonitorToActiveUncounted(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(
		monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 2, repairFailures: 1},
	)
	boom := errors.New("agent: turn 3: 529 overloaded")
	h.explorer.runs = []exploration{{err: boom}}

	err := h.svc.RunExploration(context.Background(), repairJob(m.ID))
	if !errors.Is(err, boom) {
		t.Fatalf("RunExploration = %v, want the explorer's error", err)
	}

	c := h.lastFinished(m.ID, "repair")
	if c.Outcome.String != "failed" || !strings.Contains(c.Error.String, "529 overloaded") {
		t.Errorf("check outcome=%v error=%v, want failed with the explorer's error", c.Outcome, c.Error)
	}
	if got := h.monitor(m.ID); got.Status != "active" || got.ConsecutiveRepairFailures != 1 {
		t.Errorf("status=%q consecutive_repair_failures=%d, want active, 1", got.Status, got.ConsecutiveRepairFailures)
	}
	h.wantRecipeKept(m)
}

func TestEscalationConfirmingTheDisagreementReplacesTheRecipe(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.explorer.runs = []exploration{answered("It is in stock.", true, "In stock")}

	h.runExploration(escalationJob(m.ID))

	c := h.lastFinished(m.ID, "reexplore")
	h.wantRequests(wantFreshRequest(agent.KindCrosscheck, m.ID, c.ID))
	if c.Outcome.String != "succeeded" || !strings.Contains(c.Error.String, "triggered by cross-check") ||
		c.ScreenshotPath.String != screenshotPath {
		t.Errorf("check outcome=%v error=%v screenshot_path=%v, want succeeded, triggered by cross-check, %s",
			c.Outcome, c.Error, c.ScreenshotPath, screenshotPath)
	}
	h.wantRecipeReplaced(m, c.ID)
	got := h.monitor(m.ID)
	if got.Status != "active" || got.LastExtract.String != "In stock" || got.LastAnswer.String != "It is in stock." ||
		!got.LastConditionMet.Bool {
		t.Errorf(
			"status=%q last_extract=%q last_answer=%q last_condition_met=%v, want active and the escalation's answer",
			got.Status,
			got.LastExtract.String,
			got.LastAnswer.String,
			got.LastConditionMet,
		)
	}
	if ns := h.notifications(m.ID); len(ns) != 1 || ns[0].Kind != "condition" || ns[0].CheckID.Int64 != c.ID {
		t.Errorf("notifications = %+v, want one condition notification for check %d", ns, c.ID)
	}
}

func TestEscalationAgreeingWithTheLastCheckKeepsTheRecipe(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.explorer.runs = []exploration{answered("It is still sold out.", false, "sold out")}

	h.runExploration(escalationJob(m.ID))

	c := h.lastFinished(m.ID, "reexplore")
	if c.Outcome.String != "succeeded" || !strings.Contains(c.Error.String, "triggered by cross-check") ||
		c.Answer.String != "It is still sold out." || !c.ConditionMet.Valid || c.ConditionMet.Bool {
		t.Errorf("check outcome=%v error=%v answer=%v condition_met=%v, want succeeded, triggered by cross-check, "+
			"and the escalation's answer", c.Outcome, c.Error, c.Answer, c.ConditionMet)
	}
	h.wantRecipeKept(m)
	if got := h.monitor(m.ID); got != m {
		t.Errorf("monitor changed:\n got %+v\nwant %+v", got, m)
	}
	if ns := h.notifications(m.ID); len(ns) != 0 {
		t.Errorf("notifications = %+v, want none", ns)
	}
}

func TestEscalationFailureChangesNothingElse(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.explorer.runs = []exploration{failedExploration("a bot check didn't clear")}

	h.runExploration(escalationJob(m.ID))

	c := h.lastFinished(m.ID, "reexplore")
	if c.Outcome.String != "failed" || !strings.Contains(c.Error.String, "triggered by cross-check") ||
		!strings.Contains(c.Error.String, "a bot check didn't clear") {
		t.Errorf("check outcome=%v error=%v, want failed, triggered by cross-check, with the exploration's reason",
			c.Outcome, c.Error)
	}
	if got := h.monitor(m.ID); got != m {
		t.Errorf("monitor changed:\n got %+v\nwant %+v", got, m)
	}
	h.wantRecipeKept(m)
	if ns := h.notifications(m.ID); len(ns) != 0 {
		t.Errorf("notifications = %+v, want none", ns)
	}
}
