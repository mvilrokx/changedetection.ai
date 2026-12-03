package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/monitor"
	"changedetection/internal/spend"
	"changedetection/internal/store/db"

	"golang.org/x/net/html"
)

// parseSSE splits a response body into its events.
func parseSSE(body string) []sseEvent {
	var evs []sseEvent
	var ev sseEvent
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			if ev.kind != "" || len(ev.data) > 0 {
				evs = append(evs, ev)
			}
			ev = sseEvent{}
		case strings.HasPrefix(line, "event: "):
			ev.kind = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			ev.data = append(ev.data, strings.TrimPrefix(line, "data: "))
		}
	}
	return evs
}

// patched returns the elements that a 200 SSE response patches, as text with entities decoded.
func patched(t *testing.T, code int, contentType, body string) string {
	t.Helper()
	if code != http.StatusOK || contentType != "text/event-stream" {
		t.Fatalf("status %d, Content-Type %q, want a 200 event stream: %s", code, contentType, body)
	}
	var parts []string
	for _, ev := range parseSSE(body) {
		parts = append(parts, ev.html())
	}
	return html.UnescapeString(strings.Join(parts, "\n"))
}

func (e *testEnv) postForm(t *testing.T, path string, form url.Values) (int, string) {
	t.Helper()
	rec := e.do(t, http.MethodPost, path, form)
	if rec.Code == http.StatusOK {
		return rec.Code, patched(t, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	return rec.Code, rec.Body.String()
}

// redirectTo is how a datastar-go Redirect sends the browser to path.
func redirectTo(path string) string { return fmt.Sprintf("window.location.href = %q", path) }

func TestNewMonitorPagePostsTheQuestionAndURLAsSignals(t *testing.T) {
	e := newEnv(t)
	rec := e.do(t, http.MethodGet, "/monitors/new", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /monitors/new: status %d", rec.Code)
	}
	doc := parse(t, rec.Body.String())
	form := element(doc, "new-monitor")
	if form == nil || attr(form, "data-on:submit") != "@post('/monitors')" {
		t.Fatalf("no form that posts to /monitors:\n%s", rec.Body)
	}
	for _, signal := range []string{"question", "url"} {
		if len(elements(form, func(n *html.Node) bool { _, ok := attrOK(n, "data-bind:"+signal); return ok })) != 1 {
			t.Errorf("the form has no input bound to the %s signal", signal)
		}
	}
	if element(doc, "new-monitor-message") == nil {
		t.Error("the form has no place for its message")
	}
}

func attrOK(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}

func TestCreateSendsTheBrowserToTheNewMonitor(t *testing.T) {
	e := newEnv(t)
	e.actions.newID = 5
	rec := e.doJSON(t, "/monitors", `{"question":"Is it in stock?","url":"https://shop.example.com/item"}`)

	got := patched(t, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	if !strings.Contains(got, redirectTo("/monitors/5")) {
		t.Errorf("POST /monitors sent %q, want a redirect to /monitors/5", got)
	}
	want := []string{`Create 1 "Is it in stock?" "https://shop.example.com/item"`}
	if calls := e.actions.called(); !slices.Equal(calls, want) {
		t.Errorf("service calls %v, want %v", calls, want)
	}
}

func TestCreateShowsEachRefusalNextToTheForm(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{monitor.ErrEmptyQuestion, "Enter a question."},
		{fmt.Errorf("%w: ftp", monitor.ErrInvalidURL), "That URL can't be monitored."},
		{fmt.Errorf("%w: nowhere.example", monitor.ErrUnresolvableHost), "That URL's host name doesn't resolve."},
		{fmt.Errorf("%w: 10.0.0.1", monitor.ErrNonPublicHost), "private or local address"},
	} {
		e := newEnv(t)
		e.actions.err = tt.err
		rec := e.doJSON(t, "/monitors", `{"question":"q","url":"https://x.example/"}`)

		got := patched(t, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		doc := parse(t, got)
		msg := element(doc, "new-monitor-message")
		if msg == nil || !strings.Contains(text(msg), tt.want) {
			t.Errorf("%v: patched %q, want #new-monitor-message with %q", tt.err, got, tt.want)
		}
		if strings.Contains(got, "window.location") {
			t.Errorf("%v: a refused create redirects", tt.err)
		}
	}
}

// privateResolver resolves every host to a private address.
type privateResolver struct{}

func (privateResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
}

type noQueue struct{}

func (noQueue) Enqueue(monitor.ExplorationJob) {}
func (noQueue) CancelExploration(int64) bool   { return false }

func TestCreateRefusesAURLWhoseHostHasAPrivateAddress(t *testing.T) {
	e := newEnv(t)
	svc := monitor.New(e.store, events.New(), nil, nil, nil, noQueue{}, privateResolver{}, e.clock, nil)
	h := New(Options{
		PublicPort: 9999, Store: e.store.Q(), Spend: e.ledger, Actions: svc, Bus: e.bus, Health: e.health,
		Clock: e.clock, ScreenshotDir: e.screenshots, Logger: testLogger(t), Login: e.login,
	}).Handler()
	req := newRequest(
		http.MethodPost,
		"/monitors",
		strings.NewReader(`{"question":"Is it up?","url":"https://intranet.example.com/"}`),
	)
	req.Host = testHost
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := record(h, req)

	got := patched(t, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	if !strings.Contains(got, "private or local address") {
		t.Errorf("a host with a private address: patched %q, want the non-public message", got)
	}
	if ms, err := e.store.Q().ListMonitors(t.Context()); err != nil || len(ms) != 0 {
		t.Errorf("monitors %v, %v; want none created", ms, err)
	}
}

// monitorDoc GETs the monitor's page and parses it.
func monitorDoc(t *testing.T, e *testEnv, id int64) *html.Node {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/monitors/"+itoa(id), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /monitors/%d: status %d: %s", id, rec.Code, rec.Body)
	}
	return parse(t, rec.Body.String())
}

// buttons maps each button's label to its data-on:click, or to "submit" for a form's submit button.
func buttons(n *html.Node) map[string]string {
	got := map[string]string{}
	for _, b := range elements(n, func(n *html.Node) bool { return n.Data == "button" }) {
		if attr(b, "type") == "submit" {
			got[text(b)] = "submit"
		} else {
			got[text(b)] = attr(b, "data-on:click")
		}
	}
	return got
}

func wantText(t *testing.T, where string, n *html.Node, want ...string) {
	t.Helper()
	if n == nil {
		t.Errorf("%s: missing", where)
		return
	}
	got := text(n)
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s %q lacks %q", where, got, w)
		}
	}
}

func wantIDs(t *testing.T, where string, doc *html.Node, present, absent []string) {
	t.Helper()
	for _, id := range present {
		if element(doc, id) == nil {
			t.Errorf("%s: no #%s", where, id)
		}
	}
	for _, id := range absent {
		if element(doc, id) != nil {
			t.Errorf("%s: has #%s, which belongs to another state", where, id)
		}
	}
}

func TestExploringPageShowsTheFeedTheCostAndCancel(t *testing.T) {
	e := newEnv(t)
	id, _ := seedExploringAt(t, e.store, t0)
	doc := monitorDoc(t, e, id)

	wantIDs(t, "exploring", doc, []string{"monitor-body", "monitor-header", "feed", "exploration-cost"},
		[]string{"timeline", "confirm-form", "settings-form"})
	wantText(t, "the body", element(doc, "monitor-body"), "Is the Firewalla Gold Pro in stock?",
		"https://firewalla.com/products/gold-pro")
	wantText(t, "the header", element(doc, "monitor-header"), "Unknown", "No answer yet", "Exploring")
	wantText(t, "the feed", element(doc, "feed"), stepOpened, stepRead, stepScript, "0:02", "0:28")
	wantText(t, "the cost", element(doc, "exploration-cost"), "$0.08")
	if got := buttons(element(doc, "monitor-body"))["Cancel exploring"]; got != "confirm('Stop this exploration?') && @post('/monitors/"+itoa(
		id,
	)+"/cancel')" {
		t.Errorf("Cancel exploring: data-on:click %q", got)
	}
	shell := element(doc, "monitor-page")
	if want := "@get('/stream/monitors/" + itoa(
		id,
	) + "', {retry: 'always', retryMaxCount: Infinity})"; attr(
		shell,
		"data-init",
	) != want {
		t.Errorf("the page opens %q, want %q", attr(shell, "data-init"), want)
	}
}

func TestExploringPageSaysWhenTheExplorationIsQueued(t *testing.T) {
	e := newEnv(t)
	// A retried exploration waits in the queue: its monitor's latest check is the failed one before.
	id := seedAt(t, e.store, t0, seedMonitor{question: "q", status: "exploring"})
	addCheck(
		t,
		e.store,
		t0,
		id,
		seedCheck{kind: "exploration", outcome: "failed", ago: time.Hour, err: "a bot check didn't clear"},
	)
	doc := monitorDoc(t, e, id)

	wantText(t, "the feed", element(doc, "feed"), "Waiting for its turn")
	wantText(t, "the cost", element(doc, "exploration-cost"), "$0.00")
}

func TestProposalPageShowsWhatToConfirm(t *testing.T) {
	e := newEnv(t)
	id, checkID := seedProposalAt(t, e.store, t0, filepath.Join(e.screenshots, "1.png"))
	doc := monitorDoc(t, e, id)

	wantIDs(t, "awaiting confirmation", doc, []string{"monitor-header", "proposal", "confirm-form", "confirm-message"},
		[]string{"feed", "timeline", "settings-form"})
	header := element(doc, "monitor-header")
	wantText(t, "the header", header, "Yes", "Proposed", "Claude's proposed answer", "Waiting for review",
		"12 spots are free on Saturday")
	if pill := elements(
		header,
		func(n *html.Node) bool { return strings.Contains(attr(n, "class"), "state-proposed") },
	); len(
		pill,
	) != 1 {
		t.Error("the proposed answer isn't shown as a proposal")
	}
	wantText(t, "the proposal", element(doc, "proposal"), intervalWhy)
	form := element(doc, "confirm-form")
	if got, want := attr(
		form,
		"data-on:submit",
	), "@post('/monitors/"+itoa(
		id,
	)+"/confirm', {contentType: 'form'})"; got != want {
		t.Errorf("the confirm form's data-on:submit = %q, want %q", got, want)
	}
	condition := elements(
		form,
		func(n *html.Node) bool { return n.Data == "textarea" && attr(n, "name") == "condition" },
	)
	if len(condition) != 1 || text(condition[0]) != "at least one spot is free on Saturday" {
		t.Errorf("no condition textarea holding the proposed condition")
	}
	interval := elements(form, func(n *html.Node) bool { return attr(n, "name") == "interval" })
	if len(interval) != 1 || attr(interval[0], "type") != "number" || attr(interval[0], "min") != "5" ||
		attr(interval[0], "value") != "30" {
		t.Errorf("no number input for the interval, minimum 5, holding 30")
	}
	b := buttons(element(doc, "monitor-body"))
	if b["Start monitoring"] != "submit" {
		t.Errorf("Start monitoring isn't the form's submit button: %v", b)
	}
	if want := "confirm('Discard this monitor?') && @post('/monitors/" + itoa(id) + "/discard')"; b["Discard"] != want {
		t.Errorf("Discard: data-on:click %q, want %q", b["Discard"], want)
	}
	imgs := elements(doc, func(n *html.Node) bool { return n.Data == "img" })
	if len(imgs) != 1 || attr(imgs[0], "src") != screenshotURL(id, checkID) {
		t.Errorf("want one screenshot from %s", screenshotURL(id, checkID))
	}
	recipe := elements(doc, func(n *html.Node) bool { return n.Data == "details" })
	if len(recipe) != 1 || attr(recipe[0], "open") != "" {
		t.Fatal("want the recipe in one closed <details>")
	}
	var pres []string
	for _, p := range elements(recipe[0], func(n *html.Node) bool { return n.Data == "pre" }) {
		pres = append(pres, p.FirstChild.Data)
	}
	if want := []string{"https://parking.example.org/sat", recipeJS}; !slices.Equal(pres, want) {
		t.Errorf("the recipe's <pre>s hold %q, want %q", pres, want)
	}
	wantText(t, "what each check reads", element(doc, "check-reads"), "What each check reads", "an extract")
}

// An exploration that ended on a data feed, such as a shop's product JSON, saves no screenshot. The page then shows
// only what each check reads.
func TestProposalWithoutAScreenshotShowsWhatEachCheckReads(t *testing.T) {
	e := newEnv(t)
	id, _ := seedProposalAt(t, e.store, t0, "")
	doc := monitorDoc(t, e, id)

	if imgs := elements(doc, func(n *html.Node) bool { return n.Data == "img" }); len(imgs) != 0 {
		t.Errorf("the page shows %d images, want none without a screenshot", len(imgs))
	}
	wantText(t, "what each check reads", element(doc, "check-reads"), "What each check reads", "an extract")
}

func TestFailedPageSaysWhyAndOffersRetryAndDiscard(t *testing.T) {
	e := newEnv(t)
	id := seedFailedAt(t, e.store, t0)
	doc := monitorDoc(t, e, id)

	wantIDs(
		t,
		"exploration failed",
		doc,
		[]string{"monitor-header", "failure"},
		[]string{"feed", "confirm-form", "timeline"},
	)
	wantText(t, "the header", element(doc, "monitor-header"), "Unknown", "Exploration failed")
	wantText(t, "the failure", element(doc, "failure"),
		"Claude couldn't answer the question: the answer is only shown after signing in, and monitors can't sign in.")
	b := buttons(element(doc, "monitor-body"))
	if want := "@post('/monitors/" + itoa(id) + "/retry')"; b["Retry"] != want {
		t.Errorf("Retry: data-on:click %q, want %q", b["Retry"], want)
	}
	if !strings.Contains(b["Discard"], "/discard')") {
		t.Errorf("Discard: data-on:click %q", b["Discard"])
	}
}

func TestFailureReasonsReadAsSentences(t *testing.T) {
	for raw, want := range map[string]string{
		"cancelled":     "The exploration was cancelled.",
		"app restarted": "The app restarted during the exploration.",
		needsLogin:      "Claude couldn't answer the question: " + needsLogin + ".",
	} {
		if got := failureReason(raw); got != want {
			t.Errorf("failureReason(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestActivePageShowsTheMonitorItsTimelineAndItsSettings(t *testing.T) {
	e := newEnv(t)
	id := seedActiveAt(t, e.store, t0)
	doc := monitorDoc(t, e, id)

	wantIDs(t, "active", doc, []string{
		"monitor-header", "condition-text", "monitor-facts", "timeline", "last-check", "monitor-cost", "settings-form",
		"settings-message", "condition-form", "condition-message",
	}, []string{"feed", "confirm-form", "failure"})
	wantText(t, "the body", element(doc, "monitor-body"), "Is the Gold Pro in stock?", "All questions",
		"https://firewalla.com/products/gold-pro")
	// Its first notification failed, which is the most pressing thing about it.
	wantText(t, "the header", element(doc, "monitor-header"), "Yes", "The condition is met", "Last confirmed 3 min ago",
		"Notification failed", "In stock, ships in 2 days")
	wantText(t, "the condition", element(doc, "condition-text"), "it is in stock")
	wantText(t, "the facts", element(doc, "monitor-facts"), "Next check", "in 12 min", "Schedule", "every 30 min",
		"AI cost this month", "$0.42")
	wantText(t, "the last check", element(doc, "last-check"), "Same answer", "The answer hasn't changed.",
		"Routine check, 3 min ago, took 4 sec")
	wantText(t, "the cost", element(doc, "monitor-cost"), "$0.42")

	b := buttons(element(doc, "monitor-body"))
	for label, action := range map[string]string{"Pause": "pause", "Check now": "check", "Re-explore the page": "reexplore"} {
		if want := "@post('/monitors/" + itoa(id) + "/" + action + "')"; b[label] != want {
			t.Errorf("%s: data-on:click %q, want %q", label, b[label], want)
		}
	}
	if want := "confirm('Delete this monitor and its history?') && @post('/monitors/" + itoa(
		id,
	) + "/delete')"; b["Delete"] != want {
		t.Errorf("Delete: data-on:click %q, want %q", b["Delete"], want)
	}
	if _, ok := b["Resume"]; ok {
		t.Error("an active monitor offers Resume")
	}
	if b["Edit"] == "" || !strings.Contains(b["Edit"], "$_editCondition = true") {
		t.Errorf("Edit: data-on:click %q, want it to turn the condition into a form", b["Edit"])
	}

	settings := element(doc, "settings-form")
	if got, want := attr(
		settings,
		"data-on:submit",
	), "@post('/monitors/"+itoa(
		id,
	)+"/settings', {contentType: 'form'})"; got != want {
		t.Errorf("the settings form's data-on:submit = %q, want %q", got, want)
	}
	names := map[string]*html.Node{}
	for _, n := range elements(settings, func(n *html.Node) bool { return attr(n, "name") != "" }) {
		names[attr(n, "name")+"="+attr(n, "value")] = n
	}
	want := []string{"interval=30", "notify_rule=becomes_true", "notify_rule=any_change", "muted=on", "override_urls="}
	if got := slices.Sorted(mapKeys(names)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("the settings form has the fields %v, want %v: the condition has its own form", got, want)
	}
	if got := buttons(settings); len(got) != 1 || got["Save changes"] != "submit" {
		t.Errorf("the settings form's buttons are %v, want one Save changes", got)
	}
	condition := element(doc, "condition-form")
	if got, want := attr(
		condition,
		"data-on:submit",
	), "@post('/monitors/"+itoa(
		id,
	)+"/condition', {contentType: 'form'})"; got != want {
		t.Errorf("the condition form's data-on:submit = %q, want %q", got, want)
	}
	if got := attr(condition, "data-show"); got != "$_editCondition" {
		t.Errorf("the condition form shows on %q, want $_editCondition", got)
	}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// timelineTexts are the timeline's entries, newest first.
func timelineTexts(t *testing.T, doc *html.Node) []string {
	t.Helper()
	tl := element(doc, "timeline")
	if tl == nil {
		t.Fatal("no timeline")
	}
	var got []string
	for _, li := range elements(tl, func(n *html.Node) bool { return n.Data == "li" }) {
		got = append(got, text(li))
	}
	return got
}

func TestTimelineListsWhatHappenedAndCountsUnchangedChecks(t *testing.T) {
	e := newEnv(t)
	id := seedActiveAt(t, e.store, t0)
	got := timelineTexts(t, monitorDoc(t, e, id))

	want := []string{
		"3 checks with the same answer", "Notification muted", "Weekly cross-check", "Notification sent",
		"Answer changed", "40 checks with the same answer", "Notification failed", "Answer changed",
		"40 checks with the same answer", "Recipe repaired", "Recipe failed", "Recipe failed", "2 checks failed",
		"20 checks with the same answer", "Claude explored the page",
	}
	if len(got) != len(want) {
		t.Fatalf("timeline has %d entries, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("entry %d = %q, want it to contain %q", i, got[i], want[i])
		}
	}
	for i, detail := range map[int]string{
		0:  "3 min ago",
		1:  "No check has succeeded for a day.",
		2:  "In stock",
		3:  "In stock, ships in 2 days — https://firewalla.com/products/gold-pro",
		4:  "In stock, ships in 2 days",
		5:  "The answer stayed the same for 19 hours",
		6:  slackErr,
		10: "the extract was empty after 15 s",
		12: "net::ERR_CONNECTION_TIMED_OUT",
		14: "Sold out",
	} {
		if !strings.Contains(got[i], detail) {
			t.Errorf("entry %d = %q, want it to contain %q", i, got[i], detail)
		}
	}
}

func TestTimelineKeepsAboutFiftyEntries(t *testing.T) {
	e := newEnv(t)
	id := seed(t, e.store, seedMonitor{question: "q", status: "active", answer: "a", met: new(false), interval: 5})
	for i := range 80 {
		addCheck(t, e.store, t0, id, seedCheck{
			kind: "routine", outcome: "changed", ago: time.Duration(80-i) * time.Hour,
			answer: fmt.Sprintf("answer %d", i), met: new(false),
		})
		addCheck(
			t,
			e.store,
			t0,
			id,
			seedCheck{kind: "routine", outcome: "unchanged", ago: time.Duration(80-i)*time.Hour - time.Minute},
		)
	}
	got := timelineTexts(t, monitorDoc(t, e, id))
	if len(got) < 45 || len(got) > 55 {
		t.Errorf("the timeline has %d entries, want about 50", len(got))
	}
	if !strings.Contains(got[0], "1 check with the same answer") || !strings.Contains(got[1], "answer 79") {
		t.Errorf("the timeline starts %q, want the newest first", got[:2])
	}
}

func TestPausedAndBrokenPagesShowTheirStatusAndControls(t *testing.T) {
	e := newEnv(t)
	paused := seed(
		t,
		e.store,
		seedMonitor{question: "Is the concert on?", status: "paused", answer: "Yes", met: new(true), interval: 60},
	)
	broken := seedBrokenAt(t, e.store, t0)

	doc := monitorDoc(t, e, paused)
	wantText(t, "the paused header", element(doc, "monitor-header"), "Yes", "Last answer", "Paused")
	b := buttons(element(doc, "monitor-body"))
	if _, ok := b["Pause"]; ok || b["Resume"] != "@post('/monitors/"+itoa(paused)+"/resume')" {
		t.Errorf("a paused monitor's buttons are %v, want Resume and no Pause", b)
	}
	wantText(t, "the paused last check", element(doc, "last-check"), "No checks yet")
	wantText(t, "the paused facts", element(doc, "monitor-facts"), "Not while paused")

	doc = monitorDoc(t, e, broken)
	wantText(t, "the broken header", element(doc, "monitor-header"), "Unknown", "The app can't read the answer",
		"Last confirmed 28 hours ago", "Broken", "Last known answer", "$199")
	wantText(t, "the broken timeline", element(doc, "timeline"), "Notification sent", "Repair failed",
		"the page doesn't contain what the question asks about", "30 checks with the same answer")
	if got := buttons(element(doc, "monitor-body"))["Re-explore"]; got != "@post('/monitors/"+itoa(
		broken,
	)+"/reexplore')" {
		t.Errorf("a broken monitor doesn't offer Re-explore beside its answer: %q", got)
	}
}

func TestMonitorPageOfAMissingMonitorIs404(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/monitors/42", "/monitors/abc"} {
		if rec := e.do(t, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, rec.Code)
		}
	}
}

const (
	xssJS        = `"><script>alert(3)</script>'); fetch('//evil')`
	xssCondition = `it's "in stock" <b onmouseover=alert(4)>`
	xssStep      = `Read "<img src=x onerror=alert(5)>"`
)

// checkOnlyEscaped fails if any hostile value escaped element content in page. Each must be in a text node, and no
// attribute may hold any part of one.
func checkOnlyEscaped(t *testing.T, where, page string, values ...string) {
	t.Helper()
	checkNoRawMarkup(t, where, page, "<script>alert", "<img src=x", "<b onmouseover")
	found := map[string]bool{}
	visit(parse(t, page), func(n *html.Node) {
		if n.Type == html.ElementNode {
			checkElementInert(t, where, n, "alert(", "<script", "evil", "$_filter='x'")
		}
		if n.Type != html.TextNode {
			return
		}
		for _, v := range values {
			if strings.Contains(n.Data, v) {
				found[v] = true
			}
		}
	})
	for _, v := range values {
		if !found[v] {
			t.Errorf("%s: %q isn't in any text node", where, v)
		}
	}
}

func TestMonitorPagesShowPageDerivedTextOnlyEscaped(t *testing.T) {
	e := newEnv(t)
	proposal := seed(t, e.store, seedMonitor{
		question: xssQuestion, status: "awaiting_confirmation", answer: xssAnswer,
		met: new(true), interval: 30, condition: xssCondition, intervalReason: xssAnswer,
	})
	c := addCheck(
		t,
		e.store,
		t0,
		proposal,
		seedCheck{kind: "exploration", outcome: "succeeded", ago: time.Minute, answer: xssAnswer},
	)
	addRecipe(t, e.store, t0, proposal, c, "https://shop.example.com/item?q=\"><script>alert(6)</script>", xssJS)
	checkOnlyEscaped(
		t,
		"awaiting confirmation",
		e.do(t, http.MethodGet, "/monitors/"+itoa(proposal), nil).Body.String(),
		xssQuestion,
		xssAnswer,
		xssCondition,
		xssJS,
	)

	active := seed(t, e.store, seedMonitor{
		question: xssQuestion, status: "active", answer: xssAnswer, met: new(true),
		interval: 30, condition: xssCondition,
	})
	addCheck(t, e.store, t0, active, seedCheck{kind: "routine", outcome: "recipe_failure", ago: time.Hour, err: xssJS})
	addCheck(
		t,
		e.store,
		t0,
		active,
		seedCheck{kind: "routine", outcome: "changed", ago: time.Minute, answer: xssAnswer},
	)
	checkOnlyEscaped(t, "active", e.do(t, http.MethodGet, "/monitors/"+itoa(active), nil).Body.String(),
		xssQuestion, xssAnswer, xssCondition, xssJS)

	exploring := seed(t, e.store, seedMonitor{question: xssQuestion, status: "exploring"})
	ec := addCheck(t, e.store, t0, exploring, seedCheck{kind: "exploration", ago: time.Minute})
	addStep(t, e.store, ec, t0, xssStep)
	checkOnlyEscaped(t, "exploring", e.do(t, http.MethodGet, "/monitors/"+itoa(exploring), nil).Body.String(),
		xssQuestion, xssStep)

	failed := seed(t, e.store, seedMonitor{question: xssQuestion, status: "exploration_failed"})
	addCheck(t, e.store, t0, failed, seedCheck{kind: "exploration", outcome: "failed", ago: time.Minute, err: xssJS})
	checkOnlyEscaped(t, "exploration failed", e.do(t, http.MethodGet, "/monitors/"+itoa(failed), nil).Body.String(),
		xssQuestion, xssJS)
}

func TestConfirmStartsMonitoringWithTheEditedConditionAndInterval(t *testing.T) {
	e := newEnv(t)
	e.seedThrough(t, 5)
	code, body := e.postForm(t, "/monitors/5/confirm", url.Values{"condition": {"a spot is free"}, "interval": {"45"}})
	if code != http.StatusNoContent {
		t.Errorf("POST /monitors/5/confirm: status %d (%s), want 204", code, body)
	}
	if calls := e.actions.called(); !slices.Equal(calls, []string{`Confirm 5 "a spot is free" 45`}) {
		t.Errorf("service calls %v", calls)
	}
}

func TestConfirmShowsItsRefusalsInline(t *testing.T) {
	for _, tt := range []struct {
		name     string
		err      error
		interval string
		want     string
	}{
		{"interval under 5", fmt.Errorf("%w: 3 minutes", monitor.ErrIntervalTooShort), "3", "The interval must be at least 5 minutes."},
		{
			"budget used up", fmt.Errorf("monitor 5: judge the condition: %w", spend.ErrBudgetExhausted), "30",
			"This month's AI budget is used up.",
		},
		{"empty condition", monitor.ErrEmptyCondition, "30", "Enter a condition."},
		{"not a number", nil, "half an hour", "Enter the interval in whole minutes."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t)
			e.seedThrough(t, 5)
			e.actions.err = tt.err
			code, got := e.postForm(t, "/monitors/5/confirm", url.Values{"condition": {"c"}, "interval": {tt.interval}})
			if code != http.StatusOK {
				t.Fatalf("status %d (%s), want 200 with the message", code, got)
			}
			msg := element(parse(t, got), "confirm-message")
			if msg == nil || !strings.Contains(text(msg), tt.want) {
				t.Errorf("patched %q, want #confirm-message with %q", got, tt.want)
			}
		})
	}
}

func TestDiscardRetryAndCancelCallTheService(t *testing.T) {
	e := newEnv(t)
	e.seedThrough(t, 3)
	for _, tt := range []struct{ path, call string }{
		{"/monitors/3/discard", "Discard 3"},
		{"/monitors/3/retry", "RetryExploration 3"},
		{"/monitors/3/cancel", "CancelExploration 3"},
	} {
		e.actions.calls = nil
		if rec := e.do(t, http.MethodPost, tt.path, nil); rec.Code != http.StatusNoContent {
			t.Errorf("POST %s: status %d, want 204", tt.path, rec.Code)
		}
		if calls := e.actions.called(); !slices.Equal(calls, []string{tt.call}) {
			t.Errorf("POST %s: service calls %v, want [%s]", tt.path, calls, tt.call)
		}
	}

	e.health.aiEnabled = false
	e.actions.calls = nil
	if rec := e.do(t, http.MethodPost, "/monitors/3/retry", nil); rec.Code != http.StatusConflict {
		t.Errorf("Retry without an API key: status %d, want 409", rec.Code)
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Errorf("Retry without an API key reached the service: %v", calls)
	}
}

func TestMonitorSettingsAreValidatedAndSaved(t *testing.T) {
	e := newEnv(t)
	e.seedThrough(t, 5)
	form := url.Values{
		"interval": {"60"}, "notify_rule": {"any_change"}, "muted": {"on"},
		"override_urls": {"ntfy://ntfy.sh/topic\r\n\r\n generic+https://example.com/hook \r\n"},
	}
	code, got := e.postForm(t, "/monitors/5/settings", form)
	if code != http.StatusOK || !strings.Contains(text(element(parse(t, got), "settings-message")), "Saved.") {
		t.Errorf("valid settings: status %d, patched %q; want Saved.", code, got)
	}
	want := `UpdateSettings 5 60 "any_change" true "ntfy://ntfy.sh/topic\ngeneric+https://example.com/hook"`
	if calls := e.actions.called(); !slices.Equal(calls, []string{want}) {
		t.Errorf("service calls %v, want [%s]", calls, want)
	}

	e.actions.calls = nil
	form.Del("muted")
	form.Set("override_urls", "ntfy://ntfy.sh/topic\nnope://x")
	code, got = e.postForm(t, "/monitors/5/settings", form)
	msg := element(parse(t, got), "settings-message")
	if code != http.StatusOK || msg == nil || !strings.Contains(text(msg), "Line 2") {
		t.Errorf("an invalid override URL: status %d, patched %q; want a message naming line 2", code, got)
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Errorf("an invalid override URL reached the service: %v", calls)
	}

	for _, tt := range []struct {
		err  error
		form url.Values
		want string
	}{
		{nil, url.Values{"interval": {"soon"}, "notify_rule": {"becomes_true"}}, "Enter the interval in whole minutes."},
		{
			fmt.Errorf("%w: 2", monitor.ErrIntervalTooShort),
			url.Values{"interval": {"2"}, "notify_rule": {"becomes_true"}},
			"at least 5 minutes",
		},
	} {
		e.actions.err = tt.err
		_, got := e.postForm(t, "/monitors/5/settings", tt.form)
		if msg := element(parse(t, got), "settings-message"); msg == nil || !strings.Contains(text(msg), tt.want) {
			t.Errorf("settings %v: patched %q, want %q", tt.form, got, tt.want)
		}
	}
}

func TestEditConditionShowsItsResultInline(t *testing.T) {
	e := newEnv(t)
	e.seedThrough(t, 5)
	rec := e.do(t, http.MethodPost, "/monitors/5/condition", url.Values{"condition": {"  in stock \n"}})
	got := patched(t, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	doc := parse(t, got)
	if msg := element(doc, "condition-message"); msg == nil || !strings.Contains(text(msg), "Saved.") {
		t.Errorf("an edited condition: patched %q; want Saved.", got)
	}
	if c := element(doc, "condition-text"); c == nil || text(c) != "in stock" {
		t.Errorf("an edited condition: patched %q; want the new condition shown", got)
	}
	if !strings.Contains(rec.Body.String(), `"_editCondition":false`) {
		t.Errorf("an edited condition: sent %q; want the form closed", rec.Body.String())
	}

	e.actions.err = fmt.Errorf("monitor 5: judge the condition: %w", spend.ErrBudgetExhausted)
	rec = e.do(t, http.MethodPost, "/monitors/5/condition", url.Values{"condition": {"in stock"}})
	got = patched(t, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	if msg := element(
		parse(t, got),
		"condition-message",
	); msg == nil ||
		!strings.Contains(text(msg), "budget is used up") {
		t.Errorf("a refused condition: patched %q, want the budget message", got)
	}
	if strings.Contains(rec.Body.String(), "_editCondition") || element(parse(t, got), "condition-text") != nil {
		t.Error("a refused condition closes the form or shows the condition as saved")
	}
}

func (e *testEnv) openMonitorStream(t *testing.T, id int64) *streamClient {
	t.Helper()
	baseURL, _ := e.startServer(t, DefaultTimeouts)
	return openStreamURL(t, baseURL+"/stream/monitors/"+itoa(id))
}

func TestMonitorStreamFirstSendsEveryPiece(t *testing.T) {
	e := newEnv(t)
	active := seedActiveAt(t, e.store, t0)
	exploring, _ := seedExploringAt(t, e.store, t0)

	ev := e.openMonitorStream(t, active).next(t)
	for _, id := range []string{"monitor-body", "monitor-header", "timeline", "last-check", "monitor-cost", "banners"} {
		if !ev.has(id) {
			t.Errorf("the active monitor's first event lacks #%s", id)
		}
	}
	ev = e.openMonitorStream(t, exploring).next(t)
	for _, id := range []string{"monitor-body", "monitor-header", "feed", "exploration-cost", "banners"} {
		if !ev.has(id) {
			t.Errorf("the exploring monitor's first event lacks #%s", id)
		}
	}
}

func TestMonitorStreamSendsTheFeedForAStepAndTheCostForSpend(t *testing.T) {
	e := newEnv(t)
	id, checkID := seedExploringAt(t, e.store, t0)
	other, otherCheck := seedExploringAt(t, e.store, t0)
	stream := e.openMonitorStream(t, id)
	stream.next(t)

	// Another monitor's events send nothing; had they, the next event would be about it.
	addStep(t, e.store, otherCheck, t0, "Clicked the other monitor's button")
	e.bus.Publish(events.Event{Kind: events.KindExplorationStep, MonitorID: other, At: t0})
	e.bus.Publish(events.Event{Kind: events.KindStatusChanged, MonitorID: other, At: t0})
	addStep(t, e.store, checkID, t0, "Clicked “Check availability”")
	e.bus.Publish(events.Event{Kind: events.KindExplorationStep, MonitorID: id, At: t0})

	ev := stream.next(t)
	if !ev.has("feed") || ev.has("monitor-body") || ev.has("exploration-cost") {
		t.Errorf("a step sent %q, want only the feed", ev.html())
	}
	if !strings.Contains(ev.html(), "Clicked “Check availability”") || strings.Contains(ev.html(), "other monitor") {
		t.Errorf("the feed %q lacks the new step, or has the other monitor's", ev.html())
	}

	addSpend(t, e.store, id, checkID, t0, 0.04)
	e.bus.Publish(events.Event{Kind: events.KindSpendChanged, MonitorID: id, At: t0})
	ev = stream.next(t)
	if !ev.has("exploration-cost") || ev.has("feed") || !strings.Contains(ev.html(), "$0.12") {
		t.Errorf("spend sent %q, want only the cost, now $0.12", ev.html())
	}
}

func TestMonitorStreamSendsTheBodyWhenTheStatusChanges(t *testing.T) {
	e := newEnv(t)
	id, checkID := seedExploringAt(t, e.store, t0)
	stream := e.openMonitorStream(t, id)
	stream.next(t)

	q := e.store.Q()
	addRecipe(t, e.store, t0, id, checkID, "https://firewalla.com/products/gold-pro", "document.title")
	if err := q.FinishCheckOutcome(t.Context(), db.FinishCheckOutcomeParams{
		FinishedAt: ns(ts(t0)), Outcome: ns("succeeded"), ID: checkID,
	}); err != nil {
		t.Fatal(err)
	}
	if err := q.RecordProposal(t.Context(), db.RecordProposalParams{
		Condition: ns(
			"it is in stock",
		),
		IntervalMinutes: sql.NullInt64{Int64: 30, Valid: true},
		IntervalReason:  ns("r"),
		LastExtract:     ns("x"),
		LastAnswer:      ns("In stock"),
		ID:              id,
	}); err != nil {
		t.Fatal(err)
	}
	e.bus.Publish(events.Event{Kind: events.KindStatusChanged, MonitorID: id, At: t0})

	ev := stream.next(t)
	if !ev.has("monitor-body") || !ev.has("confirm-form") {
		t.Errorf("the change to awaiting confirmation sent %q, want the whole body with the confirm form", ev.html())
	}
}

func TestMonitorStreamUpdatesTheTimelineOnACheck(t *testing.T) {
	e := newEnv(t)
	id := seedActiveAt(t, e.store, t0)
	stream := e.openMonitorStream(t, id)
	stream.next(t)

	addCheck(t, e.store, t0, id, seedCheck{
		kind: "routine", outcome: "changed", ago: 10 * time.Second,
		answer: "Sold out again", met: new(false),
	})
	e.bus.Publish(events.Event{Kind: events.KindCheckFinished, MonitorID: id, At: t0})

	ev := stream.next(t)
	for _, piece := range []string{"monitor-header", "timeline", "last-check"} {
		if !ev.has(piece) {
			t.Errorf("a finished check's event lacks #%s", piece)
		}
	}
	if ev.has("monitor-body") || ev.has("settings-form") || ev.has("condition-form") {
		t.Error("a finished check re-sends the body or a form, which would reset what the person is typing")
	}
	if !strings.Contains(ev.html(), "Sold out again") {
		t.Errorf("the timeline lacks the new answer:\n%s", ev.html())
	}
}

func TestMonitorStreamSendsTheBrowserToTheDashboardWhenTheMonitorIsGone(t *testing.T) {
	e := newEnv(t)
	id := seedFailedAt(t, e.store, t0)
	stream := e.openMonitorStream(t, id)
	stream.next(t)

	if err := e.store.Q().DeleteMonitor(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	e.bus.Publish(events.Event{Kind: events.KindStatusChanged, MonitorID: id, At: t0})
	if ev := stream.next(t); !strings.Contains(ev.html(), redirectTo("/")) {
		t.Errorf("after the delete the stream sent %q, want a redirect to /", ev.html())
	}

	// A stream opened after the delete finds no monitor of the person's, like any other route about one.
	if rec := e.do(t, http.MethodGet, "/stream/monitors/"+itoa(id), nil); rec.Code != http.StatusNotFound {
		t.Errorf("a stream for a deleted monitor: status %d, want 404", rec.Code)
	}
}

func TestMonitorStreamResendsRelativeTimesEvery15Seconds(t *testing.T) {
	e := newEnv(t)
	id := seedActiveAt(t, e.store, t0)
	stream := e.openMonitorStream(t, id)
	stream.next(t)
	if d := <-e.clock.started; d != 15*time.Second {
		t.Fatalf("the stream ticks every %s, want 15s", d)
	}

	e.clock.advance(time.Hour)
	e.clock.tick(t)
	ev := stream.next(t)
	for _, piece := range []string{"timeline", "last-check", "monitor-facts", "banners"} {
		if !ev.has(piece) {
			t.Errorf("the tick's event lacks #%s", piece)
		}
	}
	if ev.has("monitor-body") {
		t.Error("the tick re-sends the whole body")
	}
	if !strings.Contains(ev.html(), "1 hour ago") {
		t.Errorf("an hour later the last check isn't 1 hour ago:\n%s", ev.html())
	}
}

func TestScreenshotServesOnlyThisMonitorsFilesInTheScreenshotDirectory(t *testing.T) {
	e := newEnv(t)
	png := []byte("\x89PNG\r\n\x1a\nfake image")
	inside := filepath.Join(e.screenshots, "7-1764579600.png")
	if err := os.WriteFile(inside, png, 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(e.screenshots), "secret.png")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.screenshots, "link.png")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	id, good := seedProposalAt(t, e.store, t0, inside)
	_, otherCheck := seedProposalAt(t, e.store, t0, inside)
	shot := func(path string) int64 {
		return addCheck(
			t,
			e.store,
			t0,
			id,
			seedCheck{kind: "exploration", outcome: "succeeded", ago: time.Minute, screenshot: path},
		)
	}
	dotdot := shot(filepath.Join(e.screenshots, "..", "secret.png"))
	relative := shot("../secret.png")
	absolute := shot("/etc/passwd")
	symlink := shot(link)
	none := addCheck(t, e.store, t0, id, seedCheck{kind: "routine", outcome: "unchanged", ago: time.Minute})

	rec := e.do(t, http.MethodGet, screenshotURL(id, good), nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" ||
		rec.Body.String() != string(png) {
		t.Errorf("a screenshot in the directory: status %d, type %q, %d bytes; want the PNG", rec.Code,
			rec.Header().Get("Content-Type"), rec.Body.Len())
	}
	for name, path := range map[string]string{
		"../ in the stored path":      screenshotURL(id, dotdot),
		"a relative path outside":     screenshotURL(id, relative),
		"an absolute path outside":    screenshotURL(id, absolute),
		"a symlink out":               screenshotURL(id, symlink),
		"another monitor's check":     screenshotURL(id, otherCheck),
		"a check with none":           screenshotURL(id, none),
		"no such check":               screenshotURL(id, 999),
		"no check":                    "/monitors/" + itoa(id) + "/screenshot",
		"a check that isn't a number": "/monitors/" + itoa(id) + "/screenshot?check=../1",
	} {
		rec := e.do(t, http.MethodGet, path, nil)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s (%s): status %d, want 404", name, path, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), "root:") {
			t.Errorf("%s: the body leaks a file: %q", name, rec.Body.String())
		}
	}
}

func TestFormRefusalOfAnUnknownErrorIs500(t *testing.T) {
	e := newEnv(t)
	e.seedThrough(t, 5)
	e.actions.err = errors.New("disk on fire")
	code, _ := e.postForm(t, "/monitors/5/confirm", url.Values{"condition": {"c"}, "interval": {"30"}})
	if code != http.StatusInternalServerError {
		t.Errorf("an unknown error: status %d, want 500", code)
	}
}
