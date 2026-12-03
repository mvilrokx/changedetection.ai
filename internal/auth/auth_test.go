package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"changedetection/internal/store"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(t.Output(), nil))
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func headerAuth(t *testing.T, st *store.Store) *Authenticator {
	t.Helper()
	return New(Config{
		Mode:           ModeHeader,
		PublicURL:      mustURL(t, "https://monitor.example.com"),
		AdminEmails:    []string{"admin@example.com"},
		EmailHeader:    "Remote-Email",
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.10/32")},
	}, st.Q(), http.DefaultClient, func() time.Time { return t0 }, testLogger(t))
}

func proxied(from, email string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = from + ":40000"
	if email != "" {
		r.Header.Set("Remote-Email", email)
	}
	return r
}

func TestLoginOffMakesEveryoneTheLocalAdmin(t *testing.T) {
	a := New(Config{Mode: ModeOff}, openStore(t).Q(), http.DefaultClient, time.Now, testLogger(t))
	u, err := a.Identify(httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil || u != (User{ID: store.LocalUserID, Admin: true}) {
		t.Errorf("Identify = %+v, %v; want the local user as admin", u, err)
	}
}

func TestHeaderLoginRefusesRequestsThatDontComeFromTheProxy(t *testing.T) {
	a := headerAuth(t, openStore(t))
	_, err := a.Identify(proxied("192.0.2.99", "ann@example.com"))
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden {
		t.Fatalf("Identify from elsewhere err = %v, want a 403 refusal", err)
	}
	if want := "192.0.2.99,"; !strings.Contains(refusal.Message, want) {
		t.Errorf("refusal %q doesn't name the address %s, which TRUSTED_PROXIES needs", refusal.Message, want)
	}
}

func TestHeaderLoginRefusesARequestWithoutAnEmail(t *testing.T) {
	a := headerAuth(t, openStore(t))
	for _, email := range []string{"", "not an email", "ann@", "@example.com", "a@b@c"} {
		_, err := a.Identify(proxied("192.0.2.10", email))
		var refusal *RefusalError
		if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden {
			t.Errorf("Identify with %q err = %v, want a 403 refusal", email, err)
		}
	}
}

func TestHeaderLoginMakesAUserOnceAndKnowsThemAfter(t *testing.T) {
	st := openStore(t)
	a := headerAuth(t, st)
	first, err := a.Identify(proxied("192.0.2.10", " Ann@Example.com "))
	if err != nil {
		t.Fatalf("Identify: %v", err)
	}
	if first.ID == store.LocalUserID || first.Email != "ann@example.com" || first.Admin {
		t.Errorf("first = %+v, want a new user with the email in lower case, not an admin", first)
	}
	again, err := a.Identify(proxied("192.0.2.10", "ann@example.com"))
	if err != nil || again != first {
		t.Errorf("again = %+v, %v; want %+v", again, err, first)
	}
	users, err := st.Q().ListUsers(t.Context())
	if err != nil || len(users) != 2 {
		t.Errorf("users = %d, %v; want the local user and Ann", len(users), err)
	}
}

func TestTheFirstAdminTakesOverTheLocalUser(t *testing.T) {
	st := openStore(t)
	a := headerAuth(t, st)
	if _, err := a.Identify(proxied("192.0.2.10", "ann@example.com")); err != nil {
		t.Fatal(err)
	}
	admin, err := a.Identify(proxied("192.0.2.10", "admin@example.com"))
	if err != nil {
		t.Fatalf("Identify: %v", err)
	}
	if admin != (User{ID: store.LocalUserID, Email: "admin@example.com", Admin: true}) {
		t.Errorf("admin = %+v, want the local user, now with the admin's email", admin)
	}
}

func TestLocalPathKeepsLoginsOnTheApp(t *testing.T) {
	for next, want := range map[string]string{
		"/monitors/3?x=1":          "/monitors/3?x=1",
		"/":                        "/",
		"":                         "/",
		"//evil.example.com/":      "/",
		`/\evil.example.com`:       "/",
		"https://evil.example.com": "/",
		"monitors/3":               "/",
	} {
		if got := LocalPath(next); got != want {
			t.Errorf("LocalPath(%q) = %q, want %q", next, got, want)
		}
	}
}

func TestOIDCLoginStartsASessionForTheVerifiedEmail(t *testing.T) {
	st := openStore(t)
	idp := newFakeIDP(t)
	a := idp.authenticator(t, st)

	if _, err := a.Identify(httptest.NewRequest(http.MethodGet, "/", nil)); !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("Identify without a session err = %v, want ErrNotLoggedIn", err)
	}
	session, next := idp.login(t, a, "/monitors/7")
	if next != "/monitors/7" {
		t.Errorf("next = %q, want /monitors/7", next)
	}
	if !session.HttpOnly || !session.Secure || session.SameSite != http.SameSiteLaxMode || session.Path != "/" {
		t.Errorf("session cookie = %+v, want HttpOnly, Secure, SameSite=Lax, Path=/", session)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(session)
	u, err := a.Identify(r)
	if err != nil || u.Email != "ann@example.com" || u.Admin {
		t.Errorf("Identify with the session = %+v, %v; want Ann, not an admin", u, err)
	}

	if err = a.Logout(r); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, err = a.Identify(r); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("Identify after Logout err = %v, want ErrNotLoggedIn", err)
	}
}

func TestOIDCLoginReadsTheEmailFromUserinfoWhenTheIDTokenLacksIt(t *testing.T) {
	st := openStore(t)
	idp := newFakeIDP(t)
	idp.emailInUserinfoOnly = true
	a := idp.authenticator(t, st)
	session, _ := idp.login(t, a, "/")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(session)
	if u, err := a.Identify(r); err != nil || u.Email != "ann@example.com" {
		t.Errorf("Identify = %+v, %v; want Ann", u, err)
	}
}

func TestOIDCLoginRefusesAnUnverifiedEmail(t *testing.T) {
	st := openStore(t)
	for _, inUserinfo := range []bool{false, true} {
		idp := newFakeIDP(t)
		idp.verified, idp.emailInUserinfoOnly = false, inUserinfo
		a := idp.authenticator(t, st)
		_, _, err := idp.finish(t, a, "/", func(*url.Values) {})
		var refusal *RefusalError
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "verified") {
			t.Errorf("email in userinfo only %t: FinishLogin err = %v, want a refusal about verifying", inUserinfo, err)
		}
	}
}

func TestOIDCLoginRefusesAnAnswerToAnotherLogin(t *testing.T) {
	st := openStore(t)
	idp := newFakeIDP(t)
	a := idp.authenticator(t, st)
	_, _, err := idp.finish(t, a, "/", func(q *url.Values) { q.Set("state", "someone-elses") })
	var refusal *RefusalError
	if !errors.As(err, &refusal) {
		t.Errorf("FinishLogin with another state err = %v, want a refusal", err)
	}
	idp.nonce = "someone-elses"
	_, _, err = idp.finish(t, a, "/", func(*url.Values) {})
	if !errors.As(err, &refusal) {
		t.Errorf("FinishLogin with another nonce err = %v, want a refusal", err)
	}
}

func TestOIDCLoginReportsAnUnreachableServer(t *testing.T) {
	st := openStore(t)
	a := New(Config{
		Mode: ModeOIDC, PublicURL: mustURL(t, "https://monitor.example.com"), Issuer: "http://127.0.0.1:1",
		ClientID: "monitor", ClientSecret: "secret",
	}, st.Q(), &http.Client{Timeout: time.Second}, time.Now, testLogger(t))
	_, _, err := a.StartLogin(context.Background(), "/")
	var refusal *RefusalError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusBadGateway {
		t.Errorf("StartLogin err = %v, want a 502 refusal", err)
	}
}

func TestSessionsExpire(t *testing.T) {
	st := openStore(t)
	idp := newFakeIDP(t)
	now := t0
	a := idp.authenticator(t, st)
	a.now = func() time.Time { return now }
	session, _ := idp.login(t, a, "/")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(session)
	now = now.Add(sessionLife)
	if _, err := a.Identify(r); !errors.Is(err, ErrNotLoggedIn) {
		t.Errorf("Identify after %v err = %v, want ErrNotLoggedIn", sessionLife, err)
	}
}
