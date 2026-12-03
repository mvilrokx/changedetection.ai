package web

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"changedetection/internal/auth"
	"changedetection/internal/notify"
	"changedetection/internal/release"
	"changedetection/internal/store/db"
	"changedetection/internal/web/components"

	"github.com/starfederation/datastar-go/datastar"
)

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	me := auth.UserFrom(r.Context())
	user, err := s.store.GetUser(r.Context(), me.ID)
	if err != nil {
		s.pageError(w, r, "The settings", err)
		return
	}
	settings, err := s.store.GetSettings(r.Context())
	if err != nil {
		s.pageError(w, r, "The settings", err)
		return
	}
	spent, err := s.spend.MonthSpend(r.Context(), s.clock.Now())
	if err != nil {
		s.pageError(w, r, "The settings", err)
		return
	}
	p, err := s.page(r, "Settings", components.NavSettings)
	if err != nil {
		s.pageError(w, r, "The settings", err)
		return
	}
	newer, newerURL := s.release.Newer(), ""
	if newer != "" {
		newerURL = "https://github.com/" + release.Repo + "/releases/tag/" + newer
	}
	s.render(w, r, components.SettingsPage(p, components.SettingsView{
		DefaultURLs:   user.DefaultNotifyUrls,
		Targets:       testTargets(notify.SplitURLs(user.DefaultNotifyUrls)),
		Budget:        strconv.FormatFloat(settings.MonthlyBudgetUsd, 'f', 2, 64),
		Spent:         money(spent),
		CanEditBudget: me.Admin,
		APIKeySet:     s.health.AIEnabled(),
		Version:       s.release.Version(),
		Newer:         newer,
		NewerURL:      newerURL,
	}))
}

func testTargets(urls []string) []components.TestTarget {
	targets := make([]components.TestTarget, len(urls))
	for i, u := range urls {
		targets[i] = components.TestTarget{Index: i, Label: notify.Redact(u, []string{u})}
	}
	return targets
}

const budgetProblem = "Enter a monthly budget above $0, such as 10."

// saveSettings stores the person's default notification URLs, each checked with shoutrrr, and, for an admin, the
// monthly budget. The answer also replaces the Send test list, which follows the saved URLs.
func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form couldn't be read.", http.StatusBadRequest)
		return
	}
	me := auth.UserFrom(r.Context())
	if _, ok := r.PostForm["budget"]; ok && !me.Admin {
		http.Error(w, "Only an admin can change the budget.", http.StatusForbidden)
		return
	}
	urls, problem := notificationURLs(r.PostForm.Get("default_urls"))
	if problem != "" {
		s.formMessage(w, r, "app-settings-message", problem, false)
		return
	}
	var budget float64
	if me.Admin {
		var err error
		budget, err = strconv.ParseFloat(strings.TrimSpace(r.PostForm.Get("budget")), 64)
		if err != nil || !(budget > 0) || math.IsInf(budget, 1) {
			s.formMessage(w, r, "app-settings-message", budgetProblem, false)
			return
		}
	}
	err := s.store.UpdateUserNotifyURLs(r.Context(), db.UpdateUserNotifyURLsParams{
		DefaultNotifyUrls: strings.Join(urls, "\n"), ID: me.ID,
	})
	if err == nil && me.Admin {
		err = s.store.UpdateBudget(r.Context(), budget)
	}
	if err != nil {
		s.log.ErrorContext(r.Context(), "web: save the settings", "err", err)
		http.Error(w, "The settings couldn't be saved. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	if err := patch(r.Context(), datastar.NewSSE(w, r), components.FormMessage("app-settings-message", "Saved.", true),
		components.NotifyTests(testTargets(urls))); err != nil {
		s.log.WarnContext(r.Context(), "web: send the saved settings", "err", err)
	}
}

// sendTest sends a test message to the saved default URL at the form's index, and shows the outcome next to it. The
// notifier redacts its error.
func (s *Server) sendTest(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form couldn't be read.", http.StatusBadRequest)
		return
	}
	index, err := strconv.Atoi(r.PostForm.Get("index"))
	if err != nil || index < 0 {
		http.Error(w, "The form has no URL to test.", http.StatusBadRequest)
		return
	}
	id := fmt.Sprintf("test-result-%d", index)
	url, err := s.savedURL(r.Context(), index)
	if err != nil {
		s.log.ErrorContext(r.Context(), "web: read the default notification URLs", "err", err)
		http.Error(w, "The settings couldn't be read. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	if url == "" {
		s.formMessage(w, r, id, "That URL isn't saved any more. Reload the page.", false)
		return
	}
	if err := s.notifier.SendTest(r.Context(), url); err != nil {
		s.log.InfoContext(r.Context(), "web: a test notification failed", "index", index, "err", err)
		s.formMessage(w, r, id, "Failed: "+err.Error(), false)
		return
	}
	s.formMessage(w, r, id, "Sent.", true)
}

// savedURL is the person's saved default URL at index, or "" when there are fewer.
func (s *Server) savedURL(ctx context.Context, index int) (string, error) {
	user, err := s.store.GetUser(ctx, auth.UserFrom(ctx).ID)
	if err != nil {
		return "", err
	}
	urls := notify.SplitURLs(user.DefaultNotifyUrls)
	if index >= len(urls) {
		return "", nil
	}
	return urls[index], nil
}
