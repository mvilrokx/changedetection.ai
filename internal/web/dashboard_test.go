package web

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"changedetection/internal/spend"
	"changedetection/internal/store"

	"golang.org/x/net/html"
)

// seedDashboard adds one monitor in each state the dashboard tells apart, and returns their IDs: met, not met, broken
// and paused.
func seedDashboard(t *testing.T, e *testEnv) (int64, int64, int64, int64) {
	t.Helper()
	return seedDashboardAt(t, e.store, t0)
}

func seedDashboardAt(t *testing.T, st *store.Store, now time.Time) (int64, int64, int64, int64) {
	t.Helper()
	met := seedAt(t, st, now, seedMonitor{
		question: "Is the Gold Pro in stock?", url: "https://firewalla.com/products/gold-pro", site: "firewalla.com",
		status: "active", answer: "In stock, ships in 2 days", met: new(true), interval: 30,
		checkedAgo: 40 * time.Second, nextCheckIn: 4 * time.Minute,
	})
	notMet := seedAt(t, st, now, seedMonitor{
		question: "Are there parking spots on Saturday?", url: "https://parking.example.org/sat", site: "example.org",
		status: "active", answer: "Sold out", met: new(false), interval: 120,
		checkedAgo: 3 * time.Minute, nextCheckIn: 10 * time.Minute, failedNotifications: true,
	})
	broken := seedAt(t, st, now, seedMonitor{
		question: "What does the Switch X cost?", status: "broken", answer: "$199", met: new(false), interval: 60,
		stale: true, checkedAgo: 26 * time.Hour,
	})
	paused := seedAt(t, st, now, seedMonitor{
		question: "Is the concert on?", status: "paused", answer: "Yes", met: new(true), interval: 1440,
		checkedAgo: 5 * 24 * time.Hour,
	})
	return met, notMet, broken, paused
}

// element finds the element with id in doc.
func element(doc *html.Node, id string) *html.Node {
	if doc.Type == html.ElementNode && attr(doc, "id") == id {
		return doc
	}
	for c := doc.FirstChild; c != nil; c = c.NextSibling {
		if n := element(c, id); n != nil {
			return n
		}
	}
	return nil
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// text is the element's text with its whitespace collapsed.
func text(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data + " ")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// elements returns every element in doc for which keep is true.
func elements(doc *html.Node, keep func(*html.Node) bool) []*html.Node {
	var found []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && keep(n) {
			found = append(found, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return found
}

func parse(t *testing.T, page string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatalf("parse the HTML: %v", err)
	}
	return doc
}

func dashboardDoc(t *testing.T, e *testEnv) *html.Node {
	t.Helper()
	rec := e.do(t, http.MethodGet, "/", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /: status %d: %s", rec.Code, rec.Body)
	}
	return parse(t, rec.Body.String())
}

func TestDashboardRowShowsTheMonitor(t *testing.T) {
	e := newEnv(t)
	met, notMet, broken, paused := seedDashboard(t, e)
	doc := dashboardDoc(t, e)

	for _, tt := range []struct {
		id        int64
		want      []string
		buttons   []string
		attention string
		status    string
	}{
		{met, []string{
			"Is the Gold Pro in stock?", "firewalla.com", "In stock, ships in 2 days", "Condition met",
			"Active", "checked 40 sec ago", "every 30 min",
		}, []string{"Check now", "Pause", "Delete"}, "false", "active"},
		{notMet, []string{
			"Are there parking spots on Saturday?", "example.org", "Sold out", "Not met", "Active",
			"Notification failed", "checked 3 min ago", "every 2 hours",
		}, []string{"Check now", "Pause", "Delete"}, "true", "active"},
		{
			broken,
			[]string{"What does the Switch X cost?", "Broken", "Stale", "checked 26 hours ago", "every hour"},
			[]string{"Check now", "Pause", "Delete"},
			"true", "broken",
		},
		{
			paused,
			[]string{"Is the concert on?", "Paused", "checked 5 days ago", "every day"},
			[]string{"Check now", "Resume", "Delete"},
			"false", "paused",
		},
	} {
		row := element(doc, "monitor-"+itoa(tt.id))
		if row == nil {
			t.Fatalf("no row for monitor %d", tt.id)
		}
		got := text(row)
		for _, w := range tt.want {
			if !strings.Contains(got, w) {
				t.Errorf("monitor %d's row %q lacks %q", tt.id, got, w)
			}
		}
		var buttons []string
		for _, b := range elements(row, func(n *html.Node) bool { return n.Data == "button" }) {
			buttons = append(buttons, text(b))
		}
		if strings.Join(buttons, ",") != strings.Join(tt.buttons, ",") {
			t.Errorf("monitor %d's buttons = %v, want %v", tt.id, buttons, tt.buttons)
		}
		links := elements(row, func(n *html.Node) bool { return attr(n, "href") == "/monitors/"+itoa(tt.id) })
		if len(links) == 0 {
			t.Errorf("monitor %d's row doesn't link to /monitors/%d", tt.id, tt.id)
		}
		if a, s := attr(row, "data-attention"), attr(row, "data-status"); a != tt.attention || s != tt.status {
			t.Errorf("monitor %d: data-attention %q, data-status %q; want %q, %q", tt.id, a, s, tt.attention, tt.status)
		}
	}
	if strings.Contains(text(element(doc, "monitor-"+itoa(paused))), "Pause ") {
		t.Error("a paused monitor offers Pause")
	}
}

func TestDashboardButtonsPostTheirActions(t *testing.T) {
	e := newEnv(t)
	_, _, _, paused := seedDashboard(t, e)
	row := element(dashboardDoc(t, e), "monitor-"+itoa(paused))
	want := map[string]string{
		"Check now": "@post('/monitors/" + itoa(paused) + "/check')",
		"Resume":    "@post('/monitors/" + itoa(paused) + "/resume')",
		"Delete": "confirm('Delete this monitor and its history?') && @post('/monitors/" + itoa(
			paused,
		) + "/delete')",
	}
	for _, b := range elements(row, func(n *html.Node) bool { return n.Data == "button" }) {
		if got := attr(b, "data-on:click"); got != want[text(b)] {
			t.Errorf("%s: data-on:click = %q, want %q", text(b), got, want[text(b)])
		}
	}
}

func TestDashboardSummary(t *testing.T) {
	e := newEnv(t)
	seedDashboard(t, e)
	if _, err := e.ledger.Record(
		t.Context(),
		nil,
		nil,
		[]spend.Attempt{{Model: "claude-haiku-5-5", CostUSD: 0.42}},
	); err != nil {
		t.Fatal(err)
	}
	summary := element(dashboardDoc(t, e), "summary")
	if summary == nil {
		t.Fatal("no summary")
	}
	got := text(summary)
	for _, w := range []string{
		"4 monitors", "2 active", "1 paused", "1 broken", "2 need attention",
		"$0.42 of $10.00", "Connected", "in 4 min",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("summary %q lacks %q", got, w)
		}
	}

	e.health.SetBrowser(BrowserUnreachable)
	if got := text(element(dashboardDoc(t, e), "summary")); !strings.Contains(got, "Unreachable") {
		t.Errorf("summary %q doesn't say the browser is unreachable", got)
	}
}

func TestDashboardWithNoMonitorsSaysHowToStart(t *testing.T) {
	e := newEnv(t)
	rows := element(dashboardDoc(t, e), "monitor-rows")
	if got := text(rows); !strings.Contains(got, "No monitors yet") {
		t.Errorf("an empty dashboard shows %q", got)
	}
}

// showExpr is every expression a row's data-show may have: it compares the filter signal with our own values only.
var showExpr = regexp.MustCompile(`^\$_filter == 'all'( \|\| \$_filter == 'attention')?( \|\| \$_filter == 'paused')?$`)

func TestFiltersCompareOnlyOurOwnValues(t *testing.T) {
	e := newEnv(t)
	met, notMet, broken, paused := seedDashboard(t, e)
	doc := dashboardDoc(t, e)

	want := map[int64]string{
		met:    "$_filter == 'all'",
		notMet: "$_filter == 'all' || $_filter == 'attention'",
		broken: "$_filter == 'all' || $_filter == 'attention'",
		paused: "$_filter == 'all' || $_filter == 'paused'",
	}
	for id, w := range want {
		if got := attr(element(doc, "monitor-"+itoa(id)), "data-show"); got != w {
			t.Errorf("monitor %d: data-show %q, want %q", id, got, w)
		}
	}
	for _, row := range elements(doc, func(n *html.Node) bool { return attr(n, "class") == "monitor" }) {
		if !showExpr.MatchString(attr(row, "data-show")) {
			t.Errorf(
				"row %s: data-show %q isn't one of the filter expressions",
				attr(row, "id"),
				attr(row, "data-show"),
			)
		}
	}

	var filters []string
	for _, b := range elements(element(doc, "filters"), func(n *html.Node) bool { return n.Data == "button" }) {
		filters = append(filters, text(b)+": "+attr(b, "data-on:click"))
	}
	wantFilters := "All: $_filter = 'all',Needs attention: $_filter = 'attention',Paused: $_filter = 'paused'"
	if strings.Join(filters, ",") != wantFilters {
		t.Errorf("filters = %q, want %q", strings.Join(filters, ","), wantFilters)
	}
}

const (
	xssQuestion = `');alert(1);//<script>x</script>`
	xssAnswer   = `"><img src=x onerror=alert(2)>{{$_filter='x'}}`
)

// visit calls f on n and on every node below it, in document order.
func visit(n *html.Node, f func(*html.Node)) {
	f(n)
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		visit(c, f)
	}
}

// checkNoRawMarkup fails if page holds any of raws, which are page-derived markup that must only appear escaped.
func checkNoRawMarkup(t *testing.T, where, page string, raws ...string) {
	t.Helper()
	for _, raw := range raws {
		if strings.Contains(page, raw) {
			t.Errorf("%s: the page-derived markup %q is in the HTML unescaped", where, raw)
		}
	}
}

// checkElementInert fails if an attribute of the element n holds any of bad, or n is an inline script.
func checkElementInert(t *testing.T, where string, n *html.Node, bad ...string) {
	t.Helper()
	for _, a := range n.Attr {
		for _, b := range bad {
			if strings.Contains(a.Val, b) {
				t.Errorf("%s: attribute %s=%q of <%s> holds page-derived text", where, a.Key, a.Val, n.Data)
			}
		}
	}
	if n.Data == "script" && n.FirstChild != nil {
		t.Errorf("%s: an inline <script> holds %q", where, n.FirstChild.Data)
	}
}

// checkEscaped fails if the hostile question or answer escaped its element content anywhere in page.
func checkEscaped(t *testing.T, where, page string) {
	t.Helper()
	checkNoRawMarkup(t, where, page, "<script>x", "<img src=x")
	var inText []string
	visit(parse(t, page), func(n *html.Node) {
		if n.Type == html.ElementNode {
			checkElementInert(t, where, n, "alert(", "<script", "$_filter='x'")
		}
		if n.Type == html.TextNode && (strings.Contains(n.Data, xssQuestion) || strings.Contains(n.Data, xssAnswer)) {
			inText = append(inText, n.Data)
		}
	})
	if len(inText) != 2 {
		t.Errorf("%s: the question and answer are in %d text nodes (%q), want 2", where, len(inText), inText)
	}
}

func TestPageDerivedTextIsOnlyEverEscapedElementContent(t *testing.T) {
	e := newEnv(t)
	seed(
		t,
		e.store,
		seedMonitor{question: xssQuestion, status: "active", answer: xssAnswer, met: new(true), interval: 30},
	)
	checkEscaped(t, "GET /", e.do(t, http.MethodGet, "/", nil).Body.String())

	stream := e.openStream(t)
	checkEscaped(t, "the stream's first event", stream.next(t).html())
}

func TestTimesReadAsWords(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{40 * time.Second, "40 sec"},
		{3 * time.Minute, "3 min"},
		{59*time.Minute + 59*time.Second, "59 min"},
		{time.Hour, "1 hour"},
		{26 * time.Hour, "26 hours"},
		{47*time.Hour + 59*time.Minute, "47 hours"},
		{5 * 24 * time.Hour, "5 days"},
	} {
		if got := duration(tt.d); got != tt.want {
			t.Errorf("duration(%s) = %q, want %q", tt.d, got, tt.want)
		}
	}
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{2 * time.Second, "just now"},
		{40 * time.Second, "40 sec ago"},
		{time.Hour, "1 hour ago"},
	} {
		if got := ago(tt.d); got != tt.want {
			t.Errorf("ago(%s) = %q, want %q", tt.d, got, tt.want)
		}
	}
}
