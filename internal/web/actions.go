package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"changedetection/internal/monitor"
	"changedetection/internal/spend"
)

const aiDisabledMessage = "AI features are off because ANTHROPIC_API_KEY isn't set. Add it to .env and restart the app."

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
			actionError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// create starts a monitor from the new-monitor form and sends the browser to its page.
func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form couldn't be read.", http.StatusBadRequest)
		return
	}
	id, err := s.actions.Create(r.Context(), r.PostForm.Get("question"), r.PostForm.Get("url"))
	if err != nil {
		actionError(w, r, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/monitors/%d", id), http.StatusSeeOther)
}

func (s *Server) editCondition(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		http.Error(w, noSuchMonitor, http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "The form couldn't be read.", http.StatusBadRequest)
		return
	}
	if err := s.actions.EditCondition(r.Context(), id, r.PostForm.Get("condition")); err != nil {
		actionError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
	{spend.ErrBudgetExhausted, http.StatusConflict, "This month's AI budget is used up. Raise it in Settings, or wait for next month."},
	{monitor.ErrEmptyQuestion, http.StatusBadRequest, "Enter a question."},
	{monitor.ErrEmptyCondition, http.StatusBadRequest, "Enter a condition."},
	{monitor.ErrInvalidURL, http.StatusBadRequest, "That URL can't be monitored. Use an http or https address with a domain name."},
	{monitor.ErrUnresolvableHost, http.StatusBadRequest, "That URL's host name doesn't resolve."},
	{monitor.ErrNonPublicHost, http.StatusBadRequest, "That URL's host has a private or local address, which monitors can't visit."},
	{monitor.ErrIntervalTooShort, http.StatusBadRequest, "The interval must be at least 5 minutes."},
	{monitor.ErrInvalidNotifyRule, http.StatusBadRequest, "Unknown notify rule."},
}

func actionError(w http.ResponseWriter, r *http.Request, err error) {
	for _, ref := range refusals {
		if errors.Is(err, ref.err) {
			slog.Info("web: refused an action", "method", r.Method, "path", r.URL.Path, "err", err)
			http.Error(w, ref.message, ref.status)
			return
		}
	}
	slog.Error("web: an action failed", "method", r.Method, "path", r.URL.Path, "err", err)
	http.Error(w, "Something went wrong. The app's log has the details.", http.StatusInternalServerError)
}
