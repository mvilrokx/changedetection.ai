package web

import (
	"net/http"
	"regexp"
	"slices"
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

// rowActions returns the labels of the buttons in n's actions menu, then those of its other buttons and links that act
// on the monitor.
func rowActions(n *html.Node) ([]string, []string) {
	var menu, inline []string
	for _, b := range elements(n, func(n *html.Node) bool { return n.Data == "button" }) {
		if inMenu(b) {
			menu = append(menu, text(b))
		} else {
			inline = append(inline, text(b))
		}
	}
	for _, a := range elements(n, func(n *html.Node) bool { return n.Data == "a" && attr(n, "class") == "btn" }) {
		inline = append(inline, text(a))
	}
	return menu, inline
}

func inMenu(n *html.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Data == "details" && attr(p, "class") == "menu" {
			return true
		}
	}
	return false
}

func TestDashboardRowShowsTheMonitor(t *testing.T) {
	e := newEnv(t)
	met, notMet, broken, paused := seedDashboard(t, e)
	review, _ := seedProposalAt(t, e.store, t0, "")
	doc := dashboardDoc(t, e)

	for _, tt := range []struct {
		id        int64
		state     string
		want      []string
		menu      []string
		inline    []string
		attention string
		status    string
	}{
		{
			met, "Yes",
			[]string{"Is the Gold Pro in stock?", "firewalla.com", "In stock, ships in 2 days", "Active", "40 sec ago", "every 30 min"},
			[]string{"Check now", "Pause", "Delete"},
			nil, "false", "active",
		},
		{
			notMet, "No",
			[]string{
				"Are there parking spots on Saturday?", "example.org", "Sold out", "Notification failed", "3 min ago",
				"every 2 hours",
			},
			[]string{"Check now", "Pause", "Delete"},
			nil, "true", "active",
		},
		{
			broken, "Unknown",
			[]string{"What does the Switch X cost?", "The app can't read the answer from the page any more.", "Broken", "26 hours ago", "not checking"},
			[]string{"Check now", "Pause", "Delete"},
			[]string{"Re-explore"},
			"true", "broken",
		},
		{
			paused, "Yes",
			[]string{"Is the concert on?", "Last answer", "Paused", "5 days ago", "not checking"},
			[]string{"Resume", "Check now", "Delete"},
			nil, "false", "paused",
		},
		{
			review, "Yes",
			[]string{"Are there parking spots on Saturday?", "Proposed", "12 spots are free on Saturday", "Waiting for review", "No checks yet"},
			[]string{"Delete"},
			[]string{"Review"},
			"true", "awaiting_confirmation",
		},
	} {
		row := element(doc, "monitor-"+itoa(tt.id))
		if row == nil {
			t.Fatalf("no row for monitor %d", tt.id)
		}
		state := elements(row, func(n *html.Node) bool { return strings.HasPrefix(attr(n, "class"), "state ") })
		if len(state) != 1 || text(state[0]) != tt.state {
			t.Errorf("monitor %d's answer state isn't %q", tt.id, tt.state)
		}
		got := text(row)
		for _, w := range tt.want {
			if !strings.Contains(got, w) {
				t.Errorf("monitor %d's row %q lacks %q", tt.id, got, w)
			}
		}
		menu, inline := rowActions(row)
		if !slices.Equal(menu, tt.menu) || !slices.Equal(inline, tt.inline) {
			t.Errorf(
				"monitor %d: menu %v and inline actions %v, want %v and %v",
				tt.id,
				menu,
				inline,
				tt.menu,
				tt.inline,
			)
		}
		links := elements(row, func(n *html.Node) bool { return attr(n, "class") == "q" })
		if len(links) != 1 || attr(links[0], "href") != "/monitors/"+itoa(tt.id) || text(links[0]) == "" {
			t.Errorf("monitor %d's question isn't one link to /monitors/%d", tt.id, tt.id)
		}
		if a, s := attr(row, "data-attention"), attr(row, "data-status"); a != tt.attention || s != tt.status {
			t.Errorf("monitor %d: data-attention %q, data-status %q; want %q, %q", tt.id, a, s, tt.attention, tt.status)
		}
	}
}

func TestDashboardRowTalliesItsRecentChecks(t *testing.T) {
	e := newEnv(t)
	id := seedActiveAt(t, e.store, t0)
	row := element(dashboardDoc(t, e), "monitor-"+itoa(id))
	strip := elements(row, func(n *html.Node) bool { return attr(n, "class") == "ticks" })
	if len(strip) != 1 {
		t.Fatal("no tally strip")
	}
	if got := len(elements(strip[0], func(n *html.Node) bool { return n.Data == "i" })); got != 24 {
		t.Errorf("the strip has %d marks, want the last 24 checks", got)
	}
	if got, want := attr(
		strip[0],
		"aria-label",
	), "Last 24 checks: 23 with the same answer, 1 met the condition"; got != want {
		t.Errorf("the strip's label %q, want %q", got, want)
	}
}

func TestDashboardMenusCloseOnAClickOutsideOrEscape(t *testing.T) {
	e := newEnv(t)
	_, _, _, paused := seedDashboard(t, e)
	row := element(dashboardDoc(t, e), "monitor-"+itoa(paused))
	menus := elements(row, func(n *html.Node) bool { return n.Data == "details" })
	if len(menus) != 1 {
		t.Fatalf("the row has %d menus, want 1", len(menus))
	}
	if attr(menus[0], "data-on:click__outside") == "" ||
		!strings.Contains(attr(menus[0], "data-on:keydown__window"), "Escape") {
		t.Error("the menu doesn't close on a click outside and on Escape")
	}
	summary := elements(menus[0], func(n *html.Node) bool { return n.Data == "summary" })
	if len(summary) != 1 || attr(summary[0], "aria-labelledby") != "menu-"+itoa(paused)+" q-"+itoa(paused) {
		t.Error("the menu's button isn't named after the row's question")
	}
}

func TestDashboardButtonsPostTheirActions(t *testing.T) {
	e := newEnv(t)
	_, _, broken, paused := seedDashboard(t, e)
	doc := dashboardDoc(t, e)
	want := map[string]string{
		"Check now": "@post('/monitors/" + itoa(paused) + "/check')",
		"Resume":    "@post('/monitors/" + itoa(paused) + "/resume')",
		"Delete": "confirm('Delete this monitor and its history?') && @post('/monitors/" + itoa(
			paused,
		) + "/delete')",
	}
	for _, b := range elements(element(doc, "monitor-"+itoa(paused)), func(n *html.Node) bool { return n.Data == "button" }) {
		if got := attr(b, "data-on:click"); got != want[text(b)] {
			t.Errorf("%s: data-on:click = %q, want %q", text(b), got, want[text(b)])
		}
	}
	if got := buttons(element(doc, "monitor-"+itoa(broken)))["Re-explore"]; got != "@post('/monitors/"+itoa(
		broken,
	)+"/reexplore')" {
		t.Errorf("Re-explore: data-on:click = %q", got)
	}
}

func TestDashboardSummaryPutsWhatNeedsYouFirst(t *testing.T) {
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
	order := []string{
		"2 need you", "1 is broken and 1 couldn't send a notification",
		"2 conditions met", "Is the Gold Pro in stock? and 1 more",
		"Next check in 4 min", "AI spend this month $0.42 of $10.00",
	}
	last := -1
	for _, w := range order {
		i := strings.Index(got, w)
		if i < 0 {
			t.Errorf("summary %q lacks %q", got, w)
			continue
		}
		if i < last {
			t.Errorf("summary %q has %q out of order: want %q", got, w, order)
		}
		last = i
	}
	if strings.Contains(got, "Connected") || strings.Contains(got, "browser") {
		t.Errorf("summary %q shows the browser, which only a banner shows, and only when it's down", got)
	}
}

func TestDashboardSummaryWhenNothingNeedsYou(t *testing.T) {
	e := newEnv(t)
	seedMany(t, e, 2)
	wantText(t, "the summary", element(dashboardDoc(t, e), "summary"), "Nothing needs you", "No condition met yet")
}

func TestDashboardWithNoMonitorsSaysHowToStart(t *testing.T) {
	e := newEnv(t)
	rows := element(dashboardDoc(t, e), "monitor-rows")
	wantText(t, "an empty dashboard", rows, "No questions yet")
	if links := elements(rows, func(n *html.Node) bool { return attr(n, "href") == "/monitors/new" }); len(links) != 1 {
		t.Error("an empty dashboard doesn't link to Ask a question")
	}
}

// showExpr is every expression a row's data-show may have: it compares the filter signal with our own values only.
var showExpr = regexp.MustCompile(
	`^\$_filter == 'all'( \|\| \$_filter == 'met')?( \|\| \$_filter == 'attention')?( \|\| \$_filter == 'paused')?$`,
)

func TestFiltersCompareOnlyOurOwnValues(t *testing.T) {
	e := newEnv(t)
	met, notMet, broken, paused := seedDashboard(t, e)
	doc := dashboardDoc(t, e)

	want := map[int64]string{
		met:    "$_filter == 'all' || $_filter == 'met'",
		notMet: "$_filter == 'all' || $_filter == 'attention'",
		broken: "$_filter == 'all' || $_filter == 'attention'",
		paused: "$_filter == 'all' || $_filter == 'met' || $_filter == 'paused'",
	}
	for id, w := range want {
		if got := attr(element(doc, "monitor-"+itoa(id)), "data-show"); got != w {
			t.Errorf("monitor %d: data-show %q, want %q", id, got, w)
		}
	}
	for _, row := range elements(doc, func(n *html.Node) bool {
		return strings.HasPrefix(attr(n, "id"), "monitor-") && attr(n, "role") == "row"
	}) {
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
	wantFilters := "All 4: $_filter = 'all',Condition met 2: $_filter = 'met',Needs you 2: $_filter = 'attention'," +
		"Paused 1: $_filter = 'paused'"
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
	found := map[string]bool{}
	visit(parse(t, page), func(n *html.Node) {
		if n.Type == html.ElementNode {
			checkElementInert(t, where, n, "alert(", "<script", "$_filter='x'")
		}
		for _, v := range []string{xssQuestion, xssAnswer} {
			if n.Type == html.TextNode && strings.Contains(n.Data, v) {
				found[v] = true
			}
		}
	})
	if !found[xssQuestion] || !found[xssAnswer] {
		t.Errorf("%s: the question or the answer isn't in any text node", where)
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

func TestHeaderLinksEveryPageAndAsksAQuestionFromTheDashboard(t *testing.T) {
	e := newEnv(t)
	for path, primary := range map[string]bool{"/": true, "/settings": false, "/monitors/new": false} {
		doc := parse(t, e.do(t, http.MethodGet, path, nil).Body.String())
		header := elements(doc, func(n *html.Node) bool { return n.Data == "header" && attr(n, "class") == "top" })
		if len(header) != 1 {
			t.Fatalf("%s: no header", path)
		}
		var links []string
		for _, a := range elements(header[0], func(n *html.Node) bool { return n.Data == "a" }) {
			links = append(links, text(a)+" "+attr(a, "href"))
			if text(a) == "Ask a question" && strings.Contains(attr(a, "class"), "btn-primary") != primary {
				t.Errorf("%s: Ask a question is primary: %t, want %t", path, !primary, primary)
			}
		}
		want := []string{"Website monitor /", "All questions /", "Settings /settings", "Ask a question /monitors/new"}
		if !slices.Equal(links, want) {
			t.Errorf("%s: the header links %q, want %q", path, links, want)
		}
	}
}
