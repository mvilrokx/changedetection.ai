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

	"changedetection/internal/auth"
	"changedetection/internal/store/db"
	"changedetection/internal/web/components"
)

func (s *Server) newMonitor(w http.ResponseWriter, r *http.Request) {
	p, err := s.page(r, "Ask a question", components.NavNewMonitor)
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
	p, err := s.page(r, v.Header.Question, components.NavNone)
	if err != nil {
		s.pageError(w, r, "The monitor", err)
		return
	}
	s.render(w, r, components.MonitorPage(p, v))
}

var errMonitorGone = errors.New("web: the monitor doesn't exist")

// loadMonitorView loads monitor id, when it belongs to the person in ctx.
func (s *Server) loadMonitorView(ctx context.Context, id int64) (components.MonitorView, error) {
	m, err := s.store.GetOwnedMonitor(ctx, db.GetOwnedMonitorParams{ID: id, OwnerID: auth.UserFrom(ctx).ID})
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
	failed, err := s.store.ListMonitorsWithFailedNotifications(ctx)
	if err != nil {
		return components.MonitorView{}, fmt.Errorf("list the monitors with failed notifications: %w", err)
	}
	h, err := monitorHeader(m, slices.Contains(failed, m.ID), s.clock.Now())
	if err != nil {
		return components.MonitorView{}, err
	}
	v := components.MonitorView{Header: h}
	switch m.Status {
	case statusExploring:
		var x components.Exploring
		x, err = s.exploring(ctx, m)
		v.Exploring = &x
	case statusAwaitingConfirmation:
		var p components.Proposal
		p, err = s.proposal(ctx, m)
		v.Proposal = &p
	case statusExplorationFailed:
		var f components.Failure
		f, err = s.failure(ctx, m)
		v.Failure = &f
	default:
		var mon components.Monitoring
		mon, err = s.monitoring(ctx, m)
		v.Monitoring = &mon
	}
	return v, err
}

// metTitles say what each answer state means for the condition.
var metTitles = map[components.Met]string{
	components.MetYes:     "The condition is met",
	components.MetNo:      "The condition is not met",
	components.MetUnknown: "The condition hasn't been judged yet",
}

// monitorHeader is the question and the answer card's verdict: the answer state, what it means and how fresh it is.
func monitorHeader(m db.Monitor, notifyFailed bool, now time.Time) (components.MonitorHeader, error) {
	health, err := healthOf(m, notifyFailed, now)
	if err != nil {
		return components.MonitorHeader{}, err
	}
	h := components.MonitorHeader{
		ID: m.ID, Question: m.Question, Site: m.Site, StartURL: m.StartUrl, Status: m.Status,
		Verdict: verdictOf(m), Health: health,
	}
	switch m.Status {
	case statusExploring:
		h.Title, h.Detail = "No answer yet", "Claude is exploring the page to find it."
		return h, nil
	case statusAwaitingConfirmation:
		h.Title, h.Detail, h.Answer = "Claude's proposed answer", "Check it, then start monitoring.", m.LastAnswer.String
		return h, nil
	case statusExplorationFailed:
		h.Title = "Claude couldn't answer the question"
		return h, nil
	}
	h.Title, h.Answer = metTitles[h.Verdict.Met], m.LastAnswer.String
	if m.Status == statusBroken {
		h.Title, h.AnswerLabel = "The app can't read the answer", "Last known answer"
	}
	if m.LastSuccessAt.Valid {
		at, err := parseTS(m.LastSuccessAt.String)
		if err != nil {
			return h, fmt.Errorf("monitor %d: the last success: %w", m.ID, err)
		}
		h.Detail = "Last confirmed " + ago(now.Sub(at))
	}
	return h, nil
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
		ID: m.ID, Condition: m.Condition.String, IntervalMinutes: m.IntervalMinutes.Int64,
		IntervalReason: m.IntervalReason.String, Extract: m.LastExtract.String,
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
		Broken:       m.Status == statusBroken,
		CanCheck:     canCheck(m),
		CanPause:     canPause(m),
		CanResume:    m.Status == statusPaused,
		CanReexplore: slices.Contains([]string{statusActive, statusPaused, statusBroken}, m.Status),
	}
	var err error
	if mon.Timeline, err = s.timeline(ctx, m.ID, now); err != nil {
		return mon, err
	}
	c, ok, err := s.latestCheck(ctx, m.ID)
	if err != nil {
		return mon, err
	}
	if mon.LastCheck, err = lastCheckOf(c, ok, now); err != nil {
		return mon, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	mon.Facts.Schedule = interval(m.IntervalMinutes.Int64)
	if mon.Facts.NextCheck, err = nextCheckFact(m, now); err != nil {
		return mon, err
	}
	cost, err := s.spend.MonitorMonthSpend(ctx, m.ID, now)
	if err != nil {
		return mon, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	mon.Facts.Cost = money(cost)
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

// The tones of the last check's outcome, which style it.
const (
	lastSame    = "same"
	lastChanged = "changed"
	lastMet     = "met"
	lastFailed  = "failed"
	lastWarn    = "warn"
	lastRunning = "running"

	failedOutcome = "Failed"
)

// failedSummaries say what failed, for each kind of check but the routine one.
var failedSummaries = map[string]string{
	kindExploration: "Claude couldn't explore the page.",
	kindRepair:      "Claude couldn't repair how the app reads the page.",
	kindReexplore:   "Claude couldn't explore the page again.",
	kindCrosscheck:  "The weekly cross-check couldn't run.",
}

// lastCheckOf describes the monitor's newest check, c, in plain words. ok is false when the monitor has none.
func lastCheckOf(c db.Check, ok bool, now time.Time) (components.LastCheck, error) {
	if !ok {
		return components.LastCheck{Summary: "No checks yet. The first one runs at the next check time."}, nil
	}
	started, err := parseTS(c.StartedAt)
	if err != nil {
		return components.LastCheck{}, fmt.Errorf("check %d: %w", c.ID, err)
	}
	kind := checkKindLabels[c.Kind]
	if !c.FinishedAt.Valid {
		return components.LastCheck{
			Tone: lastRunning, Outcome: "Running", Summary: "The check is running now.",
			Meta: kind + ", started " + ago(now.Sub(started)),
		}, nil
	}
	finished, err := parseTS(c.FinishedAt.String)
	if err != nil {
		return components.LastCheck{}, fmt.Errorf("check %d: %w", c.ID, err)
	}
	l := components.LastCheck{
		Meta:   fmt.Sprintf("%s, %s, took %s", kind, ago(now.Sub(started)), duration(finished.Sub(started))),
		Answer: c.Answer.String,
		Error:  c.Error.String,
	}
	met := c.ConditionMet.Valid && c.ConditionMet.Bool
	switch outcome := c.Outcome.String; {
	case outcome == outcomeUnchanged:
		l.Tone, l.Outcome, l.Summary = lastSame, "Same answer", "The answer hasn't changed."
	case outcome == outcomeChanged && c.Answer.Valid && met:
		l.Tone, l.Outcome, l.Summary = lastMet, "Condition met", "The answer changed, and the condition is met."
	case outcome == outcomeChanged && c.Answer.Valid:
		l.Tone, l.Outcome, l.Summary = lastChanged, "Answer changed", "The answer changed."
	case outcome == outcomeChanged:
		l.Tone, l.Outcome = lastWarn, "Not judged"
		l.Summary = "The page changed, but Claude couldn't judge the new answer yet."
	case outcome == outcomeRecipeFailure:
		l.Tone, l.Outcome = lastFailed, failedOutcome
		l.Summary = "The app couldn't find the answer on the page. If this happens a few times in a row, Claude " +
			"repairs how the app reads it."
	case outcome == outcomeTransientError:
		l.Tone, l.Outcome = lastFailed, failedOutcome
		l.Summary = "The check couldn't load the page. This is usually temporary, so the app tries again at the " +
			"next check."
	case c.Kind == kindCrosscheck && c.Error.String == crossCheckAgreed:
		l.Tone, l.Outcome, l.Error = lastSame, "Agreed", ""
		l.Summary = "Claude's weekly cross-check agreed with the app's answer."
	case c.Kind == kindCrosscheck && outcome == outcomeSucceeded:
		l.Tone, l.Outcome = lastWarn, "Disagreed"
		l.Summary = "Claude's weekly cross-check found a different answer, so Claude explores the page again."
	case c.Kind == kindRepair && outcome == outcomeSucceeded:
		l.Tone, l.Outcome, l.Summary = lastSame, "Repaired", "Claude repaired how the app reads the page."
	case c.Kind == kindReexplore && outcome == outcomeSucceeded:
		l.Tone, l.Outcome, l.Summary = lastChanged, "Answer found", "Claude explored the page again and found the answer."
	case outcome == outcomeSucceeded:
		l.Tone, l.Outcome, l.Summary = lastChanged, "Answer found", "Claude explored the page and found the answer."
	default:
		l.Tone, l.Outcome, l.Summary = lastFailed, failedOutcome, failedSummaries[c.Kind]
	}
	return l, nil
}

// nextCheckFact says when the monitor's next routine check runs, or why none is scheduled.
func nextCheckFact(m db.Monitor, now time.Time) (string, error) {
	if m.CheckRequested == 1 {
		return "Now, as you asked", nil
	}
	switch m.Status {
	case statusPaused:
		return "Not while paused", nil
	case statusBroken:
		return "None until a re-explore", nil
	case statusRepairing:
		return "After the repair", nil
	}
	if !m.NextCheckAt.Valid {
		return "Not scheduled", nil
	}
	next, err := parseTS(m.NextCheckAt.String)
	if err != nil {
		return "", fmt.Errorf("monitor %d: the next check: %w", m.ID, err)
	}
	if !next.After(now) {
		return "Due now", nil
	}
	return "in " + duration(next.Sub(now)), nil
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
		e := components.TimelineEntry{When: when, Tone: toneQuiet, Icon: "equal", Title: sameAnswerChecks(len(run))}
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
			Icon:  "warn",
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

func sameAnswerChecks(n int) string {
	if n == 1 {
		return "1 check with the same answer"
	}
	return fmt.Sprintf("%d checks with the same answer", n)
}

// toneIcons are the icons of the timeline's tones.
var toneIcons = map[string]string{toneChange: "change", toneOK: "check", toneError: "warn", toneQuiet: "equal"}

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
		e.Title, e.Tone, e.Icon = runningTitles[c.Kind], toneQuiet, "spinner"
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
		e.Title, e.Tone = "Claude explored the page", toneOK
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
	e.Icon = toneIcons[e.Tone]
	return e
}

func notificationEntry(n db.Notification, when string) components.TimelineEntry {
	e := components.TimelineEntry{When: when, Icon: "bell", Detail: n.Message, Error: n.LastError.String}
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
