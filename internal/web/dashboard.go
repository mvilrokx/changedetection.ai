package web

import (
	"bytes"
	"log/slog"
	"net/http"

	"github.com/a-h/templ"

	"changedetection/internal/web/components"
)

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, components.DashboardPage(s.page("Dashboard", components.NavDashboard)))
}

func (s *Server) page(title string, nav components.NavItem) components.Page {
	return components.Page{Title: title, Nav: nav, Banners: s.banners()}
}

func (s *Server) banners() []components.Banner {
	var banners []components.Banner
	if !s.health.AIEnabled() {
		banners = append(banners, components.Banner{Text: "AI features are off: ANTHROPIC_API_KEY isn't set. " +
			"Routine checks still run, but creating monitors, re-exploring and editing conditions need the key. " +
			"Add it to .env and restart the app."})
	}
	if s.health.Browser() == BrowserUnreachable {
		banners = append(banners, components.Banner{Text: "The browser isn't reachable. " +
			"Checks wait for it and record an error meanwhile. The app keeps trying to connect."})
	}
	return banners
}

// render renders c in full before writing, so a failure can still answer 500.
func (s *Server) render(w http.ResponseWriter, r *http.Request, c templ.Component) {
	var buf bytes.Buffer
	if err := c.Render(r.Context(), &buf); err != nil {
		slog.Error("web: render a page", "path", r.URL.Path, "err", err)
		http.Error(w, "The page couldn't be rendered. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if _, err := buf.WriteTo(w); err != nil {
		slog.Warn("web: send a page", "path", r.URL.Path, "err", err)
	}
}
