package monitor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"changedetection/internal/judge"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
	"changedetection/internal/store/db"
)

const pageText = "Firewalla Gold Pro\nSold out\nNotify me when it is back"

func (h *harness) crossCheck(m db.Monitor) db.Check {
	h.t.Helper()
	if err := h.svc.RunCrossCheck(context.Background(), m.ID); err != nil {
		h.t.Fatalf("RunCrossCheck: %v", err)
	}
	c := h.lastFinished(m.ID, "crosscheck")
	if got := h.monitor(m.ID).LastCrosscheckAt.String; got != ts(t0) {
		h.t.Errorf("last_crosscheck_at = %q, want %s", got, ts(t0))
	}
	return c
}

// wantOnlyCrosscheckRecorded checks that the cross-check left the monitor's answer, recipe and notifications alone.
func (h *harness) wantOnlyCrosscheckRecorded(m db.Monitor) {
	h.t.Helper()
	got := h.monitor(m.ID)
	got.LastCrosscheckAt = m.LastCrosscheckAt
	if got != m {
		h.t.Errorf("monitor changed beyond last_crosscheck_at:\n got %+v\nwant %+v", got, m)
	}
	h.wantRecipeKept(m)
	if ns := h.notifications(m.ID); len(ns) != 0 {
		h.t.Errorf("notifications = %+v, want none", ns)
	}
}

func TestCrossCheckThatAgreesIsRecorded(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.runner.pageText = pageText
	h.judge.met, h.judge.metAnswer = false, "It is sold out."

	c := h.crossCheck(m)

	wantPage := []pageTextCall{{site: policy.Site{Domain: "firewalla.com"}, url: startURL}}
	if !slices.Equal(h.runner.pageTextCalls, wantPage) {
		t.Errorf("PageText calls = %+v, want %+v", h.runner.pageTextCalls, wantPage)
	}
	want := judge.ConditionInput{
		Question: question, Condition: "it is in stock", PageText: pageText, MonitorID: m.ID, CheckID: c.ID,
	}
	if !slices.Equal(h.judge.conditionCalls, []judge.ConditionInput{want}) {
		t.Errorf("ConditionMet calls = %+v, want [%+v]", h.judge.conditionCalls, want)
	}
	if c.Outcome.String != "succeeded" || c.Error.String != "cross-check OK" || c.Answer.String != "It is sold out." ||
		c.ConditionMet != (sql.NullBool{Bool: false, Valid: true}) {
		t.Errorf(
			"check outcome=%v error=%v answer=%v condition_met=%v, want succeeded, cross-check OK, the judge's verdict",
			c.Outcome,
			c.Error,
			c.Answer,
			c.ConditionMet,
		)
	}
	if len(h.queue.jobs) != 0 || len(h.explorer.reqs) != 0 {
		t.Errorf("jobs queued = %v, explorations = %d, want none", h.queue.jobs, len(h.explorer.reqs))
	}
	h.wantOnlyCrosscheckRecorded(m)
}

func TestCrossCheckThatDisagreesQueuesAnEscalation(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.runner.pageText = "Firewalla Gold Pro\nAdd to cart"
	h.judge.met, h.judge.metAnswer = true, "It is in stock."

	c := h.crossCheck(m)

	if c.Outcome.String != "succeeded" || c.Error.String != "disagreed, escalated" || !c.ConditionMet.Bool {
		t.Errorf("check outcome=%v error=%v condition_met=%v, want succeeded, disagreed, escalated, true",
			c.Outcome, c.Error, c.ConditionMet)
	}
	if len(h.queue.jobs) != 1 {
		t.Fatalf("jobs queued = %v, want one escalation", h.queue.jobs)
	}
	if j := h.queue.jobs[0]; j.MonitorID != m.ID || j.Kind != JobCrosscheckEscalation || j.Priority != 3 ||
		j.Reason == "" {
		t.Errorf("job = %+v, want a priority-3 cross-check escalation of monitor %d with a reason", j, m.ID)
	}
	if len(h.explorer.reqs) != 0 {
		t.Errorf(
			"the cross-check explored %d times itself, want the escalation left to the queue",
			len(h.explorer.reqs),
		)
	}
	h.wantOnlyCrosscheckRecorded(m)
}

func TestCrossCheckThatCannotReadThePageIsRecordedAsFailed(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.runner.pageTextErr = errors.New("navigate to https://firewalla.com/products/gold-pro failed: net::ERR_TIMED_OUT")

	c := h.crossCheck(m)

	if c.Outcome.String != "failed" || !strings.Contains(c.Error.String, "net::ERR_TIMED_OUT") {
		t.Errorf("check outcome=%v error=%v, want failed with the browser's error", c.Outcome, c.Error)
	}
	if len(h.judge.conditionCalls) != 0 || len(h.queue.jobs) != 0 {
		t.Errorf(
			"ConditionMet called %d times, jobs queued %v, want neither",
			len(h.judge.conditionCalls),
			h.queue.jobs,
		)
	}
	h.wantOnlyCrosscheckRecorded(m)
}

func TestCrossCheckWithTheBudgetUsedUpIsRecordedAsFailed(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out."})
	h.runner.pageText = pageText
	h.judge.metErr = fmt.Errorf("judge: condition: %w", spend.ErrBudgetExhausted)

	c := h.crossCheck(m)

	if c.Outcome.String != "failed" || !strings.Contains(c.Error.String, "budget used up") {
		t.Errorf("check outcome=%v error=%v, want failed, budget used up", c.Outcome, c.Error)
	}
	if len(h.queue.jobs) != 0 {
		t.Errorf("jobs queued = %v, want none", h.queue.jobs)
	}
	h.wantOnlyCrosscheckRecorded(m)
}
