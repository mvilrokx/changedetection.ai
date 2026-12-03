package web

import (
	"bytes"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"changedetection/internal/auth"
	"changedetection/internal/store/db"
	"changedetection/internal/web/components"
)

// withLogin runs next with the request's user in its context. The static files and the login's own pages need nobody
// logged in. Without a session, a page sends the person to log in, and a Datastar request, which can't follow a login,
// gets 401.
func (s *Server) withLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/static/") || strings.HasPrefix(r.URL.Path, "/auth/") {
			next.ServeHTTP(w, r)
			return
		}
		u, err := s.login.Identify(r)
		var refusal *auth.RefusalError
		switch {
		case err == nil:
			next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), u)))
		case errors.Is(err, auth.ErrNotLoggedIn) && r.Method == http.MethodGet && r.Header.Get("Datastar-Request") == "":
			// The login starts at the public URL, so its cookie is there when the login server sends the person back.
			login := s.login.PublicURL().JoinPath("/auth/login")
			login.RawQuery = url.Values{"next": {r.URL.RequestURI()}}.Encode()
			http.Redirect(w, r, login.String(), http.StatusSeeOther)
		case errors.Is(err, auth.ErrNotLoggedIn):
			http.Error(w, "You're logged out. Reload the page to log in again.", http.StatusUnauthorized)
		case errors.As(err, &refusal):
			s.log.WarnContext(r.Context(), "web: refused a request", "remote", r.RemoteAddr, "path", r.URL.Path,
				"err", err)
			s.renderAuth(w, r, refusal.Status, components.AuthView{Title: "Can’t open the app", Text: refusal.Message})
		default:
			s.log.ErrorContext(r.Context(), "web: identify a request", "path", r.URL.Path, "err", err)
			http.Error(w, "The app couldn't tell who you are. The app's log has the details.",
				http.StatusInternalServerError)
		}
	})
}

// owned runs next only when the monitor in the path is the person's own. Anyone else's is 404, like one that doesn't
// exist, so nobody can tell which IDs others have.
func (s *Server) owned(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(r)
		if !ok {
			http.Error(w, noSuchMonitor, http.StatusNotFound)
			return
		}
		owner := auth.UserFrom(r.Context()).ID
		_, err := s.store.GetOwnedMonitor(r.Context(), db.GetOwnedMonitorParams{ID: id, OwnerID: owner})
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, noSuchMonitor, http.StatusNotFound)
			return
		}
		if err != nil {
			s.log.ErrorContext(r.Context(), "web: read a monitor's owner", "monitor", id, "err", err)
			http.Error(
				w,
				"The monitor couldn't be read. The app's log has the details.",
				http.StatusInternalServerError,
			)
			return
		}
		next(w, r)
	}
}

// oidcOnly answers 404 unless people log in with OpenID Connect, since the login pages exist only then.
func (s *Server) oidcOnly(w http.ResponseWriter, r *http.Request) bool {
	if s.login.Mode() != auth.ModeOIDC {
		http.NotFound(w, r)
		return false
	}
	return true
}

// startLogin sends the person to the login server.
func (s *Server) startLogin(w http.ResponseWriter, r *http.Request) {
	if !s.oidcOnly(w, r) {
		return
	}
	to, cookie, err := s.login.StartLogin(r.Context(), r.URL.Query().Get("next"))
	if err != nil {
		s.loginFailed(w, r, err)
		return
	}
	http.SetCookie(w, cookie)
	// to is the login server's own address, from OIDC_ISSUER's configuration. The page to return to is in the cookie.
	http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // Not an open redirect: see above.
}

// finishLogin is where the login server sends the person back. It starts the session and returns them to the page they
// asked for.
func (s *Server) finishLogin(w http.ResponseWriter, r *http.Request) {
	if !s.oidcOnly(w, r) {
		return
	}
	session, next, err := s.login.FinishLogin(r)
	http.SetCookie(w, s.login.ExpiredCookie(auth.LoginCookie))
	if err != nil {
		s.loginFailed(w, r, err)
		return
	}
	http.SetCookie(w, session)
	http.Redirect(w, r, auth.LocalPath(next), http.StatusSeeOther)
}

func (s *Server) loginFailed(w http.ResponseWriter, r *http.Request, err error) {
	v := components.AuthView{Title: "Couldn’t log in", LogIn: true}
	if refusal, ok := errors.AsType[*auth.RefusalError](err); ok {
		s.log.InfoContext(r.Context(), "web: a login failed", "err", err)
		v.Text = refusal.Message
		s.renderAuth(w, r, refusal.Status, v)
		return
	}
	s.log.ErrorContext(r.Context(), "web: a login failed", "err", err)
	v.Text = "Something went wrong. The app's log has the details."
	s.renderAuth(w, r, http.StatusInternalServerError, v)
}

// logout ends the session and shows that it ended. The login server's own session is the server's to end.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if !s.oidcOnly(w, r) {
		return
	}
	if err := s.login.Logout(r); err != nil {
		s.log.ErrorContext(r.Context(), "web: log out", "err", err)
		http.Error(w, "The app couldn't log you out. The app's log has the details.", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, s.login.ExpiredCookie(auth.SessionCookie))
	http.Redirect(w, r, "/auth/logged-out", http.StatusSeeOther)
}

func (s *Server) loggedOut(w http.ResponseWriter, r *http.Request) {
	if !s.oidcOnly(w, r) {
		return
	}
	s.renderAuth(w, r, http.StatusOK, components.AuthView{
		Title: "You’re logged out",
		Text: "You’re logged out of the website monitor. Your login server may still remember you, so logging in " +
			"again may not ask for your password.",
		LogIn: true,
	})
}

// renderAuth answers with a page about logging in, with status.
func (s *Server) renderAuth(w http.ResponseWriter, r *http.Request, status int, v components.AuthView) {
	var buf bytes.Buffer
	if err := components.AuthPage(components.Page{Title: v.Title, Theme: theme(r)}, v).
		Render(r.Context(), &buf); err != nil {
		s.log.ErrorContext(r.Context(), "web: render a login page", "path", r.URL.Path, "err", err)
		http.Error(w, v.Text, status)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if _, err := buf.WriteTo(w); err != nil {
		s.log.WarnContext(r.Context(), "web: send a login page", "path", r.URL.Path, "err", err)
	}
}
