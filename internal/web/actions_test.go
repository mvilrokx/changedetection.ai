package web

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"changedetection/internal/monitor"
	"changedetection/internal/spend"

	"golang.org/x/net/html"
)

const (
	aiBannerText = "AI features are off"
	// docker compose restart doesn't read .env again, so only make up applies a new key.
	aiFixText = "Add it to .env and run make up"
	// An LXC install keeps the key in its own settings file, which systemd reads at each start.
	aiLXCFixText      = "In an LXC, add it to /etc/website-monitor/website-monitor.env and run systemctl restart website-monitor"
	browserBannerText = "The browser isn't reachable"
)

// seedOne adds one monitor of the local user, which is monitor 1 in a new store.
func (e *testEnv) seedOne(t *testing.T) int64 {
	t.Helper()
	return seed(t, e.store, seedMonitor{question: "Is it in stock?", status: "active", interval: 60})
}

// seedThrough adds monitors of the local user until monitor n exists, so a test can name it in a path.
func (e *testEnv) seedThrough(t *testing.T, n int64) {
	t.Helper()
	for id := int64(0); id < n; {
		id = e.seedOne(t)
	}
}

func TestDashboardActionsCallTheServiceAndAnswer204(t *testing.T) {
	e := newEnv(t)
	e.seedOne(t)
	for _, tt := range []struct{ path, call string }{
		{"/monitors/1/check", "CheckNow 1"},
		{"/monitors/1/pause", "Pause 1"},
		{"/monitors/1/resume", "Resume 1"},
		{"/monitors/1/delete", "Delete 1"},
		{"/monitors/1/reexplore", "ReExplore 1"},
	} {
		e.actions.calls = nil
		rec := e.do(t, http.MethodPost, tt.path, nil)
		if rec.Code != http.StatusNoContent {
			t.Errorf("POST %s: status %d, want 204", tt.path, rec.Code)
		}
		if calls := e.actions.called(); !slices.Equal(calls, []string{tt.call}) {
			t.Errorf("POST %s: service calls %v, want [%s]", tt.path, calls, tt.call)
		}
	}
}

func TestActionErrorsAnswer4xxWithAShortMessage(t *testing.T) {
	e := newEnv(t)
	e.seedOne(t)
	for _, tt := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: 1", monitor.ErrNotFound), http.StatusNotFound},
		{fmt.Errorf("%w: can't pause monitor 1 while it is exploring", monitor.ErrWrongStatus), http.StatusConflict},
		{fmt.Errorf("monitor 1: judge: %w", spend.ErrBudgetExhausted), http.StatusConflict},
		{monitor.ErrEmptyCondition, http.StatusBadRequest},
	} {
		e.actions.err = tt.err
		rec := e.do(t, http.MethodPost, "/monitors/1/pause", nil)
		if rec.Code != tt.want {
			t.Errorf("service error %q: status %d, want %d", tt.err, rec.Code, tt.want)
		}
		if msg := strings.TrimSpace(rec.Body.String()); msg == "" || len(msg) > 200 {
			t.Errorf("service error %q: message %q, want a short one", tt.err, msg)
		}
	}
}

func TestUnknownOrMalformedIDAnswers404(t *testing.T) {
	e := newEnv(t)
	e.actions.err = fmt.Errorf("%w: 999", monitor.ErrNotFound)
	if rec := e.do(t, http.MethodPost, "/monitors/999/pause", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown monitor: status %d, want 404", rec.Code)
	}
	e.actions.calls = nil
	for _, path := range []string{"/monitors/abc/pause", "/monitors/-1/pause", "/monitors/0/pause"} {
		if rec := e.do(t, http.MethodPost, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s: status %d, want 404", path, rec.Code)
		}
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Errorf("a malformed ID reached the service: %v", calls)
	}
}

func TestActionsAreNotGettable(t *testing.T) {
	e := newEnv(t)
	if rec := e.do(t, http.MethodGet, "/monitors/1/delete", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /monitors/1/delete: status %d, want 405", rec.Code)
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Errorf("a GET reached the service: %v", calls)
	}
}

func TestCreateAndEditConditionCallTheService(t *testing.T) {
	e := newEnv(t)
	id := e.seedOne(t)
	e.actions.newID = 5
	rec := e.doJSON(t, "/monitors", `{"question":"Is it in stock?","url":"https://shop.example.com/item"}`)
	if rec.Code != http.StatusOK {
		t.Errorf("POST /monitors: status %d, want 200 with the redirect event", rec.Code)
	}
	rec = e.do(t, http.MethodPost, "/monitors/"+itoa(id)+"/condition", url.Values{"condition": {"in stock"}})
	if rec.Code != http.StatusOK {
		t.Errorf("POST /monitors/%d/condition: status %d, want 200 with its message", id, rec.Code)
	}
	want := []string{
		`Create 1 "Is it in stock?" "https://shop.example.com/item"`,
		`EditCondition ` + itoa(id) + ` "in stock"`,
	}
	if calls := e.actions.called(); !slices.Equal(calls, want) {
		t.Errorf("service calls %v, want %v", calls, want)
	}
}

func TestWithoutAnAPIKeyAIActionsAnswer409AndEveryPageShowsTheBanner(t *testing.T) {
	e := newEnv(t)
	e.seedOne(t)
	e.health.aiEnabled = false

	for _, path := range []string{"/", "/monitors/new", "/settings"} {
		body := pageText(t, e, path)
		if !strings.Contains(body, aiBannerText) || !strings.Contains(body, aiFixText) ||
			!strings.Contains(body, aiLXCFixText) {
			t.Errorf("%s doesn't show the no-API-key banner, saying %q and %q", path, aiFixText, aiLXCFixText)
		}
	}
	for _, tt := range []struct {
		path string
		form url.Values
	}{
		{"/monitors", url.Values{"question": {"q"}, "url": {"https://example.com/"}}},
		{"/monitors/1/reexplore", nil},
		{"/monitors/1/condition", url.Values{"condition": {"c"}}},
	} {
		rec := e.do(t, http.MethodPost, tt.path, tt.form)
		if rec.Code != http.StatusConflict {
			t.Errorf("POST %s without an API key: status %d, want 409", tt.path, rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "ANTHROPIC_API_KEY") ||
			!strings.Contains(rec.Body.String(), aiFixText) || !strings.Contains(rec.Body.String(), aiLXCFixText) {
			t.Errorf("POST %s without an API key: message %q, want it to name ANTHROPIC_API_KEY and say %q and %q",
				tt.path, rec.Body.String(), aiFixText, aiLXCFixText)
		}
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Errorf("AI actions reached the service without an API key: %v", calls)
	}

	// Actions that need no AI still work.
	if rec := e.do(t, http.MethodPost, "/monitors/1/check", nil); rec.Code != http.StatusNoContent {
		t.Errorf("Check now without an API key: status %d, want 204", rec.Code)
	}
}

func TestBrowserBannerShowsUntilTheBrowserConnects(t *testing.T) {
	e := newEnv(t)
	body := pageText(t, e, "/")
	if strings.Contains(body, aiBannerText) || strings.Contains(body, browserBannerText) {
		t.Error("a healthy app shows a banner")
	}

	e.health.SetBrowser(BrowserUnreachable)
	body = pageText(t, e, "/")
	if !strings.Contains(body, browserBannerText) {
		t.Error("the dashboard doesn't show the browser banner while the browser is unreachable")
	}
	if strings.Contains(body, aiBannerText) {
		t.Error("the browser being down shows the API key banner")
	}

	e.health.SetBrowser(BrowserConnected)
	if body := pageText(t, e, "/"); strings.Contains(body, browserBannerText) {
		t.Error("the browser banner still shows after the browser connected")
	}
}

func TestBudgetBannerWarnsFromEightyPercentAndWhenUsedUp(t *testing.T) {
	e := newEnv(t)
	e.saveSettings(t, "", 10)
	record := func(usd float64) {
		t.Helper()
		if _, err := e.ledger.Record(
			t.Context(),
			nil,
			nil,
			[]spend.Attempt{{Model: "claude-haiku-5-5", CostUSD: usd}},
		); err != nil {
			t.Fatal(err)
		}
	}
	banners := func() *html.Node {
		t.Helper()
		return element(parse(t, e.do(t, http.MethodGet, "/settings", nil).Body.String()), "banners")
	}

	record(7.99)
	if got := text(banners()); got != "" {
		t.Errorf("at $7.99 of $10.00 the banners say %q, want none", got)
	}
	record(0.41)
	b := banners()
	wantText(
		t,
		"the 80% banner",
		b,
		"AI spend this month is $8.40 of the $10.00 budget.",
		"raise the budget in Settings",
	)
	if strings.Contains(
		attr(elements(b, func(n *html.Node) bool { return attr(n, "role") == "alert" })[0], "class"),
		"danger",
	) {
		t.Error("the 80% banner is a danger banner, want a warning")
	}
	record(1.61)
	b = banners()
	wantText(
		t,
		"the used-up banner",
		b,
		"This month's AI budget is used up: $10.01 of $10.00.",
		"Routine checks carry on.",
	)
	if !strings.Contains(
		attr(elements(b, func(n *html.Node) bool { return attr(n, "role") == "alert" })[0], "class"),
		"danger",
	) {
		t.Error("the used-up banner isn't a danger banner")
	}
}
