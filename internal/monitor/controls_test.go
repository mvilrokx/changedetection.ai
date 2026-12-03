package monitor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

const (
	proposedCondition = "it is in stock"
	intervalReason    = "stock changes a few times a day"
)

var publicAddr = netip.MustParseAddr("104.18.10.30")

// proposal is a new monitor's exploration that answered and proposed a condition and an interval.
func proposal() exploration {
	e := answered("It is sold out.", false, " Sold out\n")
	e.res.Condition = proposedCondition
	e.res.IntervalMinutes = 30
	e.res.IntervalReason = intervalReason
	return e
}

func exploreJob(monitorID int64) ExplorationJob {
	return ExplorationJob{MonitorID: monitorID, Kind: JobExplore, Priority: PriorityUser}
}

// created stores a new monitor through Create, and clears the queue and the events that left behind.
func (h *harness) created() int64 {
	h.t.Helper()
	id, err := h.svc.Create(context.Background(), store.LocalUserID, question, startURL)
	if err != nil {
		h.t.Fatalf("Create: %v", err)
	}
	h.queue.jobs = nil
	h.eventKinds()
	return id
}

// proposed is a monitor whose exploration answered: it awaits confirmation of proposal().
func (h *harness) proposed() db.Monitor {
	h.t.Helper()
	id := h.created()
	h.explorer.runs = []exploration{proposal()}
	h.runExploration(exploreJob(id))
	h.explorer.reqs = nil
	h.eventKinds()
	return h.monitor(id)
}

func (h *harness) due() []int64 {
	h.t.Helper()
	ms, err := h.store.Q().ListDueMonitors(context.Background(), ts(h.clock.Now()))
	if err != nil {
		h.t.Fatalf("ListDueMonitors: %v", err)
	}
	var ids []int64
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	return ids
}

func (h *harness) setNextCheckAt(monitorID int64, at time.Time) {
	h.t.Helper()
	if err := h.store.Q().SetNextCheckAt(context.Background(), db.SetNextCheckAtParams{
		NextCheckAt: nullString(ts(at)), ID: monitorID,
	}); err != nil {
		h.t.Fatalf("SetNextCheckAt: %v", err)
	}
}

func (h *harness) wantUnchanged(m db.Monitor) {
	h.t.Helper()
	if got := h.monitor(m.ID); got != m {
		h.t.Errorf("monitor changed:\n got %+v\nwant %+v", got, m)
	}
}

func (h *harness) wantNoNotifications(monitorID int64) {
	h.t.Helper()
	if ns := h.notifications(monitorID); len(ns) != 0 {
		h.t.Errorf("notifications = %+v, want none", ns)
	}
}

func TestCreateRefusesWhatCantBeMonitored(t *testing.T) {
	for _, tt := range []struct {
		name, question, url string
		want                error
	}{
		{"empty question", " \n\t", startURL, ErrEmptyQuestion},
		{"IP-literal URL", question, "https://104.18.10.30/products/gold-pro", ErrInvalidURL},
		{"not http(s)", question, "ftp://firewalla.com/stock.txt", ErrInvalidURL},
		{"host resolving to a private address", question, "https://intranet.firewalla.com/stock", ErrNonPublicHost},
		{"host resolving partly to loopback", question, "https://mixed.firewalla.com/stock", ErrNonPublicHost},
		{"host that doesn't resolve", question, "https://nowhere.firewalla.com/stock", ErrUnresolvableHost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.resolver.addrs["intranet.firewalla.com"] = []netip.Addr{netip.MustParseAddr("10.0.0.1")}
			h.resolver.addrs["mixed.firewalla.com"] = []netip.Addr{publicAddr, netip.MustParseAddr("::ffff:127.0.0.1")}

			_, err := h.svc.Create(context.Background(), store.LocalUserID, tt.question, tt.url)

			if !errors.Is(err, tt.want) {
				t.Fatalf("Create(%q, %q) = %v, want %v", tt.question, tt.url, err, tt.want)
			}
			ms, err := h.store.Q().ListMonitors(context.Background())
			if err != nil {
				t.Fatalf("ListMonitors: %v", err)
			}
			if len(ms) != 0 || len(h.queue.jobs) != 0 {
				t.Errorf("stored %d monitors and queued %v, want nothing", len(ms), h.queue.jobs)
			}
		})
	}
}

func TestCreateAcceptsAPrivateHostOnlyInsideTheAllowedCIDRs(t *testing.T) {
	allowed := []netip.Prefix{netip.MustParsePrefix("172.30.0.0/24")}
	ip := netip.MustParseAddr
	for _, tt := range []struct {
		name  string
		allow []netip.Prefix
		addrs []netip.Addr
		want  error
	}{
		{"inside the allowed CIDRs", allowed, []netip.Addr{ip("172.30.0.130")}, nil},
		{"IPv4-mapped, inside the allowed CIDRs", allowed, []netip.Addr{ip("::ffff:172.30.0.130")}, nil},
		{"another private address", allowed, []netip.Addr{ip("10.0.0.1")}, ErrNonPublicHost},
		{"partly outside the allowed CIDRs", allowed, []netip.Addr{ip("172.30.0.130"), ip("172.30.1.5")}, ErrNonPublicHost},
		{"no allowed CIDRs", nil, []netip.Addr{ip("172.30.0.130")}, ErrNonPublicHost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.svc.AllowCIDRs(tt.allow)
			h.resolver.addrs["shop.firewalla.com"] = tt.addrs

			_, err := h.svc.Create(context.Background(), store.LocalUserID, question, "http://shop.firewalla.com/item")

			if !errors.Is(err, tt.want) {
				t.Errorf("Create on a host at %v, allowing %v = %v, want %v", tt.addrs, tt.allow, err, tt.want)
			}
		})
	}
}

func TestCreateStoresTheSiteAndOwnerAndQueuesTheExploration(t *testing.T) {
	h := newHarness(t)
	h.resolver.addrs["www.firewalla.com"] = []netip.Addr{publicAddr}
	const url = "https://WWW.Firewalla.com./products/gold-pro"

	owner, err := h.store.Q().CreateUser(context.Background(), sql.NullString{String: "ann@example.com", Valid: true})
	if err != nil {
		t.Fatal(err)
	}

	id, err := h.svc.Create(context.Background(), owner.ID, "  "+question+"\n", " "+url+" ")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	m := h.monitor(id)
	if m.Question != question || m.StartUrl != url || m.Site != "firewalla.com" || m.Status != "exploring" ||
		m.CreatedAt != ts(t0) || m.OwnerID != owner.ID {
		t.Errorf(
			"monitor = %+v, want the trimmed question and URL, site firewalla.com, exploring, created at %s, owned by the creator",
			m,
			ts(t0),
		)
	}
	if !slices.Equal(h.resolver.hosts, []string{"www.firewalla.com"}) {
		t.Errorf("resolved %q, want the normalised host only", h.resolver.hosts)
	}
	if len(h.queue.jobs) != 1 {
		t.Fatalf("queued %v, want one job", h.queue.jobs)
	}
	if j := h.queue.jobs[0]; j.MonitorID != id || j.Kind != JobExplore || j.Priority != PriorityUser {
		t.Errorf("queued %+v, want an explore job for monitor %d with the user's priority", j, id)
	}
	if kinds := h.eventKinds(); !slices.Contains(kinds, events.KindStatusChanged) {
		t.Errorf("events = %v, want status_changed", kinds)
	}
}

func TestExploreJobThatAnswersAwaitsConfirmation(t *testing.T) {
	h := newHarness(t)
	id := h.created()
	h.explorer.runs = []exploration{proposal()}

	h.runExploration(exploreJob(id))

	c := h.lastFinished(id, "exploration")
	h.wantRequests(wantFreshRequest(agent.KindExploration, id, c.ID))
	if c.Outcome.String != "succeeded" || c.Error.Valid || c.Answer.String != "It is sold out." ||
		c.ConditionMet != nullBool(false) || c.ScreenshotPath.String != screenshotPath {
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
	m := h.monitor(id)
	if m.Status != "awaiting_confirmation" || m.Condition.String != proposedCondition ||
		m.IntervalMinutes.Int64 != 30 ||
		m.IntervalReason.String != intervalReason {
		t.Errorf(
			"status=%q condition=%v interval_minutes=%v interval_reason=%v, want awaiting_confirmation and the proposals",
			m.Status,
			m.Condition,
			m.IntervalMinutes,
			m.IntervalReason,
		)
	}
	if m.LastExtract.String != "Sold out" || m.LastAnswer.String != "It is sold out." ||
		m.LastConditionMet != nullBool(false) {
		t.Errorf("last_extract=%v last_answer=%v last_condition_met=%v, want the trimmed extract and the answer",
			m.LastExtract, m.LastAnswer, m.LastConditionMet)
	}
	if m.ActiveSince.Valid || m.NextCheckAt.Valid {
		t.Errorf("active_since=%v next_check_at=%v, want both unset until confirmed", m.ActiveSince, m.NextCheckAt)
	}
	rs := h.recipes(id)
	if len(rs) != 1 || rs[0].Url != newRecipe.URL || rs[0].ExtractJs != newRecipe.ExtractJS ||
		rs[0].CreatedByCheckID.Int64 != c.ID || rs[0].RetiredAt.Valid || m.CurrentRecipeID.Int64 != rs[0].ID {
		t.Errorf("recipes = %+v, current = %v, want newRecipe from check %d, current", rs, m.CurrentRecipeID, c.ID)
	}
	h.wantNoNotifications(id)
}

func TestExploreJobThatCantAnswerFailsTheMonitor(t *testing.T) {
	h := newHarness(t)
	id := h.created()
	const reason = "the answer is only shown after signing in, and monitors can't sign in"
	h.explorer.runs = []exploration{
		{
			res: agent.ExploreResult{
				Outcome: agent.OutcomeNeedsLogin,
				Answer:  "The page asks to sign in.",
				Failure: reason,
			},
			err: fmt.Errorf("%w: %s", agent.ErrExplorationFailed, reason),
		},
	}

	h.runExploration(exploreJob(id))

	c := h.lastFinished(id, "exploration")
	if c.Outcome.String != "failed" || c.Error.String != reason || c.ScreenshotPath.Valid {
		t.Errorf(
			"check outcome=%v error=%v screenshot_path=%v, want failed with the reason",
			c.Outcome,
			c.Error,
			c.ScreenshotPath,
		)
	}
	m := h.monitor(id)
	if m.Status != "exploration_failed" || m.CurrentRecipeID.Valid || m.LastAnswer.Valid || m.Condition.Valid {
		t.Errorf("monitor = %+v, want exploration_failed with no recipe, answer or condition", m)
	}
}

func TestExploreJobErrorFailsTheMonitor(t *testing.T) {
	h := newHarness(t)
	id := h.created()
	apiErr := errors.New("agent: 400 invalid request")
	h.explorer.runs = []exploration{{err: apiErr}}

	err := h.svc.RunExploration(context.Background(), exploreJob(id))

	if !errors.Is(err, apiErr) {
		t.Fatalf("RunExploration = %v, want the explorer's error", err)
	}
	c := h.lastFinished(id, "exploration")
	if c.Outcome.String != "failed" || !strings.Contains(c.Error.String, "400 invalid request") {
		t.Errorf("check outcome=%v error=%v, want failed with the error", c.Outcome, c.Error)
	}
	if got := h.monitor(id).Status; got != "exploration_failed" {
		t.Errorf("status = %q, want exploration_failed", got)
	}
}

func TestExploreJobForAMonitorThatIsntExploringIsAnError(t *testing.T) {
	h := newHarness(t)
	m := h.proposed()

	if err := h.svc.RunExploration(context.Background(), exploreJob(m.ID)); err == nil {
		t.Fatal("RunExploration of a monitor awaiting confirmation succeeded, want an error")
	}
	if len(h.explorer.reqs) != 0 {
		t.Errorf("Explore called %d times, want 0", len(h.explorer.reqs))
	}
	h.wantUnchanged(m)
}

func TestConfirmRefusesAnIntervalUnderFiveMinutes(t *testing.T) {
	h := newHarness(t)
	m := h.proposed()

	if err := h.svc.Confirm(context.Background(), m.ID, proposedCondition, 4); !errors.Is(err, ErrIntervalTooShort) {
		t.Fatalf("Confirm with 4 minutes = %v, want ErrIntervalTooShort", err)
	}
	if err := h.svc.Confirm(context.Background(), m.ID, " ", 30); !errors.Is(err, ErrEmptyCondition) {
		t.Fatalf("Confirm with no condition = %v, want ErrEmptyCondition", err)
	}
	h.wantUnchanged(m)
}

func TestConfirmWithTheProposedConditionStartsMonitoringWithoutTheJudge(t *testing.T) {
	h := newHarness(t)
	m := h.proposed()

	if err := h.svc.Confirm(context.Background(), m.ID, " "+proposedCondition+"\n", 45); err != nil {
		t.Fatalf("Confirm: %v", err)
	}

	if len(h.judge.conditionCalls) != 0 || len(h.judge.differCalls) != 0 || len(h.judge.changeCalls) != 0 {
		t.Errorf(
			"judge called: %+v %+v %+v, want no calls",
			h.judge.conditionCalls,
			h.judge.differCalls,
			h.judge.changeCalls,
		)
	}
	got := h.monitor(m.ID)
	wantNext := ts(t0.Add(45*time.Minute + 45*time.Minute/20))
	if got.Status != "active" || got.Condition.String != proposedCondition || got.IntervalMinutes.Int64 != 45 ||
		got.ActiveSince.String != ts(t0) || got.NextCheckAt.String != wantNext {
		t.Errorf("status=%q condition=%v interval_minutes=%v active_since=%v next_check_at=%v, want active, the "+
			"proposed condition, 45, %s, %s", got.Status, got.Condition, got.IntervalMinutes, got.ActiveSince,
			got.NextCheckAt, ts(t0), wantNext)
	}
	if got.LastAnswer.String != "It is sold out." || got.LastConditionMet != nullBool(false) {
		t.Errorf("last_answer=%v last_condition_met=%v, want the exploration's", got.LastAnswer, got.LastConditionMet)
	}
	h.wantNoNotifications(m.ID)
	if kinds := h.eventKinds(); !slices.Contains(kinds, events.KindStatusChanged) {
		t.Errorf("events = %v, want status_changed", kinds)
	}
}

func TestConfirmWithAnEditedConditionJudgesTheBaseline(t *testing.T) {
	h := newHarness(t)
	m := h.proposed()
	h.judge.met, h.judge.metAnswer = true, "It is sold out."

	if err := h.svc.Confirm(context.Background(), m.ID, "it is sold out", 30); err != nil {
		t.Fatalf("Confirm: %v", err)
	}

	want := []judge.ConditionInput{
		{Question: question, Condition: "it is sold out", PageText: "Sold out", MonitorID: m.ID},
	}
	if !slices.Equal(h.judge.conditionCalls, want) {
		t.Errorf("ConditionMet calls = %+v, want %+v", h.judge.conditionCalls, want)
	}
	got := h.monitor(m.ID)
	if got.Status != "active" || got.Condition.String != "it is sold out" || got.LastConditionMet != nullBool(true) ||
		got.LastAnswer.String != "It is sold out." {
		t.Errorf("status=%q condition=%v last_condition_met=%v last_answer=%v, want active with the judged baseline",
			got.Status, got.Condition, got.LastConditionMet, got.LastAnswer)
	}
	// false to true would send a notification for a becomes_true monitor, but a baseline never sends one.
	h.wantNoNotifications(m.ID)
}

func TestConfirmWithAnEditedConditionIsRefusedWhenTheBudgetIsUsedUp(t *testing.T) {
	h := newHarness(t)
	m := h.proposed()
	h.judge.metErr = fmt.Errorf("judge: condition: %w", spend.ErrBudgetExhausted)

	err := h.svc.Confirm(context.Background(), m.ID, "it is sold out", 30)

	if !errors.Is(err, spend.ErrBudgetExhausted) {
		t.Fatalf("Confirm = %v, want ErrBudgetExhausted", err)
	}
	h.wantUnchanged(m)
}

func TestDiscardDeletesAMonitorThatWasNeverConfirmed(t *testing.T) {
	for _, status := range []string{"awaiting_confirmation", "exploration_failed"} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(monitorSetup{status: status})

			if err := h.svc.Discard(context.Background(), m.ID); err != nil {
				t.Fatalf("Discard: %v", err)
			}

			if _, err := h.store.Q().GetMonitor(context.Background(), m.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Errorf("GetMonitor after Discard = %v, want sql.ErrNoRows", err)
			}
		})
	}
}

func TestRetryExplorationQueuesItAgain(t *testing.T) {
	h := newHarness(t)
	id := h.created()
	h.explorer.runs = []exploration{failedExploration("a bot check didn't clear")}
	h.runExploration(exploreJob(id))

	if err := h.svc.RetryExploration(context.Background(), id); err != nil {
		t.Fatalf("RetryExploration: %v", err)
	}

	if got := h.monitor(id).Status; got != "exploring" {
		t.Errorf("status = %q, want exploring", got)
	}
	if len(h.queue.jobs) != 1 || h.queue.jobs[0].Kind != JobExplore || h.queue.jobs[0].Priority != PriorityUser {
		t.Errorf("queued %+v, want one explore job with the user's priority", h.queue.jobs)
	}
}

func TestCancelExplorationOfAQueuedJobFailsTheMonitor(t *testing.T) {
	h := newHarness(t)
	id := h.created()
	h.queue.queued = true

	if err := h.svc.CancelExploration(context.Background(), id); err != nil {
		t.Fatalf("CancelExploration: %v", err)
	}

	if !slices.Equal(h.queue.cancelled, []int64{id}) {
		t.Errorf("cancelled %v in the queue, want [%d]", h.queue.cancelled, id)
	}
	// The job never ran, so the cancel records the failed exploration itself, as the job would have.
	c := h.lastFinished(id, "exploration")
	if c.Outcome.String != "failed" || c.Error.String != "cancelled" {
		t.Errorf("check outcome=%v error=%v, want failed, cancelled", c.Outcome, c.Error)
	}
	if got := h.monitor(id).Status; got != "exploration_failed" {
		t.Errorf("status = %q, want exploration_failed", got)
	}
}

func TestCancelExplorationOfARunningJobLeavesTheEndToTheJob(t *testing.T) {
	h := newHarness(t)
	id := h.created()

	if err := h.svc.CancelExploration(context.Background(), id); err != nil {
		t.Fatalf("CancelExploration: %v", err)
	}

	if !slices.Equal(h.queue.cancelled, []int64{id}) {
		t.Errorf("cancelled %v in the queue, want [%d]", h.queue.cancelled, id)
	}
	if got := h.monitor(id).Status; got != "exploring" {
		t.Errorf("status = %q, want exploring until the job ends", got)
	}
	if cs := h.checks(id); len(cs) != 0 {
		t.Errorf("checks = %+v, want none", cs)
	}
}

func TestExploreJobCancelledBeforeItRunsEndsAsCancelled(t *testing.T) {
	h := newHarness(t)
	id := h.created()
	// The real explorer fails at once with a cancelled ctx.
	h.explorer.runs = []exploration{failedExploration("cancelled")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := h.svc.RunExploration(ctx, exploreJob(id)); err != nil {
		t.Fatalf("RunExploration: %v", err)
	}

	c := h.lastFinished(id, "exploration")
	if c.Outcome.String != "failed" || c.Error.String != "cancelled" {
		t.Errorf("check outcome=%v error=%v, want failed, cancelled", c.Outcome, c.Error)
	}
	if got := h.monitor(id).Status; got != "exploration_failed" {
		t.Errorf("status = %q, want exploration_failed", got)
	}
}

func TestPauseStopsScheduledChecks(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{})
	h.setNextCheckAt(m.ID, t0.Add(-time.Minute))
	if due := h.due(); !slices.Equal(due, []int64{m.ID}) {
		t.Fatalf("due before pausing = %v, want [%d]", due, m.ID)
	}

	if err := h.svc.Pause(context.Background(), m.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}

	if got := h.monitor(m.ID).Status; got != "paused" {
		t.Errorf("status = %q, want paused", got)
	}
	if due := h.due(); len(due) != 0 {
		t.Errorf("due after pausing = %v, want none", due)
	}
	if kinds := h.eventKinds(); !slices.Contains(kinds, events.KindStatusChanged) {
		t.Errorf("events = %v, want status_changed", kinds)
	}
}

func TestCheckNowMakesTheMonitorDueUntilItsCheckRuns(t *testing.T) {
	for _, status := range []string{"active", "paused", "broken"} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(monitorSetup{status: status, lastExtract: "Sold out"})
			h.setNextCheckAt(m.ID, t0.Add(time.Hour))
			if due := h.due(); len(due) != 0 {
				t.Fatalf("due before Check now = %v, want none", due)
			}

			if err := h.svc.CheckNow(context.Background(), m.ID); err != nil {
				t.Fatalf("CheckNow: %v", err)
			}

			if due := h.due(); !slices.Equal(due, []int64{m.ID}) {
				t.Errorf("due after Check now = %v, want [%d]", due, m.ID)
			}
			h.runner.outcomes = []browser.RecipeOutcome{ok("Sold out")}
			h.routineCheck(m)
			got := h.monitor(m.ID)
			if got.CheckRequested != 0 || got.Status != status {
				t.Errorf(
					"check_requested=%d status=%q after the check, want 0, %s",
					got.CheckRequested,
					got.Status,
					status,
				)
			}
			if due := h.due(); len(due) != 0 {
				t.Errorf("due after the check = %v, want none", due)
			}
		})
	}
}

func TestResumeRestartsTheStaleTimer(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "paused", failures: 1})
	h.clock.t = t0.Add(time.Hour)

	if err := h.svc.Resume(context.Background(), m.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	got := h.monitor(m.ID)
	if got.Status != "active" || got.ActiveSince.String != ts(t0.Add(time.Hour)) || got.ResumeStatus.Valid {
		t.Errorf("status=%q active_since=%v resume_status=%v, want active since %s and no resume status",
			got.Status, got.ActiveSince, got.ResumeStatus, ts(t0.Add(time.Hour)))
	}
	if len(h.queue.jobs) != 0 {
		t.Errorf("queued %v, want nothing for one recipe failure", h.queue.jobs)
	}
	if kinds := h.eventKinds(); !slices.Contains(kinds, events.KindStatusChanged) {
		t.Errorf("events = %v, want status_changed", kinds)
	}
}

func TestResumeQueuesTheRepairThatWaited(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "paused", lastExtract: "Sold out", failures: 1})
	h.runner.outcomes = []browser.RecipeOutcome{{Kind: browser.RecipeFailure, Err: "HTTP 404"}}
	h.routineCheck(m)
	if len(h.queue.jobs) != 0 {
		t.Fatalf("queued %v while paused, want nothing", h.queue.jobs)
	}

	if err := h.svc.Resume(context.Background(), m.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	want := []ExplorationJob{{MonitorID: m.ID, Kind: JobRepair, Priority: PriorityRepair, Reason: "HTTP 404"}}
	if !slices.Equal(h.queue.jobs, want) {
		t.Errorf("queued %+v, want %+v", h.queue.jobs, want)
	}
}

func TestResumeOfAMonitorPausedWhileBrokenLeavesItBroken(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "broken", failures: 2, repairFailures: 2})

	if err := h.svc.Pause(context.Background(), m.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	if err := h.svc.Resume(context.Background(), m.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	if got := h.monitor(m.ID).Status; got != "broken" {
		t.Errorf("status = %q, want broken", got)
	}
	// A repair doesn't run on a broken monitor; only a re-explore revives it.
	if len(h.queue.jobs) != 0 {
		t.Errorf("queued %v, want nothing", h.queue.jobs)
	}
}

func TestMonitorPausedDuringARepairStaysPaused(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", lastAnswer: "It is sold out.", failures: 2})
	h.explorer.runs = []exploration{answered("It is in stock.", true, "In stock")}
	h.explorer.during = func() {
		if err := h.svc.Pause(context.Background(), m.ID); err != nil {
			t.Errorf("Pause during the repair: %v", err)
		}
	}

	h.runExploration(repairJob(m.ID))

	c := h.lastFinished(m.ID, "repair")
	h.wantRecipeReplaced(m, c.ID)
	got := h.monitor(m.ID)
	if got.Status != "paused" || got.LastExtract.String != "In stock" || got.LastAnswer.String != "It is in stock." {
		t.Errorf("status=%q last_extract=%q last_answer=%q, want paused with the repair's answer",
			got.Status, got.LastExtract.String, got.LastAnswer.String)
	}
	if err := h.svc.Resume(context.Background(), m.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := h.monitor(m.ID).Status; got != "active" {
		t.Errorf("status after resuming = %q, want active", got)
	}
}

func TestMonitorPausedDuringItsLastFailedRepairResumesBroken(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "Sold out", failures: 2, repairFailures: 1})
	h.explorer.runs = []exploration{failedExploration("a bot check didn't clear")}
	h.explorer.during = func() {
		if err := h.svc.Pause(context.Background(), m.ID); err != nil {
			t.Errorf("Pause during the repair: %v", err)
		}
	}

	h.runExploration(repairJob(m.ID))

	if got := h.monitor(m.ID).Status; got != "paused" {
		t.Errorf("status = %q, want paused", got)
	}
	if ns := h.notifications(m.ID); len(ns) != 1 || ns[0].Kind != "broken" {
		t.Errorf("notifications = %+v, want one broken alert", ns)
	}
	if err := h.svc.Resume(context.Background(), m.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := h.monitor(m.ID).Status; got != "broken" {
		t.Errorf("status after resuming = %q, want broken", got)
	}
}

func TestReexploreOfAMonitorPausedWhileBrokenRevivesItOnResume(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{status: "broken", lastExtract: "Sold out", failures: 3, repairFailures: 2})
	if err := h.svc.Pause(context.Background(), m.ID); err != nil {
		t.Fatalf("Pause: %v", err)
	}
	h.explorer.runs = []exploration{answered("It is in stock.", true, "In stock")}

	h.runExploration(reexploreJob(m.ID))

	if got := h.monitor(m.ID).Status; got != "paused" {
		t.Errorf("status = %q, want paused", got)
	}
	if err := h.svc.Resume(context.Background(), m.ID); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if got := h.monitor(m.ID).Status; got != "active" {
		t.Errorf("status after resuming = %q, want active", got)
	}
}

func TestReExploreQueuesAUserJob(t *testing.T) {
	for _, status := range []string{"active", "paused", "broken"} {
		t.Run(status, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(monitorSetup{status: status})

			if err := h.svc.ReExplore(context.Background(), m.ID); err != nil {
				t.Fatalf("ReExplore: %v", err)
			}

			if len(h.queue.jobs) != 1 {
				t.Fatalf("queued %v, want one job", h.queue.jobs)
			}
			if j := h.queue.jobs[0]; j.MonitorID != m.ID || j.Kind != JobReexplore || j.Priority != PriorityUser {
				t.Errorf("queued %+v, want a re-explore of monitor %d with the user's priority", j, m.ID)
			}
			h.wantUnchanged(m)
		})
	}
}

func TestEditConditionStoresABaselineWithoutNotifying(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "In stock", lastAnswer: "It is in stock."})
	h.judge.met, h.judge.metAnswer = true, "It is in stock."

	if err := h.svc.EditCondition(context.Background(), m.ID, " it is in stock or on back order "); err != nil {
		t.Fatalf("EditCondition: %v", err)
	}

	want := []judge.ConditionInput{{
		Question: question, Condition: "it is in stock or on back order", PageText: "In stock", MonitorID: m.ID,
	}}
	if !slices.Equal(h.judge.conditionCalls, want) {
		t.Errorf("ConditionMet calls = %+v, want %+v", h.judge.conditionCalls, want)
	}
	got := h.monitor(m.ID)
	if got.Condition.String != "it is in stock or on back order" || got.LastConditionMet != nullBool(true) ||
		got.LastAnswer.String != "It is in stock." || got.Status != "active" {
		t.Errorf("condition=%v last_condition_met=%v last_answer=%v status=%q, want the new condition, met, active",
			got.Condition, got.LastConditionMet, got.LastAnswer, got.Status)
	}
	// false to true would send a notification for a becomes_true monitor, but a baseline never sends one.
	h.wantNoNotifications(m.ID)
}

func TestEditConditionIsRefusedWhenTheBudgetIsUsedUp(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{lastExtract: "In stock", lastAnswer: "It is in stock."})
	h.judge.metErr = fmt.Errorf("judge: condition: %w", spend.ErrBudgetExhausted)

	err := h.svc.EditCondition(context.Background(), m.ID, "it is on back order")

	if !errors.Is(err, spend.ErrBudgetExhausted) {
		t.Fatalf("EditCondition = %v, want ErrBudgetExhausted", err)
	}
	h.wantUnchanged(m)
}

func TestUpdateSettingsValidates(t *testing.T) {
	for _, tt := range []struct {
		name     string
		interval int
		rule     string
		want     error
	}{
		{"interval under 5 minutes", 4, "becomes_true", ErrIntervalTooShort},
		{"unknown notify rule", 10, "sometimes", ErrInvalidNotifyRule},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			m := h.createMonitor(monitorSetup{})

			err := h.svc.UpdateSettings(context.Background(), m.ID, tt.interval, tt.rule, true, "")

			if !errors.Is(err, tt.want) {
				t.Fatalf("UpdateSettings = %v, want %v", err, tt.want)
			}
			h.wantUnchanged(m)
		})
	}
}

func TestUpdateSettingsStoresThemAndReschedulesANewInterval(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{intervalMinutes: 10})
	h.setNextCheckAt(m.ID, t0.Add(3*time.Minute))
	h.clock.t = t0.Add(time.Minute)

	if err := h.svc.UpdateSettings(
		context.Background(),
		m.ID,
		60,
		"any_change",
		true,
		" ntfy://ntfy.sh/stock\n",
	); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}

	got := h.monitor(m.ID)
	wantNext := ts(t0.Add(time.Minute + 60*time.Minute + 3*time.Minute))
	if got.IntervalMinutes.Int64 != 60 || got.NotifyRule != "any_change" || !got.Muted ||
		got.NotifyOverrideUrls != nullString("ntfy://ntfy.sh/stock") || got.NextCheckAt.String != wantNext {
		t.Errorf("interval_minutes=%v notify_rule=%q muted=%v notify_override_urls=%v next_check_at=%v, want 60, "+
			"any_change, true, the trimmed URL, %s", got.IntervalMinutes, got.NotifyRule, got.Muted,
			got.NotifyOverrideUrls, got.NextCheckAt, wantNext)
	}
	if got.Condition != m.Condition {
		t.Errorf("condition = %v, want it unchanged", got.Condition)
	}

	h.clock.t = t0.Add(2 * time.Minute)
	if err := h.svc.UpdateSettings(context.Background(), m.ID, 60, "becomes_true", false, " "); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	got = h.monitor(m.ID)
	if got.NextCheckAt.String != wantNext || got.NotifyOverrideUrls.Valid || got.NotifyRule != "becomes_true" ||
		got.Muted {
		t.Errorf("next_check_at=%v notify_override_urls=%v notify_rule=%q muted=%v, want the schedule kept, no "+
			"override, becomes_true, not muted", got.NextCheckAt, got.NotifyOverrideUrls, got.NotifyRule, got.Muted)
	}
}

// screenshotCheck adds a check with a screenshot at path, which exists only if create.
func (h *harness) screenshotCheck(monitorID int64, path string, create bool) {
	h.t.Helper()
	c := h.insertCheck(monitorID, "exploration")
	if create {
		if err := os.WriteFile(path, []byte("PNG"), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := h.store.Q().SetCheckScreenshot(context.Background(), db.SetCheckScreenshotParams{
		ScreenshotPath: nullString(path), ID: c.ID,
	}); err != nil {
		h.t.Fatalf("SetCheckScreenshot: %v", err)
	}
}

func TestDeleteRemovesTheRowsAndScreenshotsAndKeepsTheSpend(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	q := h.store.Q()
	dir := t.TempDir()
	m := h.createMonitor(monitorSetup{})
	other := h.createMonitor(monitorSetup{})
	h.screenshotCheck(m.ID, filepath.Join(dir, "1.png"), true)
	h.screenshotCheck(m.ID, filepath.Join(dir, "2.png"), false)
	h.screenshotCheck(other.ID, filepath.Join(dir, "3.png"), true)
	c := h.insertCheck(m.ID, "routine")
	if err := h.svc.notify(ctx, m, c.ID, "condition", "title", "message"); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if _, err := q.InsertSpend(ctx, db.InsertSpendParams{
		At: ts(t0), MonitorID: optionalID(m.ID), CheckID: optionalID(c.ID), Model: "claude-opus-5-5", CostUsd: 0.12,
	}); err != nil {
		t.Fatalf("InsertSpend: %v", err)
	}

	if err := h.svc.Delete(ctx, m.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, err := q.GetMonitor(ctx, m.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("GetMonitor after Delete = %v, want sql.ErrNoRows", err)
	}
	if cs, rs, ns := h.checks(m.ID), h.recipes(m.ID), h.notifications(m.ID); len(cs)+len(rs)+len(ns) != 0 {
		t.Errorf("left %d checks, %d recipes, %d notifications, want none", len(cs), len(rs), len(ns))
	}
	if _, err := os.Stat(filepath.Join(dir, "1.png")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the monitor's screenshot: Stat = %v, want it removed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "3.png")); err != nil {
		t.Errorf("the other monitor's screenshot: Stat = %v, want it kept", err)
	}
	if len(h.checks(other.ID)) != 1 {
		t.Errorf("the other monitor lost its check")
	}
	sp, err := q.ListSpend(ctx)
	if err != nil {
		t.Fatalf("ListSpend: %v", err)
	}
	if len(sp) != 1 || sp[0].MonitorID.Valid || sp[0].CostUsd != 0.12 {
		t.Errorf("spend = %+v, want the row kept without its monitor", sp)
	}
}

func TestDeleteReturnsAScreenshotItCantRemove(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor(monitorSetup{})
	// A directory with something in it can't be removed like a file.
	dir := filepath.Join(t.TempDir(), "shot.png")
	if err := os.MkdirAll(filepath.Join(dir, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.screenshotCheck(m.ID, dir, false)

	err := h.svc.Delete(context.Background(), m.ID)

	if err == nil || !strings.Contains(err.Error(), "shot.png") {
		t.Fatalf("Delete = %v, want an error naming the screenshot", err)
	}
	if _, err := h.store.Q().GetMonitor(context.Background(), m.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("GetMonitor after Delete = %v, want the monitor deleted anyway", err)
	}
}

var allStatuses = []string{
	"exploring", "awaiting_confirmation", "active", "paused", "repairing", "broken", "exploration_failed",
}

// controls are the service's actions on one monitor, and the statuses each is allowed from.
var controls = []struct {
	name    string
	run     func(s *Service, id int64) error
	allowed []string
}{
	{
		"Confirm",
		func(s *Service, id int64) error { return s.Confirm(context.Background(), id, proposedCondition, 30) },
		[]string{"awaiting_confirmation"},
	},
	{
		"Discard", func(s *Service, id int64) error { return s.Discard(context.Background(), id) },
		[]string{"awaiting_confirmation", "exploration_failed"},
	},
	{
		"RetryExploration", func(s *Service, id int64) error { return s.RetryExploration(context.Background(), id) },
		[]string{"exploration_failed"},
	},
	{
		"CancelExploration", func(s *Service, id int64) error { return s.CancelExploration(context.Background(), id) },
		[]string{"exploring"},
	},
	{
		"Pause", func(s *Service, id int64) error { return s.Pause(context.Background(), id) },
		[]string{"active", "broken", "repairing"},
	},
	{
		"Resume", func(s *Service, id int64) error { return s.Resume(context.Background(), id) },
		[]string{"paused"},
	},
	{
		"CheckNow", func(s *Service, id int64) error { return s.CheckNow(context.Background(), id) },
		[]string{"active", "paused", "broken"},
	},
	{
		"ReExplore", func(s *Service, id int64) error { return s.ReExplore(context.Background(), id) },
		[]string{"active", "paused", "broken"},
	},
	{
		"EditCondition",
		func(s *Service, id int64) error { return s.EditCondition(context.Background(), id, "it is sold out") },
		[]string{"active", "paused", "repairing", "broken"},
	},
	{"UpdateSettings", func(s *Service, id int64) error {
		return s.UpdateSettings(context.Background(), id, 30, "becomes_true", false, "")
	}, []string{"active", "paused", "repairing", "broken"}},
	{"Delete", func(s *Service, id int64) error { return s.Delete(context.Background(), id) }, allStatuses},
}

func TestControlsRefuseTheWrongStatus(t *testing.T) {
	for _, c := range controls {
		for _, status := range allStatuses {
			if slices.Contains(c.allowed, status) {
				continue
			}
			t.Run(c.name+"/"+status, func(t *testing.T) {
				h := newHarness(t)
				m := h.createMonitor(monitorSetup{status: status})

				if err := c.run(h.svc, m.ID); !errors.Is(err, ErrWrongStatus) {
					t.Fatalf("%s of a monitor that is %s = %v, want ErrWrongStatus", c.name, status, err)
				}
				h.wantUnchanged(m)
				if len(h.queue.jobs) != 0 || len(h.judge.conditionCalls) != 0 {
					t.Errorf("queued %v and judged %v, want neither", h.queue.jobs, h.judge.conditionCalls)
				}
			})
		}
	}
}

func TestControlsRefuseAMonitorThatDoesntExist(t *testing.T) {
	for _, c := range controls {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if err := c.run(h.svc, 42); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s of monitor 42 = %v, want ErrNotFound", c.name, err)
			}
		})
	}
}
