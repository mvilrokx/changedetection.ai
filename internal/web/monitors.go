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
	s.render(w, r, components.NewMonitorPage(s.page("New monitor", components.NavNewMonitor)))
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
		s.log.ErrorContext(r.Context(), "web: load a monitor's page", "monitor", id, "err", err)
		http.Error(w, "The monitor couldn't be loaded. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	s.render(w, r, components.MonitorPage(s.page(v.Header.Question, components.NavNone), v))
}

var errMonitorGone = errors.New("web: the monitor doesn't exist")

// monitoringStatuses are those of a monitor that monitoring has started for.
var monitoringStatuses = []string{"active", "paused", "repairing", "broken"}

func (s *Server) loadMonitorView(ctx context.Context, id int64) (components.MonitorView, error) {
	m, err := s.store.GetMonitor(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return components.MonitorView{}, errMonitorGone
	}
	if err != nil {
		return components.MonitorView{}, fmt.Errorf("monitor %d: %w", id, err)
	}
	v := components.MonitorView{Header: monitorHeader(m)}
	switch m.Status {
	case "exploring":
		x, err := s.exploring(ctx, m)
		v.Exploring = &x
		return v, err
	case "awaiting_confirmation":
		p, err := s.proposal(ctx, m)
		v.Proposal = &p
		return v, err
	case "exploration_failed":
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

// latestCheck is the monitor's newest check of any kind; ok is false when it has none.
func (s *Server) latestCheck(ctx context.Context, monitorID int64) (c db.Check, ok bool, err error) {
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
	for _, st := range steps {
		at, err := parseTS(st.At)
		if err != nil {
			return x, fmt.Errorf("monitor %d: step %d: %w", m.ID, st.ID, err)
		}
		x.Feed.Steps = append(x.Feed.Steps, components.FeedStep{At: elapsed(at.Sub(started)), Text: st.Text})
	}
	cost, err := s.spend.CheckSpend(ctx, c.ID)
	if err != nil {
		return x, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	x.Cost = money(cost)
	return x, nil
}

// elapsed is d as minutes and seconds, like "1:05".
func elapsed(d time.Duration) string {
	return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60)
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
		CanCheck:     slices.Contains([]string{"active", "paused", "broken"}, m.Status),
		CanPause:     slices.Contains([]string{"active", "broken", "repairing"}, m.Status),
		CanResume:    m.Status == "paused",
		CanReexplore: slices.Contains([]string{"active", "paused", "broken"}, m.Status),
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

var checkKindLabels = map[string]string{
	"routine":     "Routine check",
	"exploration": "Exploration",
	"repair":      "Repair",
	"reexplore":   "Re-explore",
	"crosscheck":  "Weekly cross-check",
}

var outcomeLabels = map[string]string{
	"unchanged":       "No change",
	"changed":         "Changed",
	"recipe_failure":  "Recipe failed",
	"transient_error": "Error",
	"succeeded":       "Succeeded",
	"failed":          "Failed",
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
	case "paused":
		return "Paused: no scheduled checks.", nil
	case "broken":
		return "Broken: no scheduled checks until a re-explore fixes the recipe.", nil
	case "repairing":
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

// collapseKey groups items that the timeline shows as one entry while they follow each other: unchanged routine
// checks, and routine checks that failed for a transient reason. Other items have none.
func (it timelineItem) collapseKey() string {
	switch {
	case it.check == nil && it.notification == nil:
		return "unchanged"
	case it.check != nil && it.check.Kind == "routine" && it.check.Outcome.String == "transient_error":
		return "transient"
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

// timelineEntry describes run, which is one item or a run of items with the same collapse key, newest first.
func timelineEntry(run []timelineItem, now time.Time) (components.TimelineEntry, error) {
	newest, err := parseTS(run[0].at)
	if err != nil {
		return components.TimelineEntry{}, err
	}
	when := ago(now.Sub(newest))
	switch run[0].collapseKey() {
	case "unchanged":
		e := components.TimelineEntry{When: when, Tone: "quiet", Title: plural(len(run), "unchanged check")}
		if len(run) > 1 {
			oldest, err := parseTS(run[len(run)-1].at)
			if err != nil {
				return e, err
			}
			e.Detail = "The answer stayed the same for " + duration(newest.Sub(oldest)) + "."
		}
		return e, nil
	case "transient":
		e := components.TimelineEntry{
			When:  when,
			Tone:  "error",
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
	"routine":     "Checking now…",
	"exploration": "Exploring…",
	"repair":      "Repairing the recipe…",
	"reexplore":   "Re-exploring…",
	"crosscheck":  "Weekly cross-check running…",
}

func checkEntry(c db.Check, when string) components.TimelineEntry {
	e := components.TimelineEntry{When: when, Met: metOf(c.ConditionMet), Detail: c.Answer.String}
	if !c.FinishedAt.Valid {
		e.Title, e.Tone = runningTitles[c.Kind], "quiet"
		return e
	}
	reason, succeeded := c.Error.String, c.Outcome.String == "succeeded"
	switch {
	case c.Kind == "routine" && c.Outcome.String == "changed" && c.Answer.Valid:
		e.Title, e.Tone = "Answer changed", "change"
	case c.Kind == "routine" && c.Outcome.String == "changed":
		e.Title, e.Tone, e.Note = "Page changed, not judged yet", "error", reason
	case c.Kind == "routine" && c.Outcome.String == "recipe_failure":
		e.Title, e.Tone, e.Error = "Recipe failed", "error", reason
	case c.Kind == "exploration" && succeeded:
		e.Title, e.Tone = "Explored", "ok"
	case c.Kind == "repair" && succeeded:
		e.Title, e.Tone = "Recipe repaired", "ok"
	case c.Kind == "reexplore" && succeeded:
		e.Title, e.Tone, e.Note = "Re-explored", "ok", reason
	case c.Kind == "crosscheck" && reason == "cross-check OK":
		e.Title, e.Tone = "Weekly cross-check agreed", "ok"
	case c.Kind == "crosscheck" && succeeded:
		e.Title, e.Tone, e.Note = "Weekly cross-check disagreed", "change", "Claude re-explores the page to settle it."
	default:
		e.Title, e.Tone, e.Error = checkKindLabels[c.Kind]+" failed", "error", reason
	}
	return e
}

func notificationEntry(n db.Notification, when string) components.TimelineEntry {
	e := components.TimelineEntry{When: when, Detail: n.Message, Error: n.LastError.String}
	switch n.Status {
	case "sent":
		e.Title, e.Tone = "Notification sent", "ok"
	case "failed":
		e.Title, e.Tone = "Notification failed", "error"
	case "muted":
		e.Title, e.Tone = "Notification muted", "quiet"
	case "pending":
		e.Title, e.Tone = "Notification waiting to be sent", "quiet"
	}
	return e
}
