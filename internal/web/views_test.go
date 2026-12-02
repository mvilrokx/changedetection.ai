package web

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"changedetection/internal/store/db"
	"changedetection/internal/web/components"
)

func metNull(met *bool) sql.NullBool {
	if met == nil {
		return sql.NullBool{}
	}
	return sql.NullBool{Bool: *met, Valid: true}
}

func TestVerdictShowsTheAnswerStateForEachStatus(t *testing.T) {
	for _, tt := range []struct {
		status string
		met    *bool
		want   components.Verdict
	}{
		{statusActive, new(true), components.Verdict{Met: components.MetYes}},
		{statusActive, new(false), components.Verdict{Met: components.MetNo}},
		{statusActive, nil, components.Verdict{Met: components.MetUnknown}},
		{statusRepairing, new(false), components.Verdict{Met: components.MetNo}},
		{statusPaused, new(true), components.Verdict{Met: components.MetYes, Note: "Last answer"}},
		// A broken monitor can't read the page, so its last answer may be wrong.
		{statusBroken, new(true), components.Verdict{Met: components.MetUnknown}},
		{statusExploring, nil, components.Verdict{Met: components.MetUnknown}},
		{statusExplorationFailed, nil, components.Verdict{Met: components.MetUnknown}},
		// Waiting for review is Claude's proposal, never a plain "No".
		{statusAwaitingConfirmation, new(false), components.Verdict{Met: components.MetNo, Proposed: true, Note: "Proposed"}},
		{statusAwaitingConfirmation, new(true), components.Verdict{Met: components.MetYes, Proposed: true, Note: "Proposed"}},
	} {
		got := verdictOf(db.Monitor{Status: tt.status, LastConditionMet: metNull(tt.met)})
		if got != tt.want {
			t.Errorf("%s, met %v: verdict %+v, want %+v", tt.status, tt.met, got, tt.want)
		}
	}
}

func TestHealthIsTheMostPressingStateOfTheMonitor(t *testing.T) {
	lastGood := ns(ts(t0.Add(-26 * time.Hour)))
	for _, tt := range []struct {
		name         string
		m            db.Monitor
		notifyFailed bool
		want         components.Health
	}{
		{"active", db.Monitor{Status: statusActive}, false, components.Health{Kind: "active", Label: "Active"}},
		{
			"muted",
			db.Monitor{Status: statusActive, Muted: true},
			false,
			components.Health{Kind: "active", Label: "Active", Detail: "Muted"},
		},
		{"paused", db.Monitor{Status: statusPaused}, false, components.Health{Kind: "paused", Label: "Paused"}},
		{
			"broken",
			db.Monitor{Status: statusBroken, Stale: true, LastSuccessAt: lastGood},
			true,
			components.Health{Kind: "broken", Label: "Broken", Detail: "Failing for 26 hours"},
		},
		{
			"broken, never good",
			db.Monitor{Status: statusBroken},
			false,
			components.Health{Kind: "broken", Label: "Broken", Detail: "Re-explore the page to fix it"},
		},
		{
			"waiting for review",
			db.Monitor{Status: statusAwaitingConfirmation},
			false,
			components.Health{Kind: "review", Label: "Waiting for review", Detail: "Check the answer to start"},
		},
		{
			"exploration failed",
			db.Monitor{Status: statusExplorationFailed},
			false,
			components.Health{Kind: "failed", Label: "Exploration failed", Detail: "Open it to see why"},
		},
		{
			"exploring",
			db.Monitor{Status: statusExploring},
			false,
			components.Health{Kind: "exploring", Label: "Exploring", Detail: "Claude is reading the page"},
		},
		{
			"repairing",
			db.Monitor{Status: statusRepairing},
			false,
			components.Health{Kind: "repairing", Label: "Repairing", Detail: "Claude is fixing how the app reads the page"},
		},
		{
			"stale beats a failed notification",
			db.Monitor{Status: statusActive, Stale: true, LastSuccessAt: lastGood},
			true,
			components.Health{Kind: "stale", Label: "Stale", Detail: "No good check for 26 hours"},
		},
		{
			"notification failed",
			db.Monitor{Status: statusActive},
			true,
			components.Health{Kind: "notify", Label: "Notification failed", Detail: "See its history"},
		},
	} {
		got, err := healthOf(tt.m, tt.notifyFailed, t0)
		if err != nil {
			t.Fatal(err)
		}
		if got != tt.want {
			t.Errorf("%s: health %+v, want %+v", tt.name, got, tt.want)
		}
	}
}

func TestNeedsYouCountsWhatOnlyThePersonCanSettle(t *testing.T) {
	for _, tt := range []struct {
		m            db.Monitor
		notifyFailed bool
		want         bool
	}{
		{db.Monitor{Status: statusActive}, false, false},
		{db.Monitor{Status: statusPaused}, false, false},
		{db.Monitor{Status: statusExploring}, false, false},
		{db.Monitor{Status: statusRepairing}, false, false},
		{db.Monitor{Status: statusBroken}, false, true},
		{db.Monitor{Status: statusExplorationFailed}, false, true},
		{db.Monitor{Status: statusAwaitingConfirmation}, false, true},
		{db.Monitor{Status: statusActive, Stale: true}, false, true},
		{db.Monitor{Status: statusActive}, true, true},
	} {
		if got := needsAttention(tt.m, tt.notifyFailed); got != tt.want {
			t.Errorf("%s, stale %t, notification failed %t: needs you %t, want %t",
				tt.m.Status, tt.m.Stale, tt.notifyFailed, got, tt.want)
		}
	}
}

// check is a finished check of kind with outcome, for the tally.
func check(kind, outcome string, met *bool) db.Check {
	return db.Check{
		Kind: kind, Outcome: ns(outcome), ConditionMet: metNull(met), FinishedAt: ns(ts(t0)),
	}
}

func TestTallyMarksEachFinishedCheckOldestFirst(t *testing.T) {
	crossCheckOK := check(kindCrosscheck, outcomeSucceeded, new(false))
	crossCheckOK.Error = ns("cross-check OK")
	newestFirst := []db.Check{
		{Kind: kindRoutine},
		check(kindRoutine, outcomeChanged, new(true)),
		check(kindRoutine, outcomeTransientError, nil),
		check(kindRoutine, outcomeRecipeFailure, nil),
		check(kindRoutine, outcomeChanged, new(false)),
		check(kindRepair, outcomeSucceeded, new(false)),
		crossCheckOK,
		check(kindRoutine, outcomeUnchanged, nil),
		check(kindRoutine, outcomeUnchanged, nil),
		check(kindExploration, outcomeSucceeded, new(false)),
	}
	got := tallyOf(newestFirst)
	want := []components.Mark{
		components.MarkChanged, components.MarkSame, components.MarkSame, components.MarkSame, components.MarkSame,
		components.MarkChanged, components.MarkFailed, components.MarkFailed, components.MarkMet,
	}
	if !slices.Equal(got.Marks, want) {
		t.Errorf("marks %v, want %v", got.Marks, want)
	}
	if wantLabel := "Last 9 checks: 4 with the same answer, 2 changed the answer, 1 met the condition, " +
		"2 failed"; got.Label != wantLabel {
		t.Errorf("label %q, want %q", got.Label, wantLabel)
	}
	if got := tallyOf(nil); len(got.Marks) != 0 || got.Label != "" {
		t.Errorf("no checks: tally %+v, want none", got)
	}
	if got := tallyOf(
		[]db.Check{check(kindRoutine, outcomeUnchanged, nil)},
	).Label; got != "Last check: 1 with the same answer" {
		t.Errorf("one check: label %q", got)
	}
}

func TestNeedsYouDetailSaysWhyInPlainWords(t *testing.T) {
	for _, tt := range []struct {
		kinds []string
		want  string
	}{
		{[]string{"broken", "review"}, "1 is broken and 1 is waiting for your review"},
		{
			[]string{"broken", "broken", "stale", "notify", "failed"},
			"2 are broken, 1 couldn't be explored, 1 is stale and 1 couldn't send a notification",
		},
		{[]string{"review", "review"}, "2 are waiting for your review"},
	} {
		if got := needYouDetail(tt.kinds); got != tt.want {
			t.Errorf("needYouDetail(%v) = %q, want %q", tt.kinds, got, tt.want)
		}
	}
}
