package scheduler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"changedetection/internal/monitor"
)

func TestExplorationsRunByPriorityThenArrival(t *testing.T) {
	h := newHarness(t)
	escalation := h.addMonitor("a.com", later)
	user := h.addMonitor("b.com", later)
	repair := h.addMonitor("c.com", later)
	secondRepair := h.addMonitor("d.com", later)
	h.s.Enqueue(explorationJob(escalation, monitor.JobCrosscheckEscalation, monitor.PriorityCrosscheckEscalation, ""))
	h.s.Enqueue(explorationJob(user, monitor.JobExplore, monitor.PriorityUser, ""))
	h.s.Enqueue(explorationJob(repair, monitor.JobRepair, monitor.PriorityRepair, ""))
	h.s.Enqueue(explorationJob(secondRepair, monitor.JobRepair, monitor.PriorityRepair, ""))

	for i := range 4 {
		h.tick(t0.Add(time.Duration(i) * tickEvery))
		h.waitJobs()
	}

	var got []int64
	for _, c := range h.svc.started(kindExploration) {
		got = append(got, c.monitorID)
	}
	if want := []int64{user, repair, secondRepair, escalation}; !slices.Equal(got, want) {
		t.Errorf("explorations ran for monitors %v, want %v", got, want)
	}
}

func TestEnqueueDropsAJobWhileTheMonitorHasOneQueuedOrRunning(t *testing.T) {
	h := newHarness(t)
	id := h.addMonitor("a.com", later)
	h.svc.block()
	h.s.Enqueue(explorationJob(id, monitor.JobRepair, monitor.PriorityRepair, "first"))
	h.s.Enqueue(explorationJob(id, monitor.JobReexplore, monitor.PriorityUser, "while queued"))
	h.tick(t0)
	h.svc.waitRunning(1)
	h.s.Enqueue(explorationJob(id, monitor.JobRepair, monitor.PriorityRepair, "while running"))
	h.svc.unblock()
	h.waitJobs()
	h.tick(t0.Add(time.Minute))
	h.waitJobs()
	// Once the job has returned, the monitor can be queued again.
	h.s.Enqueue(explorationJob(id, monitor.JobReexplore, monitor.PriorityUser, "after"))
	h.tick(t0.Add(2 * time.Minute))
	h.waitJobs()

	var reasons []string
	for _, c := range h.svc.started(kindExploration) {
		reasons = append(reasons, c.job.Reason)
	}
	if want := []string{"first", "after"}; !slices.Equal(reasons, want) {
		t.Errorf("ran the jobs %q, want %q", reasons, want)
	}
}

func TestAJobForADeletedMonitorIsDropped(t *testing.T) {
	h := newHarness(t)
	id := h.addMonitor("a.com", later)
	h.s.Enqueue(explorationJob(999, monitor.JobRepair, monitor.PriorityUser, "deleted"))
	h.s.Enqueue(explorationJob(id, monitor.JobRepair, monitor.PriorityRepair, "kept"))

	h.tick(t0)
	h.waitJobs()

	calls := h.svc.started(kindExploration)
	if len(calls) != 1 || calls[0].monitorID != id {
		t.Errorf("explorations %v, want only monitor %d's", startedAt(calls), id)
	}
}

func TestAtMostTwoRoutineChecksRunAtOnce(t *testing.T) {
	h := newHarness(t)
	a := h.addMonitor("a.com", t0)
	b := h.addMonitor("b.com", t0)
	c := h.addMonitor("c.com", t0)
	h.svc.block()

	h.tick(t0)
	h.svc.waitRunning(2)
	h.tick(t0.Add(15 * time.Second))
	h.svc.unblock()
	h.waitJobs()
	h.tick(t0.Add(30 * time.Second))
	h.waitJobs()

	got := startedAt(h.svc.started(kindRoutine))
	if want := want(entry(a, 0), entry(b, 0), entry(c, 30*time.Second)); !slices.Equal(got, want) {
		t.Errorf("routine checks started %v, want %v", got, want)
	}
	if peak := h.svc.peakOf(kindRoutine); peak != 2 {
		t.Errorf("%d routine checks ran at once, want 2", peak)
	}
}

func TestOneExplorationRunsAtATime(t *testing.T) {
	h := newHarness(t)
	a := h.addMonitor("a.com", later)
	b := h.addMonitor("b.com", later)
	h.s.Enqueue(explorationJob(a, monitor.JobExplore, monitor.PriorityUser, ""))
	h.s.Enqueue(explorationJob(b, monitor.JobExplore, monitor.PriorityUser, ""))
	h.svc.block()

	h.tick(t0)
	h.svc.waitRunning(1)
	h.tick(t0.Add(15 * time.Second))
	h.svc.unblock()
	h.waitJobs()
	h.tick(t0.Add(30 * time.Second))
	h.waitJobs()

	got := startedAt(h.svc.started(kindExploration))
	if want := want(entry(a, 0), entry(b, 30*time.Second)); !slices.Equal(got, want) {
		t.Errorf("explorations started %v, want %v", got, want)
	}
	if peak := h.svc.peakOf(kindExploration); peak != 1 {
		t.Errorf("%d explorations ran at once, want 1", peak)
	}
}

func TestJobsOnOneSiteNeverOverlapAndStartTenSecondsApart(t *testing.T) {
	h := newHarness(t)
	explored := h.addMonitor("a.com", later)
	first := h.addMonitor("a.com", t0)
	second := h.addMonitor("a.com", t0)
	h.s.Enqueue(explorationJob(explored, monitor.JobReexplore, monitor.PriorityUser, ""))
	h.svc.block()

	// The exploration holds the site, so both routine checks wait.
	h.tick(t0)
	h.svc.waitRunning(1)
	h.tick(t0.Add(20 * time.Second))
	h.svc.unblock()
	h.waitJobs()
	h.tick(t0.Add(25 * time.Second))
	h.waitJobs()
	// Only 5 s after the first routine check started.
	h.tick(t0.Add(30 * time.Second))
	h.waitJobs()
	h.tick(t0.Add(35 * time.Second))
	h.waitJobs()

	if got, want := startedAt(h.svc.started(kindExploration)), want(entry(explored, 0)); !slices.Equal(got, want) {
		t.Errorf("explorations started %v, want %v", got, want)
	}
	got := startedAt(h.svc.started(kindRoutine))
	if want := want(entry(first, 25*time.Second), entry(second, 35*time.Second)); !slices.Equal(got, want) {
		t.Errorf("routine checks started %v, want %v", got, want)
	}
	for _, p := range [][2]int64{{explored, first}, {explored, second}, {first, second}} {
		if h.svc.overlapped(p[0], p[1]) {
			t.Errorf("monitors %d and %d, on one site, ran at once", p[0], p[1])
		}
	}
}

func TestJobsOnDifferentSitesRunAtOnce(t *testing.T) {
	h := newHarness(t)
	b := h.addMonitor("b.com", t0)
	c := h.addMonitor("c.com", t0)
	h.svc.block()

	h.tick(t0)
	h.svc.waitRunning(2)
	h.svc.unblock()
	h.waitJobs()

	if !h.svc.overlapped(b, c) {
		t.Errorf("monitors %d and %d, on different sites, didn't run at once", b, c)
	}
}

func TestDueMonitorsAreDispatched(t *testing.T) {
	h := newHarness(t)
	due := h.addMonitor("a.com", t0.Add(-time.Minute))
	h.addMonitor("b.com", t0.Add(time.Minute))
	paused := h.addMonitor("c.com", t0.Add(-time.Minute))
	h.pause(paused)
	requested := h.addMonitor("d.com", later)
	h.pause(requested)
	h.requestCheck(requested)

	h.tick(t0)
	h.waitJobs()

	got := startedAt(h.svc.started(kindRoutine))
	if want := want(entry(due, 0), entry(requested, 0)); !slices.Equal(got, want) {
		t.Errorf("routine checks started %v, want %v", got, want)
	}
}

func TestAJobRunsEvenWhenTheBrowserStaysDown(t *testing.T) {
	h := newHarness(t)
	h.br.waitErr = errors.New("browser: not healthy within 1m0s")
	id := h.addMonitor("a.com", t0)

	h.tick(t0)
	h.waitJobs()

	if got := startedAt(h.svc.started(kindRoutine)); !slices.Equal(got, want(entry(id, 0))) {
		t.Errorf("routine checks started %v, want monitor %d's", got, id)
	}
	if want := []time.Duration{60 * time.Second}; !slices.Equal(h.br.waits, want) {
		t.Errorf("waited for the browser for %v, want %v", h.br.waits, want)
	}
}

func TestCrossCheckIsDueSevenDaysAfterTheLastOne(t *testing.T) {
	h := newHarness(t)
	now := t0.Add(30 * 24 * time.Hour)
	week := 7 * 24 * time.Hour
	never := h.addMonitor("a.com", later)
	h.setActiveSince(never, now.Add(-week))
	tooNew := h.addMonitor("b.com", later)
	h.setActiveSince(tooNew, now.Add(-week+time.Hour))
	weekAgo := h.addMonitor("c.com", later)
	h.setActiveSince(weekAgo, now.Add(-4*week))
	h.setLastCrosscheck(weekAgo, now.Add(-week))
	recently := h.addMonitor("d.com", later)
	h.setActiveSince(recently, now.Add(-4*week))
	h.setLastCrosscheck(recently, now.Add(-week+time.Hour))
	paused := h.addMonitor("e.com", later)
	h.setActiveSince(paused, now.Add(-4*week))
	h.pause(paused)

	h.tick(now)
	h.waitJobs()
	// Each cross-check has recorded its time, so neither is due again.
	h.tick(now.Add(time.Minute))
	h.waitJobs()

	got := startedAt(h.svc.started(kindCrossCheck))
	offset := now.Sub(t0)
	if want := want(entry(never, offset), entry(weekAgo, offset)); !slices.Equal(got, want) {
		t.Errorf("cross-checks started %v, want %v", got, want)
	}
}

func TestCrossCheckUsesARoutineSlot(t *testing.T) {
	h := newHarness(t)
	a := h.addMonitor("a.com", t0)
	b := h.addMonitor("b.com", t0)
	c := h.addMonitor("c.com", later)
	h.setActiveSince(c, t0.Add(-7*24*time.Hour))
	h.svc.block()

	h.tick(t0)
	h.svc.waitRunning(2)
	h.svc.unblock()
	h.waitJobs()
	h.tick(t0.Add(tickEvery))
	h.waitJobs()

	if got := startedAt(h.svc.started(kindRoutine)); !slices.Equal(got, want(entry(a, 0), entry(b, 0))) {
		t.Errorf("routine checks started %v, want monitors %d and %d at once", got, a, b)
	}
	if got := startedAt(h.svc.started(kindCrossCheck)); !slices.Equal(got, want(entry(c, tickEvery))) {
		t.Errorf("cross-checks started %v, want monitor %d's once a routine check returned", got, c)
	}
}

func TestCrossCheckKeepsTheSiteSpacing(t *testing.T) {
	h := newHarness(t)
	id := h.addMonitor("a.com", t0)
	h.setActiveSince(id, t0.Add(-7*24*time.Hour))

	for _, at := range []time.Duration{0, 5 * time.Second, 10 * time.Second} {
		h.tick(t0.Add(at))
		h.waitJobs()
	}

	if got := startedAt(h.svc.started(kindRoutine)); !slices.Equal(got, want(entry(id, 0))) {
		t.Errorf("routine checks started %v, want %v", got, want(entry(id, 0)))
	}
	if got := startedAt(h.svc.started(kindCrossCheck)); !slices.Equal(got, want(entry(id, 10*time.Second))) {
		t.Errorf("cross-checks started %v, want %v", got, want(entry(id, 10*time.Second)))
	}
}

func TestStaleAndBudgetChecksRunOnTheirIntervals(t *testing.T) {
	h := newHarness(t)

	for at := time.Duration(0); at <= 20*time.Minute; at += tickEvery {
		h.tick(t0.Add(at))
	}

	if h.svc.staleRuns != 4 {
		t.Errorf("checked for stale monitors %d times in 20 minutes, want 4", h.svc.staleRuns)
	}
	if h.alerts.checks != 20 {
		t.Errorf("checked the budget %d times in 20 minutes, want 20", h.alerts.checks)
	}
}

func TestRetentionDeletesOldUnchangedRoutineChecksDaily(t *testing.T) {
	h := newHarness(t)
	id := h.addMonitor("a.com", later)
	old := t0.Add(-31 * 24 * time.Hour)
	h.addCheck(id, "routine", "unchanged", old)
	nearly := h.addCheck(id, "routine", "unchanged", t0.Add(-29*24*time.Hour-time.Hour))
	changed := h.addCheck(id, "routine", "changed", old)
	transient := h.addCheck(id, "routine", "transient_error", old)
	crossCheck := h.addCheck(id, "crosscheck", "succeeded", old)

	h.tick(t0)
	kept := []int64{nearly, changed, transient, crossCheck}
	if got := h.checkIDs(id); !slices.Equal(got, kept) {
		t.Errorf("after the first tick, checks %v remain, want %v", got, kept)
	}

	// The nearly 30-day-old check turns 30 days old within the day, but retention runs once a day.
	h.tick(t0.Add(23 * time.Hour))
	if got := h.checkIDs(id); !slices.Equal(got, kept) {
		t.Errorf("23 hours later, checks %v remain, want %v", got, kept)
	}
	h.tick(t0.Add(24 * time.Hour))
	kept = []int64{changed, transient, crossCheck}
	if got := h.checkIDs(id); !slices.Equal(got, kept) {
		t.Errorf("a day later, checks %v remain, want %v", got, kept)
	}
}

func TestRecycleWaitsUntilNoJobRuns(t *testing.T) {
	h := newHarness(t)
	h.addMonitor("a.com", t0.Add(59*time.Minute))
	h.svc.block()

	h.tick(t0.Add(59 * time.Minute))
	h.svc.waitRunning(1)
	if got := h.br.recycled(); got != 0 {
		t.Fatalf("recycled %d times within the first hour, want 0", got)
	}
	h.tick(t0.Add(time.Hour))
	h.tick(t0.Add(time.Hour + 5*time.Second))
	if got := h.br.recycled(); got != 0 {
		t.Fatalf("recycled %d times while a check ran, want 0", got)
	}
	h.svc.unblock()
	h.waitJobs()
	h.tick(t0.Add(time.Hour + 10*time.Second))
	if got := h.br.recycled(); got != 1 {
		t.Fatalf("recycled %d times once idle, want 1", got)
	}
	h.tick(t0.Add(time.Hour + 15*time.Second))
	if got := h.br.recycled(); got != 1 {
		t.Fatalf("recycled %d times by the next tick, want still 1", got)
	}
	h.tick(t0.Add(2*time.Hour + 10*time.Second))
	if got := h.br.recycled(); got != 2 {
		t.Fatalf("recycled %d times an hour later, want 2", got)
	}
}

func TestRunRecoversBeforeItDispatches(t *testing.T) {
	h := newHarness(t)
	id := h.addMonitor("a.com", t0)
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan error, 1)
	go func() { done <- h.s.Run(ctx, h.svc) }()

	h.clock.ticks <- t0
	waitFor(t, func() bool { return len(h.svc.started(kindRoutine)) == 1 })
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}

	got := h.svc.eventLog()
	if want := []string{
		"recover",
		fmt.Sprintf("start routine %d", id),
		fmt.Sprintf("return routine %d", id),
	}; !slices.Equal(
		got,
		want,
	) {
		t.Errorf("events %q, want %q", got, want)
	}
	if h.clock.every != tickEvery {
		t.Errorf("ticks every %s, want %s", h.clock.every, tickEvery)
	}
}

func TestRunStopsWhenRecoveryFails(t *testing.T) {
	h := newHarness(t)
	h.addMonitor("a.com", t0)
	h.svc.recoverErr = errors.New("database is locked")
	done := make(chan error, 1)
	go func() { done <- h.s.Run(h.ctx, h.svc) }()

	err := waitRun(t, done)

	if !errors.Is(err, h.svc.recoverErr) {
		t.Errorf("Run returned %v, want the recovery's error", err)
	}
	if got := h.svc.eventLog(); !slices.Equal(got, []string{"recover"}) {
		t.Errorf("events %q, want only the recovery", got)
	}
}

func TestRunWaitsForRunningJobsAfterCancellation(t *testing.T) {
	h := newHarness(t)
	id := h.addMonitor("a.com", t0)
	h.svc.block()
	ctx, cancel := context.WithCancel(h.ctx)
	done := make(chan error, 1)
	go func() { done <- h.s.Run(ctx, h.svc) }()

	h.clock.ticks <- t0
	h.svc.waitRunning(1)
	cancel()
	if err := waitRun(t, done); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The job only returns once its ctx is cancelled, so Run returned after it.
	got := h.svc.eventLog()
	if len(got) == 0 || got[len(got)-1] != fmt.Sprintf("return routine %d", id) {
		t.Errorf("events %q, want the routine check to have returned before Run did", got)
	}
	if !errors.Is(h.svc.lastCtxErr, context.Canceled) {
		t.Errorf("the job's ctx ended with %v, want context.Canceled", h.svc.lastCtxErr)
	}
}

func waitRun(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(waitLimit):
		t.Fatal("Run didn't return")
		return nil
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCancelExplorationRemovesAQueuedJob(t *testing.T) {
	h := newHarness(t)
	cancelled := h.addMonitor("a.com", later)
	kept := h.addMonitor("b.com", later)
	h.s.Enqueue(explorationJob(cancelled, monitor.JobExplore, monitor.PriorityUser, "cancelled"))
	h.s.Enqueue(explorationJob(kept, monitor.JobExplore, monitor.PriorityUser, "kept"))

	if queued := h.s.CancelExploration(cancelled); !queued {
		t.Error("CancelExploration of a queued job reports that it wasn't queued")
	}
	h.tick(t0)
	h.waitJobs()
	// The monitor has nothing queued any more, so it can be queued again.
	h.s.Enqueue(explorationJob(cancelled, monitor.JobExplore, monitor.PriorityUser, "again"))
	h.tick(t0.Add(time.Minute))
	h.waitJobs()

	var reasons []string
	for _, c := range h.svc.started(kindExploration) {
		reasons = append(reasons, c.job.Reason)
	}
	if want := []string{"kept", "again"}; !slices.Equal(reasons, want) {
		t.Errorf("ran the jobs %q, want %q", reasons, want)
	}
}

func TestCancelExplorationCancelsTheRunningJobsContext(t *testing.T) {
	h := newHarness(t)
	running := h.addMonitor("a.com", later)
	other := h.addMonitor("b.com", later)
	h.svc.block()
	h.s.Enqueue(explorationJob(running, monitor.JobExplore, monitor.PriorityUser, ""))
	h.tick(t0)
	h.svc.waitRunning(1)

	// Another monitor's cancel leaves the running job alone.
	if queued := h.s.CancelExploration(other); queued {
		t.Error("CancelExploration of a monitor with no job reports a queued one")
	}
	time.Sleep(20 * time.Millisecond)
	h.svc.waitRunning(1)

	if queued := h.s.CancelExploration(running); queued {
		t.Error("CancelExploration of a running job reports a queued one")
	}
	h.waitJobs()
	if !errors.Is(h.svc.lastCtxErr, context.Canceled) {
		t.Errorf("the job's ctx ended with %v, want context.Canceled", h.svc.lastCtxErr)
	}

	// The worker is free again.
	h.svc.unblock()
	h.s.Enqueue(explorationJob(other, monitor.JobExplore, monitor.PriorityUser, ""))
	h.tick(t0.Add(time.Minute))
	h.waitJobs()
	if calls := h.svc.started(kindExploration); len(calls) != 2 || calls[1].monitorID != other {
		t.Errorf("explorations %v, want monitor %d's after the cancelled one", startedAt(calls), other)
	}
}
