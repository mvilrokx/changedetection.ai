package web

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"changedetection/internal/store/db"
	"changedetection/internal/web/components"

	"github.com/a-h/templ"
)

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	p, err := s.page(r.Context(), "All questions", components.NavDashboard)
	if err != nil {
		s.pageError(w, r, "The dashboard", err)
		return
	}
	d, err := s.loadDashboard(r.Context())
	if err != nil {
		s.pageError(w, r, "The dashboard", err)
		return
	}
	s.render(w, r, components.DashboardPage(p, d))
}

// pageError logs why what couldn't be loaded, and answers 500 with a message that names it.
func (s *Server) pageError(w http.ResponseWriter, r *http.Request, what string, err error) {
	s.log.ErrorContext(r.Context(), "web: load a page", "path", r.URL.Path, "err", err)
	http.Error(w, what+" couldn't be loaded. The app's log has the details.", http.StatusInternalServerError)
}

func (s *Server) page(ctx context.Context, title string, nav components.NavItem) (components.Page, error) {
	banners, err := s.banners(ctx)
	return components.Page{Title: title, Nav: nav, Banners: banners}, err
}

// budgetWarnShare is the share of the monthly budget from which a banner warns about the spend.
const budgetWarnShare = 0.8

func (s *Server) banners(ctx context.Context) ([]components.Banner, error) {
	var banners []components.Banner
	if !s.health.AIEnabled() {
		banners = append(banners, components.Banner{Text: "AI features are off: ANTHROPIC_API_KEY isn't set. " +
			"Routine checks still run, but creating monitors, re-exploring and editing conditions need the key. " +
			"Add it to .env and run make up."})
	}
	if s.health.Browser() == BrowserUnreachable {
		banners = append(banners, components.Banner{Danger: true, Text: "The browser isn't reachable. " +
			"Checks wait for it and record an error meanwhile. The app keeps trying to connect."})
	}
	spent, budget, err := s.monthSpend(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case spent >= budget:
		banners = append(banners, components.Banner{Danger: true, Text: fmt.Sprintf(
			"This month's AI budget is used up: %s of %s. AI work, such as new questions and repairs, waits until "+
				"next month. Routine checks carry on. To carry on now, raise the budget in Settings.",
			money(spent), money(budget))})
	case spent >= budgetWarnShare*budget:
		banners = append(banners, components.Banner{Text: fmt.Sprintf(
			"AI spend this month is %s of the %s budget. At the budget, AI work stops until next month, and "+
				"routine checks carry on. If you need more, raise the budget in Settings.",
			money(spent), money(budget))})
	}
	return banners, nil
}

// monthSpend is this month's AI spend and the monthly budget, in dollars.
func (s *Server) monthSpend(ctx context.Context) (float64, float64, error) {
	spent, err := s.spend.MonthSpend(ctx, s.clock.Now())
	if err != nil {
		return 0, 0, fmt.Errorf("this month's spend: %w", err)
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("the budget: %w", err)
	}
	return spent, settings.MonthlyBudgetUsd, nil
}

// monitorSet is the store's monitors with what the dashboard needs to know about all of them.
type monitorSet struct {
	monitors     []db.Monitor
	notifyFailed map[int64]bool
}

func (s *Server) loadMonitors(ctx context.Context) (monitorSet, error) {
	monitors, err := s.store.ListMonitors(ctx)
	if err != nil {
		return monitorSet{}, fmt.Errorf("list the monitors: %w", err)
	}
	failed, err := s.store.ListMonitorsWithFailedNotifications(ctx)
	if err != nil {
		return monitorSet{}, fmt.Errorf("list the monitors with failed notifications: %w", err)
	}
	set := monitorSet{monitors: monitors, notifyFailed: map[int64]bool{}}
	for _, id := range failed {
		set.notifyFailed[id] = true
	}
	return set, nil
}

func (set monitorSet) find(id int64) (db.Monitor, bool) {
	i := slices.IndexFunc(set.monitors, func(m db.Monitor) bool { return m.ID == id })
	if i < 0 {
		return db.Monitor{}, false
	}
	return set.monitors[i], true
}

func (s *Server) loadDashboard(ctx context.Context) (components.Dashboard, error) {
	set, err := s.loadMonitors(ctx)
	if err != nil {
		return components.Dashboard{}, err
	}
	rows, err := s.rows(ctx, set)
	if err != nil {
		return components.Dashboard{}, err
	}
	summary, err := s.summary(ctx, set)
	if err != nil {
		return components.Dashboard{}, err
	}
	return components.Dashboard{Summary: summary, Rows: rows}, nil
}

func (s *Server) rows(ctx context.Context, set monitorSet) ([]components.Row, error) {
	rows := make([]components.Row, 0, len(set.monitors))
	for _, m := range set.monitors {
		r, err := s.row(ctx, m, set.notifyFailed[m.ID])
		if err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	return rows, nil
}

// The monitor statuses, as the store holds them.
const (
	statusExploring            = "exploring"
	statusAwaitingConfirmation = "awaiting_confirmation"
	statusExplorationFailed    = "exploration_failed"
	statusActive               = "active"
	statusPaused               = "paused"
	statusRepairing            = "repairing"
	statusBroken               = "broken"
)

var statusLabels = map[string]string{
	statusExploring:            "Exploring",
	statusAwaitingConfirmation: "Awaiting confirmation",
	statusExplorationFailed:    "Exploration failed",
	statusActive:               "Active",
	statusPaused:               "Paused",
	statusRepairing:            "Repairing",
	statusBroken:               "Broken",
}

// statusOrder is the order of the summary's counts.
var statusOrder = []string{
	statusActive,
	statusPaused,
	statusBroken,
	statusRepairing,
	statusExploring,
	statusAwaitingConfirmation,
	statusExplorationFailed,
}

var placeholders = map[string]string{
	statusExploring:            "Claude is exploring the page…",
	statusAwaitingConfirmation: "Waiting for you to confirm.",
	statusExplorationFailed:    "The exploration failed. Open the monitor to see why.",
}

func (s *Server) row(ctx context.Context, m db.Monitor, notifyFailed bool) (components.Row, error) {
	checked, err := s.checked(ctx, m.ID)
	if err != nil {
		return components.Row{}, err
	}
	r := components.Row{
		ID:           m.ID,
		Question:     m.Question,
		Site:         m.Site,
		Answer:       m.LastAnswer.String,
		Placeholder:  placeholders[m.Status],
		Status:       m.Status,
		StatusLabel:  statusLabels[m.Status],
		Stale:        m.Stale,
		NotifyFailed: notifyFailed,
		Attention:    needsAttention(m, notifyFailed),
		Checked:      checked,
		Interval:     interval(m.IntervalMinutes.Int64),
		CanCheck:     slices.Contains([]string{statusActive, statusPaused, statusBroken}, m.Status),
		CanPause:     slices.Contains([]string{statusActive, statusBroken, statusRepairing}, m.Status),
		CanResume:    m.Status == statusPaused,
	}
	if r.Placeholder == "" {
		r.Placeholder = "No answer yet."
	}
	if m.LastConditionMet.Valid {
		r.Met = components.MetNo
		if m.LastConditionMet.Bool {
			r.Met = components.MetYes
		}
	}
	return r, nil
}

func needsAttention(m db.Monitor, notifyFailed bool) bool {
	return m.Status == statusBroken || m.Status == statusExplorationFailed || m.Stale || notifyFailed
}

// checked says when the monitor's latest check ran, of any kind.
func (s *Server) checked(ctx context.Context, monitorID int64) (string, error) {
	checks, err := s.store.ListRecentChecks(ctx, db.ListRecentChecksParams{MonitorID: monitorID, Limit: 1})
	if err != nil {
		return "", fmt.Errorf("monitor %d: the latest check: %w", monitorID, err)
	}
	if len(checks) == 0 {
		return "never checked", nil
	}
	if !checks[0].FinishedAt.Valid {
		return "checking now…", nil
	}
	finished, err := parseTS(checks[0].FinishedAt.String)
	if err != nil {
		return "", fmt.Errorf("monitor %d: check %d: %w", monitorID, checks[0].ID, err)
	}
	return "checked " + ago(s.clock.Now().Sub(finished)), nil
}

func (s *Server) summary(ctx context.Context, set monitorSet) (components.Summary, error) {
	now := s.clock.Now()
	spent, err := s.spend.MonthSpend(ctx, now)
	if err != nil {
		return components.Summary{}, fmt.Errorf("this month's spend: %w", err)
	}
	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		return components.Summary{}, fmt.Errorf("the budget: %w", err)
	}
	counts := map[string]int{}
	attention := 0
	for _, m := range set.monitors {
		counts[m.Status]++
		if needsAttention(m, set.notifyFailed[m.ID]) {
			attention++
		}
	}
	var parts []string
	for _, status := range statusOrder {
		if counts[status] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[status], strings.ToLower(statusLabels[status])))
		}
	}
	next, err := nextCheck(set.monitors, now)
	if err != nil {
		return components.Summary{}, err
	}
	browser, browserOK := map[BrowserState]string{
		BrowserConnecting:  "Connecting",
		BrowserConnected:   "Connected",
		BrowserUnreachable: "Unreachable",
	}[s.health.Browser()], s.health.Browser() != BrowserUnreachable
	return components.Summary{
		Total:     len(set.monitors),
		Counts:    strings.Join(parts, " · "),
		Attention: attention,
		Spend:     fmt.Sprintf("$%.2f of $%.2f", spent, settings.MonthlyBudgetUsd),
		SpendHigh: spent >= 0.8*settings.MonthlyBudgetUsd,
		Browser:   browser,
		BrowserOK: browserOK,
		NextCheck: next,
	}, nil
}

// nextCheck says when the scheduler will next pick up a routine check.
func nextCheck(monitors []db.Monitor, now time.Time) (string, error) {
	var next time.Time
	for _, m := range monitors {
		if m.CheckRequested == 1 {
			return "now", nil
		}
		if m.Status != statusActive || !m.NextCheckAt.Valid {
			continue
		}
		t, err := parseTS(m.NextCheckAt.String)
		if err != nil {
			return "", fmt.Errorf("monitor %d: the next check: %w", m.ID, err)
		}
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	switch {
	case next.IsZero():
		return "none scheduled", nil
	case !next.After(now):
		return "due now", nil
	}
	return "in " + duration(next.Sub(now)), nil
}

func parseTS(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }

func ago(d time.Duration) string {
	if d < 5*time.Second {
		return "just now"
	}
	return duration(d) + " ago"
}

const (
	hoursPerDay    = 24
	minutesPerHour = 60
	minutesPerDay  = hoursPerDay * minutesPerHour
)

// duration is d in its largest whole unit, such as "40 sec", "3 min", "26 hours" or "5 days".
func duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d sec", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 2*time.Hour:
		return "1 hour"
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/hoursPerDay))
}

func interval(minutes int64) string {
	switch {
	case minutes == 0:
		return ""
	case minutes == minutesPerDay:
		return "every day"
	case minutes%minutesPerDay == 0:
		return fmt.Sprintf("every %d days", minutes/minutesPerDay)
	case minutes == minutesPerHour:
		return "every hour"
	case minutes%minutesPerHour == 0:
		return fmt.Sprintf("every %d hours", minutes/minutesPerHour)
	}
	return fmt.Sprintf("every %d min", minutes)
}

// render renders c in full before writing, so a failure can still answer 500.
func (s *Server) render(w http.ResponseWriter, r *http.Request, c templ.Component) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		s.log.ErrorContext(r.Context(), "web: render a page", "path", r.URL.Path, "err", err)
		http.Error(w, "The page couldn't be rendered. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := buf.WriteTo(w); err != nil {
		s.log.WarnContext(r.Context(), "web: send a page", "path", r.URL.Path, "err", err)
	}
}
