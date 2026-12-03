package web

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"

	"golang.org/x/net/html"
)

const (
	ntfyURL   = "ntfy://ntfy.sh/my-monitor-alerts"
	secretURL = "generic+https://hooks.example.com/services/T000/SECRETTOKEN123"
)

// saveSettings stores the local user's default URLs and the budget.
func (e *testEnv) saveSettings(t *testing.T, urls string, budget float64) {
	t.Helper()
	e.saveURLs(t, store.LocalUserID, urls)
	if err := e.store.Q().UpdateBudget(t.Context(), budget); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) saveURLs(t *testing.T, userID int64, urls string) {
	t.Helper()
	if err := e.store.Q().UpdateUserNotifyURLs(t.Context(), db.UpdateUserNotifyURLsParams{
		DefaultNotifyUrls: urls, ID: userID,
	}); err != nil {
		t.Fatal(err)
	}
}

// urls are the user's saved default URLs.
func (e *testEnv) urls(t *testing.T, userID int64) string {
	t.Helper()
	u, err := e.store.Q().GetUser(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return u.DefaultNotifyUrls
}

func (e *testEnv) settings(t *testing.T) db.Setting {
	t.Helper()
	s, err := e.store.Q().GetSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func settingsDoc(t *testing.T, e *testEnv) *html.Node {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/settings", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings: status %d: %s", rec.Code, rec.Body)
	}
	return parse(t, rec.Body.String())
}

func TestSettingsPageShowsTheURLsTheBudgetAndTheSpend(t *testing.T) {
	e := newEnv(t)
	e.saveSettings(t, ntfyURL+"\n"+secretURL, 25)
	if _, err := e.ledger.Record(
		t.Context(),
		nil,
		nil,
		[]spend.Attempt{{Model: "claude-haiku-5-5", CostUSD: 0.37}},
	); err != nil {
		t.Fatal(err)
	}
	doc := settingsDoc(t, e)

	form := element(doc, "app-settings")
	if got := attr(form, "data-on:submit"); got != "@post('/settings', {contentType: 'form'})" {
		t.Errorf("the settings form's data-on:submit = %q", got)
	}
	urls := elements(form, func(n *html.Node) bool { return attr(n, "name") == "default_urls" })
	if len(urls) != 1 || text(urls[0]) != ntfyURL+" "+secretURL {
		t.Errorf("no default_urls textarea holding the saved URLs")
	}
	budget := elements(form, func(n *html.Node) bool { return attr(n, "name") == "budget" })
	if len(budget) != 1 || attr(budget[0], "value") != "25.00" || attr(budget[0], "type") != "number" {
		t.Errorf("no number input for the budget holding 25.00")
	}
	wantText(t, "the form", form, "$0.37 spent this month")

	tests := element(doc, "notify-tests")
	var targets []string
	for _, f := range elements(tests, func(n *html.Node) bool { return n.Data == "form" }) {
		if got := attr(f, "data-on:submit"); got != "@post('/settings/test', {contentType: 'form'})" {
			t.Errorf("a test form's data-on:submit = %q", got)
		}
		index := elements(f, func(n *html.Node) bool { return attr(n, "name") == "index" })
		targets = append(targets, attr(index[0], "value")+" "+text(f))
	}
	want := []string{"0 ntfy://ntfy.sh/*** Send test", "1 generic+https://hooks.example.com/*** Send test"}
	if !slices.Equal(targets, want) {
		t.Errorf("test targets %q, want %q", targets, want)
	}
	if strings.Count(text(doc), "SECRETTOKEN123") != 1 {
		t.Error("the secret URL shows anywhere but its textarea")
	}
}

func TestSettingsRefusesAnInvalidURLAndSavesValidOnes(t *testing.T) {
	e := newEnv(t)
	code, got := e.postForm(t, "/settings", url.Values{"default_urls": {ntfyURL + "\nnope://x"}, "budget": {"10"}})
	if msg := element(
		parse(t, got),
		"app-settings-message",
	); code != http.StatusOK || msg == nil ||
		!strings.Contains(text(msg), "Line 2") {
		t.Errorf("an invalid URL: status %d, patched %q; want a message naming line 2", code, got)
	}
	if urls := e.urls(t, store.LocalUserID); urls != "" {
		t.Errorf("an invalid URL was saved: %q", urls)
	}

	_, got = e.postForm(
		t,
		"/settings",
		url.Values{"default_urls": {" " + ntfyURL + "\r\n\r\n" + secretURL + "\r\n"}, "budget": {"12.5"}},
	)
	doc := parse(t, got)
	if msg := element(doc, "app-settings-message"); msg == nil || !strings.Contains(text(msg), "Saved.") {
		t.Errorf("valid settings: patched %q, want Saved.", got)
	}
	if urls, s := e.urls(t, store.LocalUserID), e.settings(t); urls != ntfyURL+"\n"+secretURL ||
		s.MonthlyBudgetUsd != 12.5 {
		t.Errorf("saved %q and $%v, want the two URLs and $12.50", urls, s.MonthlyBudgetUsd)
	}
	// The test buttons follow the saved URLs.
	if tests := element(doc, "notify-tests"); tests == nil || !strings.Contains(text(tests), "hooks.example.com/***") {
		t.Errorf("the save didn't send the new test targets: %q", got)
	}
}

func TestSettingsValidatesTheBudget(t *testing.T) {
	e := newEnv(t)
	for _, budget := range []string{"0", "-5", "ten", "", "NaN", "Inf"} {
		_, got := e.postForm(t, "/settings", url.Values{"default_urls": {""}, "budget": {budget}})
		if msg := element(
			parse(t, got),
			"app-settings-message",
		); msg == nil ||
			!strings.Contains(text(msg), "Enter a monthly budget above $0") {
			t.Errorf("budget %q: patched %q, want the budget message", budget, got)
		}
	}
	if s := e.settings(t); s.MonthlyBudgetUsd != 10 {
		t.Errorf("a refused budget changed it to %v", s.MonthlyBudgetUsd)
	}
}

func TestSendTestShowsSentOrTheRedactedError(t *testing.T) {
	e := newEnv(t)
	e.saveSettings(t, ntfyURL+"\n"+secretURL, 10)

	_, got := e.postForm(t, "/settings/test", url.Values{"index": {"0"}})
	if msg := element(parse(t, got), "test-result-0"); msg == nil || text(msg) != "Sent." {
		t.Errorf("a test that went through: patched %q, want Sent. in #test-result-0", got)
	}

	e.sender.err = errors.New(
		`Post "https://hooks.example.com/services/T000/SECRETTOKEN123": dial tcp: connection refused`,
	)
	_, got = e.postForm(t, "/settings/test", url.Values{"index": {"1"}})
	msg := element(parse(t, got), "test-result-1")
	if msg == nil || !strings.Contains(text(msg), "Failed:") || !strings.Contains(text(msg), "connection refused") {
		t.Errorf("a failed test: patched %q, want the failure in #test-result-1", got)
	}
	if strings.Contains(got, "SECRETTOKEN123") {
		t.Errorf("the failure shows the URL's secret: %q", got)
	}
	if sent := e.sender.sent(); !slices.Equal(sent, []string{ntfyURL, secretURL}) {
		t.Errorf("sent to %q, want each saved URL once", sent)
	}

	_, got = e.postForm(t, "/settings/test", url.Values{"index": {"2"}})
	if msg := element(
		parse(t, got),
		"test-result-2",
	); msg == nil ||
		!strings.Contains(text(msg), "isn't saved any more") {
		t.Errorf("a test of a URL that isn't saved: patched %q", got)
	}
	if code, _ := e.postForm(t, "/settings/test", url.Values{"index": {"x"}}); code != http.StatusBadRequest {
		t.Errorf("a test with no index: status %d, want 400", code)
	}
}

func TestSettingsPageSaysWhetherTheAPIKeyIsSetButNeverShowsIt(t *testing.T) {
	const key = "sk-ant-api03-SECRETKEYVALUE"
	t.Setenv("ANTHROPIC_API_KEY", key)
	e := newEnv(t)
	rec := e.do(t, http.MethodGet, "/settings", nil)
	if strings.Contains(rec.Body.String(), key) || strings.Contains(rec.Body.String(), "sk-ant") {
		t.Error("the settings page shows the API key")
	}
	wantText(t, "the API key", element(parse(t, rec.Body.String()), "api-key"), "Set")

	e.health.aiEnabled = false
	wantText(
		t,
		"the API key",
		element(settingsDoc(t, e), "api-key"),
		"Missing",
		"Add ANTHROPIC_API_KEY to .env and run make up",
		"In an LXC, add it to /etc/website-monitor/website-monitor.env and run systemctl restart website-monitor",
	)
}

func TestSettingsPageShowsTheVersionAndANewerRelease(t *testing.T) {
	for _, c := range []struct {
		version, newer string
		want, notWant  []string
	}{
		{"v0.2.2", "", []string{"This is version v0.2.2."}, []string{"is available"}},
		{"dev", "", []string{"This is a development build."}, []string{"is available"}},
		{"v0.2.2", "v0.2.3", []string{
			"Version v0.2.3 is available.", "pct exec <number> -- update", "git pull", "make up",
		}, nil},
	} {
		e := newEnv(t)
		e.release.version, e.release.newer = c.version, c.newer
		doc := settingsDoc(t, e)
		card := element(doc, "version")
		if card == nil {
			t.Fatal("the settings page has no version")
		}
		got := text(card)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("version %q, newer %q: the card says %q, want %q in it", c.version, c.newer, got, w)
			}
		}
		for _, w := range c.notWant {
			if strings.Contains(got, w) {
				t.Errorf("version %q, newer %q: the card says %q, want no %q", c.version, c.newer, got, w)
			}
		}
		links := elements(card, func(n *html.Node) bool { return n.Data == "a" })
		wantLinks := 0
		if c.newer != "" {
			wantLinks = 1
		}
		if len(links) != wantLinks {
			t.Fatalf("version %q, newer %q: %d links, want %d", c.version, c.newer, len(links), wantLinks)
		}
		if c.newer != "" &&
			attr(links[0], "href") != "https://github.com/mvilrokx/changedetection.ai/releases/tag/v0.2.3" {
			t.Errorf("the newer release links to %q, want its page on GitHub", attr(links[0], "href"))
		}
	}
}
