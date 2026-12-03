package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"changedetection/internal/auth"
	"changedetection/internal/monitor"
	"changedetection/internal/notify"
	"changedetection/internal/spend"
	"changedetection/internal/web/components"

	"github.com/starfederation/datastar-go/datastar"
)

const aiDisabledMessage = "AI features are off because ANTHROPIC_API_KEY isn't set. Add it to .env and run make up. " +
	"In an LXC, add it to /etc/website-monitor/website-monitor.env and run systemctl restart website-monitor."

// requireAI answers 409 when the app runs without an API key, before next can start anything that needs Claude.
func (s *Server) requireAI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.health.AIEnabled() {
			http.Error(w, aiDisabledMessage, http.StatusConflict)
			return
		}
		next(w, r)
	}
}

// action runs one of the person's actions on the monitor in the path. The change itself reaches every open page
// through its stream, so success is 204.
func (s *Server) action(do func(Actions, context.Context, int64) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(r)
		if !ok {
			http.Error(w, noSuchMonitor, http.StatusNotFound)
			return
		}
		if err := do(s.actions, r.Context(), id); err != nil {
			s.actionError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// newMonitorSignals are the signals the new-monitor form posts.
type newMonitorSignals struct {
	Question string `json:"question"`
	URL      string `json:"url"`
}

// create starts a monitor from the new-monitor form and sends the browser to its page. Datastar doesn't follow an
// HTTP redirect from @post, so the redirect is an SSE event.
func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var sig newMonitorSignals
	if err := datastar.ReadSignals(r, &sig); err != nil {
		http.Error(w, "The form couldn't be read.", http.StatusBadRequest)
		return
	}
	id, err := s.actions.Create(r.Context(), auth.UserFrom(r.Context()).ID, sig.Question, sig.URL)
	if err != nil {
		s.formRefusal(w, r, "new-monitor-message", err)
		return
	}
	if err := datastar.NewSSE(w, r).Redirect(fmt.Sprintf("/monitors/%d", id)); err != nil {
		s.log.WarnContext(r.Context(), "web: send the new monitor's redirect", "monitor", id, "err", err)
	}
}

const intervalNotANumber = "Enter the interval in whole minutes."

// confirm starts monitoring with the condition and interval from the confirm form. On success the stream replaces the
// page's body, so the answer is 204.
func (s *Server) confirm(w http.ResponseWriter, r *http.Request) {
	id, ok := formRequest(w, r)
	if !ok {
		return
	}
	interval, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("interval")))
	if err != nil {
		s.formMessage(w, r, "confirm-message", intervalNotANumber, false)
		return
	}
	if err := s.actions.Confirm(r.Context(), id, r.PostForm.Get("condition"), interval); err != nil {
		s.formRefusal(w, r, "confirm-message", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updateMonitorSettings(w http.ResponseWriter, r *http.Request) {
	id, ok := formRequest(w, r)
	if !ok {
		return
	}
	interval, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("interval")))
	if err != nil {
		s.formMessage(w, r, "settings-message", intervalNotANumber, false)
		return
	}
	urls, problem := notificationURLs(r.PostForm.Get("override_urls"))
	if problem != "" {
		s.formMessage(w, r, "settings-message", problem, false)
		return
	}
	if err := s.actions.UpdateSettings(r.Context(), id, interval, r.PostForm.Get("notify_rule"),
		r.PostForm.Get("muted") == "on", strings.Join(urls, "\n")); err != nil {
		s.formRefusal(w, r, "settings-message", err)
		return
	}
	s.formMessage(w, r, "settings-message", "Saved.", true)
}

// notificationURLs returns the URLs in a one-per-line text field, and a problem that names the first line that
// shoutrrr can't use. The problem is empty when every line is fine.
func notificationURLs(text string) ([]string, string) {
	var urls []string
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if err := notify.ValidateURL(line); err != nil {
			return nil, fmt.Sprintf("Line %d: %s.", i+1, strings.TrimPrefix(err.Error(), "notify: "))
		}
		urls = append(urls, line)
	}
	return urls, ""
}

// editCondition stores a new condition, which Claude judges the last answer against. On success it shows the new
// condition and closes the form. The service trims the condition as it stores it, so the page shows it trimmed.
func (s *Server) editCondition(w http.ResponseWriter, r *http.Request) {
	id, ok := formRequest(w, r)
	if !ok {
		return
	}
	condition := r.PostForm.Get("condition")
	if err := s.actions.EditCondition(r.Context(), id, condition); err != nil {
		s.formRefusal(w, r, "condition-message", err)
		return
	}
	condition = strings.TrimSpace(condition)
	sse := datastar.NewSSE(w, r)
	err := patch(
		r.Context(),
		sse,
		components.ConditionText(condition),
		components.ConditionForm(id, condition),
		components.FormMessage(
			"condition-message",
			"Saved. Claude checked the last answer against it, without notifying.",
			true,
		),
	)
	if err == nil {
		err = sse.MarshalAndPatchSignals(map[string]bool{"_editCondition": false})
	}
	if err != nil {
		s.log.WarnContext(r.Context(), "web: send the saved condition", "monitor", id, "err", err)
	}
}

// formRequest reads the monitor ID and the form of a form's request, and answers the request itself when either is
// bad.
func formRequest(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, ok := pathID(r)
	if !ok {
		http.Error(w, noSuchMonitor, http.StatusNotFound)
		return 0, false
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form couldn't be read.", http.StatusBadRequest)
		return 0, false
	}
	return id, true
}

// formMessage answers a form's request by showing text in the form's message element, id. It is an SSE patch in a 200
// response, because Datastar ignores the body of any other status.
func (s *Server) formMessage(w http.ResponseWriter, r *http.Request, id, text string, ok bool) {
	if err := patch(r.Context(), datastar.NewSSE(w, r), components.FormMessage(id, text, ok)); err != nil {
		s.log.WarnContext(r.Context(), "web: send a form's message", "path", r.URL.Path, "err", err)
	}
}

// formRefusal shows why the service refused a form's action next to the form. An error with no message for the
// person answers 500, which the page's toast reports.
func (s *Server) formRefusal(w http.ResponseWriter, r *http.Request, id string, err error) {
	for _, ref := range refusals {
		if errors.Is(err, ref.err) {
			s.log.InfoContext(r.Context(), "web: refused a form", "path", r.URL.Path, "err", err)
			s.formMessage(w, r, id, ref.message, false)
			return
		}
	}
	s.actionError(w, r, err)
}

// pathID is the {id} in the path, which must be a positive integer.
func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

const noSuchMonitor = "That monitor doesn't exist any more."

// refusals map the service's errors to a status and a short message for the person.
var refusals = []struct {
	err     error
	status  int
	message string
}{
	{monitor.ErrNotFound, http.StatusNotFound, noSuchMonitor},
	{monitor.ErrWrongStatus, http.StatusConflict, "That isn't possible in the monitor's current status."},
	{
		spend.ErrBudgetExhausted,
		http.StatusConflict,
		"This month's AI budget is used up. Raise it in Settings, or wait for next month.",
	},
	{monitor.ErrEmptyQuestion, http.StatusBadRequest, "Enter a question."},
	{monitor.ErrEmptyCondition, http.StatusBadRequest, "Enter a condition."},
	{
		monitor.ErrInvalidURL,
		http.StatusBadRequest,
		"That URL can't be monitored. Use an http or https address with a domain name.",
	},
	{monitor.ErrUnresolvableHost, http.StatusBadRequest, "That URL's host name doesn't resolve."},
	{
		monitor.ErrNonPublicHost,
		http.StatusBadRequest,
		"That URL's host has a private or local address, which monitors can't visit.",
	},
	{monitor.ErrIntervalTooShort, http.StatusBadRequest, "The interval must be at least 5 minutes."},
	{monitor.ErrInvalidNotifyRule, http.StatusBadRequest, "Unknown notify rule."},
}

func (s *Server) actionError(w http.ResponseWriter, r *http.Request, err error) {
	for _, ref := range refusals {
		if errors.Is(err, ref.err) {
			s.log.InfoContext(r.Context(), "web: refused an action", "method", r.Method, "path", r.URL.Path, "err", err)
			http.Error(w, ref.message, ref.status)
			return
		}
	}
	s.log.ErrorContext(r.Context(), "web: an action failed", "method", r.Method, "path", r.URL.Path, "err", err)
	http.Error(w, "Something went wrong. The app's log has the details.", http.StatusInternalServerError)
}
