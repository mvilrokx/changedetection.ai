package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"changedetection/internal/store/db"
	"changedetection/internal/web/components"
)

func (s *Server) newMonitor(w http.ResponseWriter, r *http.Request) {
	p, err := s.page(r.Context(), "Ask a question", components.NavNewMonitor)
	if err != nil {
		s.pageError(w, r, "The page", err)
		return
	}
	s.render(w, r, components.NewMonitorPage(p))
}

func (s *Server) monitorPage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.Error(w, noSuchMonitor, http.StatusNotFound)
		return
	}
	v, err := s.loadMonitorView(r.Context(), id)
	if errors.Is(err, errMonitorGone) {
		http.Error(w, noSuchMonitor, http.StatusNotFound)
		return
	}
	if err != nil {
		s.pageError(w, r, "The monitor", err)
		return
	}
	p, err := s.page(r.Context(), v.Header.Question, components.NavNone)
	if err != nil {
		s.pageError(w, r, "The monitor", err)
		return
	}
	s.render(w, r, components.MonitorPage(p, v))
}

var errMonitorGone = errors.New("web: the monitor doesn't exist")

// monitoringStatuses are those of a monitor that monitoring has started for.
var monitoringStatuses = []string{statusActive, statusPaused, statusRepairing, statusBroken}

func (s *Server) loadMonitorView(ctx context.Context, id int64) (components.MonitorView, error) {
	m, err := s.store.GetMonitor(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return components.MonitorView{}, errMonitorGone
	}
	if err != nil {
		return components.MonitorView{}, fmt.Errorf("monitor %d: %w", id, err)
	}
	return s.monitorView(ctx, m)
}

// monitorView is m's header and the part of its page that its status shows.
func (s *Server) monitorView(ctx context.Context, m db.Monitor) (components.MonitorView, error) {
	v := components.MonitorView{Header: monitorHeader(m)}
	switch m.Status {
	case statusExploring:
		x, err := s.exploring(ctx, m)
		v.Exploring = &x
		return v, err
	case statusAwaitingConfirmation:
		p, err := s.proposal(ctx, m)
		v.Proposal = &p
		return v, err
	case statusExplorationFailed:
		f, err := s.failure(ctx, m)
		v.Failure = &f
		return v, err
	}
	mon, err := s.monitoring(ctx, m)
	v.Monitoring = &mon
	return v, err
}

func monitorHeader(m db.Monitor) components.MonitorHeader {
	h := components.MonitorHeader{
		ID: m.ID, Question: m.Question, Site: m.Site, StartURL: m.StartUrl, Status: m.Status,
		StatusLabel: statusLabels[m.Status], Stale: m.Stale,
	}
	if slices.Contains(monitoringStatuses, m.Status) {
		h.Met, h.Answer, h.Condition = metOf(m.LastConditionMet), m.LastAnswer.String, m.Condition.String
	}
	return h
}

func metOf(b sql.NullBool) components.Met {
	switch {
	case !b.Valid:
		return components.MetUnknown
	case b.Bool:
		return components.MetYes
	}
	return components.MetNo
}

func money(usd float64) string { return fmt.Sprintf("$%.2f", usd) }

// latestCheck is the monitor's newest check of any kind, and false when it has none.
func (s *Server) latestCheck(ctx context.Context, monitorID int64) (db.Check, bool, error) {
	checks, err := s.store.ListRecentChecks(ctx, db.ListRecentChecksParams{MonitorID: monitorID, Limit: 1})
	if err != nil {
		return db.Check{}, false, fmt.Errorf("monitor %d: the latest check: %w", monitorID, err)
	}
	if len(checks) == 0 {
		return db.Check{}, false, nil
	}
	return checks[0], true, nil
}

func (s *Server) exploring(ctx context.Context, m db.Monitor) (components.Exploring, error) {
	x := components.Exploring{ID: m.ID, Cost: money(0)}
	c, ok, err := s.latestCheck(ctx, m.ID)
	if err != nil {
		return x, err
	}
	// Until its job starts, the exploration has no check, and a retried one's monitor still has the failed one.
	if !ok || c.FinishedAt.Valid {
		x.Feed.Queued = true
		return x, nil
	}
	started, err := parseTS(c.StartedAt)
	if err != nil {
		return x, fmt.Errorf("monitor %d: check %d: %w", m.ID, c.ID, err)
	}
	steps, err := s.store.ListSteps(ctx, c.ID)
	if err != nil {
		return x, fmt.Errorf("monitor %d: the steps of check %d: %w", m.ID, c.ID, err)
	}
	if x.Feed.Steps, err = feedSteps(steps, started); err != nil {
		return x, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	cost, err := s.spend.CheckSpend(ctx, c.ID)
	if err != nil {
		return x, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	x.Cost = money(cost)
	return x, nil
}

// feedSteps are the exploration's steps as its feed shows them, each at its time since the exploration started.
func feedSteps(steps []db.Step, started time.Time) ([]components.FeedStep, error) {
	var feed []components.FeedStep
	for _, st := range steps {
		at, err := parseTS(st.At)
		if err != nil {
			return nil, fmt.Errorf("step %d: %w", st.ID, err)
		}
		feed = append(feed, components.FeedStep{At: elapsed(at.Sub(started)), Text: st.Text})
	}
	return feed, nil
}

const secondsPerMinute = 60

// elapsed is d as minutes and seconds, like "1:05".
func elapsed(d time.Duration) string {
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%secondsPerMinute)
}

func (s *Server) proposal(ctx context.Context, m db.Monitor) (components.Proposal, error) {
	p := components.Proposal{
		ID: m.ID, Answer: m.LastAnswer.String, Met: metOf(m.LastConditionMet), Condition: m.Condition.String,
		IntervalMinutes: m.IntervalMinutes.Int64, IntervalReason: m.IntervalReason.String,
	}
	recipe, err := s.store.GetCurrentRecipe(ctx, m.ID)
	if err != nil {
		return p, fmt.Errorf("monitor %d: the proposed recipe: %w", m.ID, err)
	}
	p.RecipeURL, p.RecipeJS = recipe.Url, recipe.ExtractJs
	c, ok, err := s.latestCheck(ctx, m.ID)
	if err != nil {
		return p, err
	}
	if ok && c.ScreenshotPath.Valid {
		p.ScreenshotURL = fmt.Sprintf("/monitors/%d/screenshot?check=%d", m.ID, c.ID)
	}
	return p, nil
}

func (s *Server) failure(ctx context.Context, m db.Monitor) (components.Failure, error) {
	c, _, err := s.latestCheck(ctx, m.ID)
	if err != nil {
		return components.Failure{}, err
	}
	return components.Failure{ID: m.ID, Reason: failureReason(c.Error.String)}, nil
}

// failureReason turns why an exploration failed, as the explorer or the restart recovery recorded it, into a sentence.
func failureReason(raw string) string {
	switch raw {
	case "cancelled":
		return "The exploration was cancelled."
	case "app restarted":
		return "The app restarted during the exploration."
	}
	return "Claude couldn't answer the question: " + strings.TrimSuffix(raw, ".") + "."
}

func (s *Server) monitoring(ctx context.Context, m db.Monitor) (components.Monitoring, error) {
	now := s.clock.Now()
	mon := components.Monitoring{
		ID:        m.ID,
		Condition: m.Condition.String,
		Settings: components.MonitorSettings{
			ID: m.ID, IntervalMinutes: m.IntervalMinutes.Int64, NotifyRule: m.NotifyRule, Muted: m.Muted,
			OverrideURLs: m.NotifyOverrideUrls.String,
		},
		CanCheck:     slices.Contains([]string{statusActive, statusPaused, statusBroken}, m.Status),
		CanPause:     slices.Contains([]string{statusActive, statusBroken, statusRepairing}, m.Status),
		CanResume:    m.Status == statusPaused,
		CanReexplore: slices.Contains([]string{statusActive, statusPaused, statusBroken}, m.Status),
	}
	var err error
	if mon.Timeline, err = s.timeline(ctx, m.ID, now); err != nil {
		return mon, err
	}
	if mon.LastCheck, err = s.lastCheck(ctx, m, now); err != nil {
		return mon, err
	}
	cost, err := s.spend.MonitorMonthSpend(ctx, m.ID, now)
	if err != nil {
		return mon, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	mon.Cost = money(cost)
	return mon, nil
}

// The kinds of check.
const (
	kindRoutine     = "routine"
	kindExploration = "exploration"
	kindRepair      = "repair"
	kindReexplore   = "reexplore"
	kindCrosscheck  = "crosscheck"
)

var checkKindLabels = map[string]string{
	kindRoutine:     "Routine check",
	kindExploration: "Exploration",
	kindRepair:      "Repair",
	kindReexplore:   "Re-explore",
	kindCrosscheck:  "Weekly cross-check",
}

// The outcomes of a finished check.
const (
	outcomeUnchanged      = "unchanged"
	outcomeChanged        = "changed"
	outcomeRecipeFailure  = "recipe_failure"
	outcomeTransientError = "transient_error"
	outcomeSucceeded      = "succeeded"
	outcomeFailed         = "failed"
)

var outcomeLabels = map[string]string{
	outcomeUnchanged:      "No change",
	outcomeChanged:        "Changed",
	outcomeRecipeFailure:  "Recipe failed",
	outcomeTransientError: "Error",
	outcomeSucceeded:      "Succeeded",
	outcomeFailed:         "Failed",
}

func (s *Server) lastCheck(ctx context.Context, m db.Monitor, now time.Time) (components.LastCheck, error) {
	l := components.LastCheck{}
	next, err := nextCheckText(m, now)
	if err != nil {
		return l, err
	}
	l.Next = next
	c, ok, err := s.latestCheck(ctx, m.ID)
	if err != nil || !ok {
		l.Summary = "Never checked"
		return l, err
	}
	started, err := parseTS(c.StartedAt)
	if err != nil {
		return l, fmt.Errorf("monitor %d: check %d: %w", m.ID, c.ID, err)
	}
	parts := []string{checkKindLabels[c.Kind], ago(now.Sub(started))}
	if c.FinishedAt.Valid {
		finished, err := parseTS(c.FinishedAt.String)
		if err != nil {
			return l, fmt.Errorf("monitor %d: check %d: %w", m.ID, c.ID, err)
		}
		parts = append(parts, "took "+duration(finished.Sub(started)), outcomeLabels[c.Outcome.String])
	} else {
		parts = append(parts, "running now")
	}
	l.Summary = strings.Join(parts, " · ")
	l.Answer, l.Error = c.Answer.String, c.Error.String
	return l, nil
}

// nextCheckText says when the monitor's next routine check runs, or why none is scheduled.
func nextCheckText(m db.Monitor, now time.Time) (string, error) {
	if m.CheckRequested == 1 {
		return "Next check: now, as you asked.", nil
	}
	switch m.Status {
	case statusPaused:
		return "Paused: no scheduled checks.", nil
	case statusBroken:
		return "Broken: no scheduled checks until a re-explore fixes the recipe.", nil
	case statusRepairing:
		return "Claude is repairing the recipe.", nil
	}
	if !m.NextCheckAt.Valid {
		return "", nil
	}
	next, err := parseTS(m.NextCheckAt.String)
	if err != nil {
		return "", fmt.Errorf("monitor %d: the next check: %w", m.ID, err)
	}
	if !next.After(now) {
		return "Next check: due now.", nil
	}
	return "Next check in " + duration(next.Sub(now)) + ".", nil
}

// timelineSize is about how many entries the timeline shows.
const timelineSize = 50

// timelineItem is a check or a notification; with neither, it is an unchanged routine check, which the store gives
// only the time of.
type timelineItem struct {
	at           string
	check        *db.Check
	notification *db.Notification
}

// The collapse keys.
const (
	collapseUnchanged = "unchanged"
	collapseTransient = "transient"
)

// collapseKey groups items that the timeline shows as one entry while they follow each other. These are unchanged
// routine checks, and routine checks that failed for a transient reason. Other items have none.
func (it timelineItem) collapseKey() string {
	switch {
	case it.check == nil && it.notification == nil:
		return collapseUnchanged
	case it.check != nil && it.check.Kind == kindRoutine && it.check.Outcome.String == outcomeTransientError:
		return collapseTransient
	}
	return ""
}

// timeline is what happened to the monitor, newest first: every check but the unchanged routine ones, which it
// counts, and every notification.
func (s *Server) timeline(ctx context.Context, monitorID int64, now time.Time) ([]components.TimelineEntry, error) {
	checks, err := s.store.ListNotableChecks(ctx, db.ListNotableChecksParams{MonitorID: monitorID, Limit: timelineSize})
	if err != nil {
		return nil, fmt.Errorf("monitor %d: the timeline's checks: %w", monitorID, err)
	}
	// Unchanged checks older than the oldest check shown fall outside the timeline.
	since := ""
	if len(checks) == timelineSize {
		since = checks[len(checks)-1].StartedAt
	}
	unchanged, err := s.store.ListUnchangedCheckTimes(
		ctx,
		db.ListUnchangedCheckTimesParams{MonitorID: monitorID, Since: since},
	)
	if err != nil {
		return nil, fmt.Errorf("monitor %d: the timeline's unchanged checks: %w", monitorID, err)
	}
	notifications, err := s.store.ListMonitorNotifications(ctx, sql.NullInt64{Int64: monitorID, Valid: true})
	if err != nil {
		return nil, fmt.Errorf("monitor %d: the timeline's notifications: %w", monitorID, err)
	}

	items := make([]timelineItem, 0, len(checks)+len(unchanged)+len(notifications))
	for i := len(notifications) - 1; i >= 0; i-- {
		items = append(items, timelineItem{at: notifications[i].CreatedAt, notification: &notifications[i]})
	}
	for i := range checks {
		items = append(items, timelineItem{at: checks[i].StartedAt, check: &checks[i]})
	}
	for _, at := range unchanged {
		items = append(items, timelineItem{at: at})
	}
	// Newest first. A notification made in the same second as its check goes above it, since it came after.
	slices.SortStableFunc(items, func(a, b timelineItem) int { return strings.Compare(b.at, a.at) })

	var entries []components.TimelineEntry
	for i := 0; i < len(items) && len(entries) < timelineSize; {
		j := i + 1
		if key := items[i].collapseKey(); key != "" {
			for j < len(items) && items[j].collapseKey() == key {
				j++
			}
		}
		e, err := timelineEntry(items[i:j], now)
		if err != nil {
			return nil, fmt.Errorf("monitor %d: %w", monitorID, err)
		}
		entries = append(entries, e)
		i = j
	}
	return entries, nil
}

// The tones of a timeline entry, which style it.
const (
	toneChange = "change"
	toneOK     = "ok"
	toneError  = "error"
	toneQuiet  = "quiet"
)

// timelineEntry describes run, which is one item or a run of items with the same collapse key, newest first.
func timelineEntry(run []timelineItem, now time.Time) (components.TimelineEntry, error) {
	newest, err := parseTS(run[0].at)
	if err != nil {
		return components.TimelineEntry{}, err
	}
	when := ago(now.Sub(newest))
	switch run[0].collapseKey() {
	case collapseUnchanged:
		e := components.TimelineEntry{When: when, Tone: toneQuiet, Title: plural(len(run), "unchanged check")}
		if len(run) > 1 {
			oldest, err := parseTS(run[len(run)-1].at)
			if err != nil {
				return e, err
			}
			e.Detail = "The answer stayed the same for " + duration(newest.Sub(oldest)) + "."
		}
		return e, nil
	case collapseTransient:
		e := components.TimelineEntry{
			When:  when,
			Tone:  toneError,
			Title: "Check failed",
			Error: run[0].check.Error.String,
		}
		if len(run) > 1 {
			e.Title = fmt.Sprintf("%d checks failed", len(run))
			e.Note = "The latest error is below. Errors like this don't count toward a repair."
		}
		return e, nil
	}
	if n := run[0].notification; n != nil {
		return notificationEntry(*n, when), nil
	}
	return checkEntry(*run[0].check, when), nil
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

var runningTitles = map[string]string{
	kindRoutine:     "Checking now…",
	kindExploration: "Exploring…",
	kindRepair:      "Repairing the recipe…",
	kindReexplore:   "Re-exploring…",
	kindCrosscheck:  "Weekly cross-check running…",
}

func checkEntry(c db.Check, when string) components.TimelineEntry {
	e := components.TimelineEntry{When: when, Met: metOf(c.ConditionMet), Detail: c.Answer.String}
	if !c.FinishedAt.Valid {
		e.Title, e.Tone = runningTitles[c.Kind], toneQuiet
		return e
	}
	reason, succeeded := c.Error.String, c.Outcome.String == outcomeSucceeded
	switch {
	case c.Kind == kindRoutine && c.Outcome.String == outcomeChanged && c.Answer.Valid:
		e.Title, e.Tone = "Answer changed", toneChange
	case c.Kind == kindRoutine && c.Outcome.String == outcomeChanged:
		e.Title, e.Tone, e.Note = "Page changed, not judged yet", toneError, reason
	case c.Kind == kindRoutine && c.Outcome.String == outcomeRecipeFailure:
		e.Title, e.Tone, e.Error = "Recipe failed", toneError, reason
	case c.Kind == kindExploration && succeeded:
		e.Title, e.Tone = "Explored", toneOK
	case c.Kind == kindRepair && succeeded:
		e.Title, e.Tone = "Recipe repaired", toneOK
	case c.Kind == kindReexplore && succeeded:
		e.Title, e.Tone, e.Note = "Re-explored", toneOK, reason
	case c.Kind == kindCrosscheck && reason == "cross-check OK":
		e.Title, e.Tone = "Weekly cross-check agreed", toneOK
	case c.Kind == kindCrosscheck && succeeded:
		e.Title, e.Tone, e.Note = "Weekly cross-check disagreed", toneChange, "Claude re-explores the page to settle it."
	default:
		e.Title, e.Tone, e.Error = checkKindLabels[c.Kind]+" failed", toneError, reason
	}
	return e
}

func notificationEntry(n db.Notification, when string) components.TimelineEntry {
	e := components.TimelineEntry{When: when, Detail: n.Message, Error: n.LastError.String}
	switch n.Status {
	case "sent":
		e.Title, e.Tone = "Notification sent", toneOK
	case "failed":
		e.Title, e.Tone = "Notification failed", toneError
	case "muted":
		e.Title, e.Tone = "Notification muted", toneQuiet
	case "pending":
		e.Title, e.Tone = "Notification waiting to be sent", toneQuiet
	}
	return e
}
