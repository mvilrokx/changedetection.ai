package web

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/auth"
	"changedetection/internal/events"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// user makes the user with email, as their first request through the login proxy would, and returns their ID.
func (e *testEnv) user(t *testing.T, email string) int64 {
	t.Helper()
	u, err := e.store.Q().CreateUser(t.Context(), sql.NullString{String: email, Valid: true})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return u.ID
}

func TestTheDashboardShowsOnlyThePersonsOwnMonitors(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	ann := e.user(t, annEmail)
	seed(t, e.store, seedMonitor{question: "Is Ann's thing in stock?", status: "active", interval: 60, owner: ann})
	seed(t, e.store, seedMonitor{question: "Is the local thing in stock?", status: "active", interval: 60})

	e.email = annEmail
	page := pageText(t, e, "/")
	if !strings.Contains(page, "Is Ann's thing in stock?") || strings.Contains(page, "local thing") {
		t.Errorf("Ann's dashboard doesn't show only Ann's monitor:\n%s", page)
	}
}

// Every route about one monitor answers 404 for someone else's, and changes nothing.
func TestEveryMonitorRouteRefusesSomeoneElsesMonitor(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	theirs := seed(t, e.store, seedMonitor{question: "Not Ann's", status: "active", interval: 60})
	check := addCheck(t, e.store, t0, theirs, seedCheck{kind: "routine", outcome: "unchanged", ago: time.Minute})
	e.user(t, annEmail)
	e.email = annEmail

	tested := 0
	for _, r := range e.server.routes() {
		method, path, ok := strings.Cut(r.pattern, " ")
		if !ok || !strings.Contains(path, "{id}") {
			continue
		}
		tested++
		path = strings.Replace(path, "{id}", itoa(theirs), 1) + "?check=" + itoa(check)
		var form url.Values
		if method == http.MethodPost {
			form = url.Values{"condition": {"c"}, "interval": {"60"}, "notify_rule": {"any_change"}}
		}
		if rec := e.do(t, method, path, form); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: status %d, want 404", method, path, rec.Code)
		}
	}
	if tested < 10 {
		t.Errorf("tested %d routes, want every route with {id}", tested)
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Errorf("actions ran on someone else's monitor: %v", calls)
	}
}

// Someone else's monitor changes only the spend that everyone shares, so its events re-render the summary alone.
func TestTheDashboardStreamSendsNoRowsOfOtherPeoplesMonitors(t *testing.T) {
	login := headerLogin(t)
	login.TrustedProxies = append(login.TrustedProxies, netip.MustParsePrefix("127.0.0.1/32"))
	e := newEnvWith(t, login)
	ann := e.user(t, annEmail)
	mine := seed(t, e.store, seedMonitor{question: "Ann's?", status: "active", interval: 60, owner: ann})
	theirs := seed(t, e.store, seedMonitor{question: "Not Ann's?", status: "active", interval: 60})
	baseURL, _ := e.startServer(t, DefaultTimeouts)
	stream := openStreamURL(t, baseURL+"/stream/dashboard", func(r *http.Request) {
		r.Header.Set("Remote-Email", annEmail)
	})
	if rows := stream.next(t).rows(); !slices.Equal(rows, []int64{mine}) {
		t.Fatalf("the first event has rows %v, want only Ann's %d", rows, mine)
	}

	e.bus.Publish(events.Event{Kind: events.KindCheckFinished, MonitorID: theirs, At: t0})
	if ev := stream.next(t); !ev.has("summary") || len(ev.rows()) != 0 || ev.has("monitor-rows") {
		t.Errorf("an event about someone else's monitor sent %q, want the summary only", ev.html())
	}
	e.bus.Publish(events.Event{Kind: events.KindCheckFinished, MonitorID: mine, At: t0})
	if rows := stream.next(t).rows(); !slices.Equal(rows, []int64{mine}) {
		t.Errorf("an event about Ann's monitor sent rows %v, want [%d]", rows, mine)
	}
}

func TestANewMonitorBelongsToThePersonWhoAsked(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	e.email = annEmail
	e.actions.newID = 5
	e.doJSON(t, "/monitors", `{"question":"Is it in stock?","url":"https://shop.example.com/item"}`)
	ann, err := e.store.Q().GetUserByEmail(t.Context(), sql.NullString{String: annEmail, Valid: true})
	if err != nil {
		t.Fatal(err)
	}
	want := `Create ` + itoa(ann.ID) + ` "Is it in stock?" "https://shop.example.com/item"`
	if calls := e.actions.called(); len(calls) != 1 || calls[0] != want {
		t.Errorf("actions = %v, want [%s]", calls, want)
	}
}

func TestSettingsShowAndSaveThePersonsOwnURLs(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	e.saveSettings(t, "ntfy://ntfy.sh/local-secret-topic", 10)
	ann := e.user(t, annEmail)
	e.email = annEmail

	if page := pageText(t, e, "/settings"); strings.Contains(page, "local-secret-topic") {
		t.Error("Ann's settings show the local user's URLs")
	}
	code, got := e.postForm(t, "/settings", url.Values{"default_urls": {ntfyURL}})
	if code != http.StatusOK || !strings.Contains(got, "Saved.") {
		t.Fatalf("save: status %d, %q; want Saved.", code, got)
	}
	if urls := e.urls(t, ann); urls != ntfyURL {
		t.Errorf("Ann's URLs = %q, want %q", urls, ntfyURL)
	}
	if urls := e.urls(t, store.LocalUserID); urls != "ntfy://ntfy.sh/local-secret-topic" {
		t.Errorf("the local user's URLs changed to %q", urls)
	}
}

func TestOnlyAdminsChangeTheBudget(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	e.email = annEmail
	if page := pageText(t, e, "/settings"); strings.Contains(page, `name="budget"`) {
		t.Error("a person who isn't an admin can edit the budget")
	}
	code, _ := e.postForm(t, "/settings", url.Values{"default_urls": {""}, "budget": {"99"}})
	if code != http.StatusForbidden || e.settings(t).MonthlyBudgetUsd != 10 {
		t.Errorf("Ann's budget change: status %d, budget $%v; want 403 and $10", code, e.settings(t).MonthlyBudgetUsd)
	}

	e.email = adminEmail
	if page := pageText(t, e, "/settings"); !strings.Contains(page, `name="budget"`) {
		t.Error("an admin can't edit the budget")
	}
	if code, got := e.postForm(t, "/settings", url.Values{"default_urls": {""}, "budget": {"20"}}); code !=
		http.StatusOK || !strings.Contains(got, "Saved.") || e.settings(t).MonthlyBudgetUsd != 20 {
		t.Errorf("the admin's budget change: status %d, %q, budget $%v; want Saved. and $20", code, got,
			e.settings(t).MonthlyBudgetUsd)
	}
}

func TestSendTestUsesThePersonsOwnURLs(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	e.saveSettings(t, "ntfy://ntfy.sh/local", 10)
	e.saveURLs(t, e.user(t, annEmail), ntfyURL)
	e.email = annEmail
	e.postForm(t, "/settings/test", url.Values{"index": {"0"}})
	if sent := e.sender.sent(); len(sent) != 1 || sent[0] != ntfyURL {
		t.Errorf("sent to %v, want Ann's %s", sent, ntfyURL)
	}
}

func TestHeaderLoginRefusesRequestsFromElsewhere(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	req := newRequest(http.MethodGet, "/", nil)
	req.Host = testHost
	req.RemoteAddr = "192.168.1.77:50000"
	req.Header.Set("Remote-Email", adminEmail)
	rec := record(e.handler, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "192.168.1.77,") {
		t.Errorf("a request from elsewhere: status %d, %q; want 403 naming the address", rec.Code, rec.Body)
	}
}

func TestPagesNameThePersonLoggedIn(t *testing.T) {
	e := newEnvWith(t, headerLogin(t))
	e.email = annEmail
	if page := pageText(t, e, "/"); !strings.Contains(page, annEmail) {
		t.Error("the page doesn't say who is logged in")
	}
	// With login off, there is nobody to name.
	off := newEnv(t)
	if page := pageText(t, off, "/"); strings.Contains(page, "Logged in") || strings.Contains(page, "Log out") {
		t.Error("with login off, the page names someone")
	}
}

// session starts an OpenID Connect session for a new user with email, as a login does, and returns its cookie.
func (e *testEnv) session(t *testing.T, email string) *http.Cookie {
	t.Helper()
	id := e.user(t, email)
	token := "token-for-" + email
	if err := e.store.Q().CreateSession(t.Context(), db.CreateSessionParams{
		TokenHash: hashForTest(token), UserID: id, ExpiresAt: ts(t0.Add(time.Hour)),
	}); err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: auth.SessionCookie, Value: token}
}

func TestOIDCLoginSendsPeopleWithoutASessionToLogIn(t *testing.T) {
	e := newEnvWith(t, oidcLogin(t))
	req := newRequest(http.MethodGet, "/monitors/3?tab=x", nil)
	req.Host = publicHost
	rec := record(e.handler, req)
	want := "https://" + publicHost + "/auth/login?next=" + url.QueryEscape("/monitors/3?tab=x")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Errorf("a page without a session: status %d, Location %q; want 303 to %s", rec.Code,
			rec.Header().Get("Location"), want)
	}

	// Datastar's requests can't follow a login, so they get 401, which the page's toast explains.
	req = newRequest(http.MethodGet, "/stream/dashboard", nil)
	req.Host = publicHost
	req.Header.Set("Datastar-Request", "true")
	if rec = record(e.handler, req); rec.Code != http.StatusUnauthorized {
		t.Errorf("a stream without a session: status %d, want 401", rec.Code)
	}

	req = newRequest(http.MethodGet, "/static/app.css", nil)
	req.Host = publicHost
	if rec = record(e.handler, req); rec.Code != http.StatusOK {
		t.Errorf("the stylesheet without a session: status %d, want 200", rec.Code)
	}
}

func TestOIDCSessionShowsThePagesAndLogsOut(t *testing.T) {
	e := newEnvWith(t, oidcLogin(t))
	cookie := e.session(t, annEmail)
	get := func() *http.Request {
		req := newRequest(http.MethodGet, "/", nil)
		req.Host = publicHost
		req.AddCookie(cookie)
		return req
	}
	rec := record(e.handler, get())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), annEmail) ||
		!strings.Contains(rec.Body.String(), `action="/auth/logout"`) {
		t.Fatalf("the dashboard with a session: status %d; want 200 with Ann's email and Log out", rec.Code)
	}

	req := newRequest(http.MethodPost, "/auth/logout", nil)
	req.Host = publicHost
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(cookie)
	rec = record(e.handler, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/auth/logged-out" ||
		!strings.Contains(rec.Header().Get("Set-Cookie"), auth.SessionCookie+"=;") {
		t.Errorf("log out: status %d, Location %q, Set-Cookie %q; want 303 to /auth/logged-out, clearing the cookie",
			rec.Code, rec.Header().Get("Location"), rec.Header().Get("Set-Cookie"))
	}
	if rec = record(e.handler, get()); rec.Code != http.StatusSeeOther {
		t.Errorf("the old session after log out: status %d, want 303 to log in", rec.Code)
	}

	req = newRequest(http.MethodGet, "/auth/logged-out", nil)
	req.Host = publicHost
	if rec = record(e.handler, req); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/auth/login") {
		t.Errorf("the logged-out page: status %d; want 200 with a way to log in again", rec.Code)
	}
}

func TestTheHostCheckAcceptsThePublicURL(t *testing.T) {
	e := newEnvWith(t, oidcLogin(t))
	cookie := e.session(t, annEmail)
	for host, want := range map[string]int{
		publicHost:              http.StatusOK,
		"MONITOR.example.com":   http.StatusOK,
		publicHost + ":443":     http.StatusForbidden,
		"other.example.com":     http.StatusForbidden,
		"monitor.example.com.x": http.StatusForbidden,
	} {
		req := newRequest(http.MethodGet, "/", nil)
		req.Host = host
		req.AddCookie(cookie)
		if rec := record(e.handler, req); rec.Code != want {
			t.Errorf("Host %q: status %d, want %d", host, rec.Code, want)
		}
	}
}

// hashForTest is how package auth stores a session token: its SHA-256, in hex.
func hashForTest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
