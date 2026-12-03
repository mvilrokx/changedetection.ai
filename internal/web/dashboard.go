package web

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"changedetection/internal/auth"
	"changedetection/internal/store/db"
	"changedetection/internal/web/components"

	"github.com/a-h/templ"
)

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	p, err := s.page(r, "All questions", components.NavDashboard)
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

func (s *Server) page(r *http.Request, title string, nav components.NavItem) (components.Page, error) {
	banners, err := s.banners(r.Context())
	return components.Page{
		Title: title, Nav: nav, Banners: banners, Theme: theme(r), Account: auth.UserFrom(r.Context()).Email,
		CanLogOut: s.login.Mode() == auth.ModeOIDC,
	}, err
}

// theme is the theme the person picked, from its cookie: "light", "dark", or empty for the device's setting. The
// browser sends the cookie, so any other value counts as no choice.
func theme(r *http.Request) string {
	c, err := r.Cookie(components.ThemeCookie)
	if err != nil || (c.Value != "light" && c.Value != "dark") {
		return ""
	}
	return c.Value
}

// budgetWarnShare is the share of the monthly budget from which a banner warns about the spend.
const budgetWarnShare = 0.8

func (s *Server) banners(ctx context.Context) ([]components.Banner, error) {
	var banners []components.Banner
	if !s.health.AIEnabled() {
		banners = append(banners, components.Banner{Text: "AI features are off: ANTHROPIC_API_KEY isn't set. " +
			"Routine checks still run, but creating monitors, re-exploring and editing conditions need the key. " +
			"Add it to .env and run make up. In an LXC, add it to /etc/website-monitor/website-monitor.env and run systemctl restart website-monitor."})
	}
	if s.health.Browser() == BrowserUnreachable {
		banners = append(banners, components.Banner{Danger: true, Text: "The browser isn't reachable. " +
			"Checks wait for it and record an error meanwhile. The app keeps trying to connect."})
	}
	spent, budget, err := s.monthSpend(ctx)
	if err != nil {
		return nil, err
	}
	raise, more := "To carry on now, raise the budget in Settings.", "If you need more, raise the budget in Settings."
	if !auth.UserFrom(ctx).Admin {
		raise, more = "To carry on now, ask an admin to raise the budget.", "If you need more, ask an admin to raise it."
	}
	switch {
	case spent >= budget:
		banners = append(banners, components.Banner{Danger: true, Text: fmt.Sprintf(
			"This month's AI budget is used up: %s of %s. AI work, such as new questions and repairs, waits until "+
				"next month. Routine checks carry on. %s",
			money(spent), money(budget), raise)})
	case spent >= budgetWarnShare*budget:
		banners = append(banners, components.Banner{Text: fmt.Sprintf(
			"AI spend this month is %s of the %s budget. At the budget, AI work stops until next month, and "+
				"routine checks carry on. %s",
			money(spent), money(budget), more)})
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

// loadMonitors loads the monitors of the person in ctx.
func (s *Server) loadMonitors(ctx context.Context) (monitorSet, error) {
	monitors, err := s.store.ListOwnedMonitors(ctx, auth.UserFrom(ctx).ID)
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

// placeholders say why a row has no answer to show.
var placeholders = map[string]string{
	statusExploring:         "Claude is exploring the page…",
	statusExplorationFailed: "Claude couldn't answer the question. Open it to see why.",
	statusBroken:            "The app can't read the answer from the page any more.",
}

// beforeMonitoring are the statuses of a monitor whose checks haven't started.
var beforeMonitoring = []string{statusExploring, statusAwaitingConfirmation, statusExplorationFailed}

func (s *Server) row(ctx context.Context, m db.Monitor, notifyFailed bool) (components.Row, error) {
	now := s.clock.Now()
	health, err := healthOf(m, notifyFailed, now)
	if err != nil {
		return components.Row{}, err
	}
	r := components.Row{
		ID:          m.ID,
		Question:    m.Question,
		Site:        m.Site,
		Answer:      m.LastAnswer.String,
		Placeholder: placeholders[m.Status],
		Verdict:     verdictOf(m),
		Status:      m.Status,
		Health:      health,
		Attention:   needsAttention(m, notifyFailed),
		Schedule:    interval(m.IntervalMinutes.Int64),
		CanCheck:    canCheck(m),
		CanPause:    canPause(m),
		CanResume:   m.Status == statusPaused,
		CanCancel:   m.Status == statusExploring,
	}
	switch m.Status {
	case statusBroken, statusExploring, statusExplorationFailed:
		r.Answer = ""
	}
	if r.Placeholder == "" {
		r.Placeholder = "No answer yet."
	}
	switch m.Status {
	case statusBroken:
		r.Inline = components.InlineReexplore
	case statusAwaitingConfirmation, statusExplorationFailed:
		r.Inline = components.InlineReview
	}
	if m.Status == statusPaused || m.Status == statusBroken {
		r.Schedule = "not checking"
	}
	if slices.Contains(beforeMonitoring, m.Status) {
		r.Checked, r.Schedule = "No checks yet", ""
		return r, nil
	}
	checks, err := s.store.ListRecentChecks(ctx, db.ListRecentChecksParams{MonitorID: m.ID, Limit: tallySize})
	if err != nil {
		return r, fmt.Errorf("monitor %d: the recent checks: %w", m.ID, err)
	}
	r.Tally = tallyOf(checks)
	r.Checked, err = checkedText(checks, r.Tally, now)
	if err != nil {
		return r, fmt.Errorf("monitor %d: %w", m.ID, err)
	}
	return r, nil
}

// checkedText says when the newest of checks ran, or that the last few failed.
func checkedText(checks []db.Check, tally components.Tally, now time.Time) (string, error) {
	if len(checks) == 0 {
		return "No checks yet", nil
	}
	if !checks[0].FinishedAt.Valid {
		return "Checking now…", nil
	}
	failed := 0
	for i := len(tally.Marks) - 1; i >= 0 && tally.Marks[i] == components.MarkFailed; i-- {
		failed++
	}
	if failed > 1 {
		return fmt.Sprintf("Last %d checks failed", failed), nil
	}
	finished, err := parseTS(checks[0].FinishedAt.String)
	if err != nil {
		return "", fmt.Errorf("check %d: %w", checks[0].ID, err)
	}
	return ago(now.Sub(finished)), nil
}

func (s *Server) summary(ctx context.Context, set monitorSet) (components.Summary, error) {
	now := s.clock.Now()
	spent, budget, err := s.monthSpend(ctx)
	if err != nil {
		return components.Summary{}, err
	}
	sum := components.Summary{
		Total:     len(set.monitors),
		Spend:     money(spent),
		Budget:    money(budget),
		SpendHigh: spent >= budgetWarnShare*budget,
	}
	var needYou, met []string
	for _, m := range set.monitors {
		if needsAttention(m, set.notifyFailed[m.ID]) {
			var h components.Health
			h, err = healthOf(m, set.notifyFailed[m.ID], now)
			if err != nil {
				return sum, err
			}
			needYou = append(needYou, h.Kind)
		}
		if v := verdictOf(m); v.Met == components.MetYes && !v.Proposed {
			met = append(met, m.Question)
		}
		if m.Status == statusPaused {
			sum.Paused++
		}
	}
	sum.NeedYou, sum.NeedYouDetail = len(needYou), needYouDetail(needYou)
	sum.Met = len(met)
	if len(met) > 0 {
		sum.MetDetail = met[0]
	}
	if len(met) > 1 {
		sum.MetDetail += fmt.Sprintf(" and %d more", len(met)-1)
	}
	if sum.NextCheck, err = nextCheck(set.monitors, now); err != nil {
		return sum, err
	}
	return sum, nil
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
