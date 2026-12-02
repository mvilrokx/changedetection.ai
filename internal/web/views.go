package web

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"changedetection/internal/store/db"
	"changedetection/internal/web/components"
)

// verdictOf is the answer state that the dashboard and the monitor's page show for m.
func verdictOf(m db.Monitor) components.Verdict {
	switch m.Status {
	case statusExploring, statusExplorationFailed, statusBroken:
		// A broken monitor can't read the page any more, so its last answer may no longer hold.
		return components.Verdict{Met: components.MetUnknown}
	case statusAwaitingConfirmation:
		return components.Verdict{Met: metOf(m.LastConditionMet), Proposed: true, Note: "Proposed"}
	case statusPaused:
		return components.Verdict{Met: metOf(m.LastConditionMet), Note: "Last answer"}
	}
	return components.Verdict{Met: metOf(m.LastConditionMet)}
}

// needsAttention says whether m waits for something only the person can do.
func needsAttention(m db.Monitor, notifyFailed bool) bool {
	return m.Status == statusBroken || m.Status == statusExplorationFailed || m.Status == statusAwaitingConfirmation ||
		m.Stale || notifyFailed
}

// healthOf is m's most pressing state. What needs the person comes first: broken, a failed exploration, a review, stale
// and then a failed notification.
func healthOf(m db.Monitor, notifyFailed bool, now time.Time) (components.Health, error) {
	switch m.Status {
	case statusBroken:
		h := components.Health{Kind: components.HealthBroken, Label: "Broken", Detail: "Re-explore the page to fix it"}
		return sinceLastGood(h, "Failing for ", m, now)
	case statusExplorationFailed:
		return components.Health{
			Kind:   components.HealthFailed,
			Label:  "Exploration failed",
			Detail: "Open it to see why",
		}, nil
	case statusAwaitingConfirmation:
		return components.Health{
			Kind: components.HealthReview, Label: "Waiting for review", Detail: "Check the answer to start",
		}, nil
	case statusExploring:
		return components.Health{
			Kind: components.HealthExploring, Label: "Exploring", Detail: "Claude is reading the page",
		}, nil
	}
	switch {
	case m.Stale:
		h := components.Health{Kind: components.HealthStale, Label: "Stale", Detail: "No good check yet"}
		return sinceLastGood(h, "No good check for ", m, now)
	case notifyFailed:
		return components.Health{
			Kind: components.HealthNotifyFailed, Label: "Notification failed", Detail: "See its history",
		}, nil
	case m.Status == statusRepairing:
		return components.Health{
			Kind: components.HealthRepairing, Label: "Repairing", Detail: "Claude is fixing how the app reads the page",
		}, nil
	}
	h := components.Health{Kind: components.HealthActive, Label: "Active"}
	if m.Status == statusPaused {
		h = components.Health{Kind: components.HealthPaused, Label: "Paused"}
	}
	if m.Muted {
		h.Detail = "Muted"
	}
	return h, nil
}

// sinceLastGood sets h's detail to prefix and the time since m's last check succeeded, if one ever did.
func sinceLastGood(h components.Health, prefix string, m db.Monitor, now time.Time) (components.Health, error) {
	if !m.LastSuccessAt.Valid {
		return h, nil
	}
	at, err := parseTS(m.LastSuccessAt.String)
	if err != nil {
		return h, fmt.Errorf("monitor %d: the last success: %w", m.ID, err)
	}
	h.Detail = prefix + duration(now.Sub(at))
	return h, nil
}

// tallySize is how many recent checks a row's tally strip shows.
const tallySize = 24

// tallyOf marks each finished check in checks, which are newest first, and returns the marks oldest first.
func tallyOf(checks []db.Check) components.Tally {
	var marks []components.Mark
	for _, c := range slices.Backward(checks) {
		if c.FinishedAt.Valid {
			marks = append(marks, markOf(c))
		}
	}
	if len(marks) == 0 {
		return components.Tally{}
	}
	var parts []string
	for _, p := range []struct {
		mark components.Mark
		says string
	}{
		{components.MarkSame, "with the same answer"},
		{components.MarkChanged, "changed the answer"},
		{components.MarkMet, "met the condition"},
		{components.MarkFailed, "failed"},
	} {
		if n := countOf(marks, p.mark); n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, p.says))
		}
	}
	label := fmt.Sprintf("Last %d checks: ", len(marks))
	if len(marks) == 1 {
		label = "Last check: "
	}
	return components.Tally{Marks: marks, Label: label + strings.Join(parts, ", ")}
}

func countOf(marks []components.Mark, mark components.Mark) int {
	n := 0
	for _, m := range marks {
		if m == mark {
			n++
		}
	}
	return n
}

// markOf says what a finished check did: kept the answer, changed it, met the condition or failed.
func markOf(c db.Check) components.Mark {
	switch c.Outcome.String {
	case outcomeUnchanged:
		return components.MarkSame
	case outcomeRecipeFailure, outcomeTransientError, outcomeFailed:
		return components.MarkFailed
	}
	newAnswer := c.Outcome.String == outcomeChanged || c.Kind == kindExploration || c.Kind == kindReexplore ||
		c.Kind == kindCrosscheck && c.Error.String != crossCheckAgreed
	switch {
	case !newAnswer:
		return components.MarkSame
	case c.ConditionMet.Valid && c.ConditionMet.Bool:
		return components.MarkMet
	}
	return components.MarkChanged
}

// crossCheckAgreed is what a weekly cross-check that agreed with the recipe records as its reason.
const crossCheckAgreed = "cross-check OK"

// needYouReasons say why monitors need the person, by the kind of their health, in the order the summary lists them.
var needYouReasons = []struct {
	kind, one, many string
}{
	{components.HealthBroken, "is broken", "are broken"},
	{components.HealthFailed, "couldn't be explored", "couldn't be explored"},
	{components.HealthReview, "is waiting for your review", "are waiting for your review"},
	{components.HealthStale, "is stale", "are stale"},
	{components.HealthNotifyFailed, "couldn't send a notification", "couldn't send a notification"},
}

// needYouDetail says why the monitors with these health kinds need the person, like "1 is broken and 1 is waiting
// for your review".
func needYouDetail(kinds []string) string {
	var parts []string
	for _, r := range needYouReasons {
		n := 0
		for _, k := range kinds {
			if k == r.kind {
				n++
			}
		}
		switch {
		case n == 1:
			parts = append(parts, "1 "+r.one)
		case n > 1:
			parts = append(parts, fmt.Sprintf("%d %s", n, r.many))
		}
	}
	return joinAnd(parts)
}

// joinAnd joins parts like "a, b and c".
func joinAnd(parts []string) string {
	switch len(parts) {
	case 0:
		return ""
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// canCheck, canPause and canResume say which of the person's controls m's status allows, as the service does.
func canCheck(m db.Monitor) bool {
	return slices.Contains([]string{statusActive, statusPaused, statusBroken}, m.Status)
}

func canPause(m db.Monitor) bool {
	return slices.Contains([]string{statusActive, statusBroken, statusRepairing}, m.Status)
}
