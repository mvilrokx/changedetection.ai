//go:build integration

package agent

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"changedetection/internal/policy"
)

func TestExecutorRoutesMembersWithTheirInputs(t *testing.T) {
	b := connectBrowser(t)
	site := policy.Site{Domain: "testpages"}
	s, err := b.NewSession(t.Context(), site)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	x := &browserExecutor{browser: b, session: s, site: site}
	run := func(name, input string) (string, error) {
		content, err := x.Member(t.Context(), name, json.RawMessage(input))
		if err != nil {
			return "", err
		}
		return content[0].OfText.Text, nil
	}
	mustRun := func(name, input string) string {
		t.Helper()
		out, err := run(name, input)
		if err != nil {
			t.Fatalf("%s %s: %v", name, input, err)
		}
		return out
	}
	evalJS := func(js string) any {
		t.Helper()
		v, err := s.Eval(t.Context(), js)
		if err != nil {
			t.Fatalf("Eval(%q): %v", js, err)
		}
		return v
	}

	mustRun("navigate", `{"url": "http://testpages/form.html"}`)
	m := regexp.MustCompile(`combobox "Colour" \[(ref_\d+)\]`).
		FindStringSubmatch(mustRun("find", `{"query": "colour"}`))
	if m == nil {
		t.Fatal("find(colour) lists no combobox with a ref")
	}
	ref := m[1]
	if got := mustRun(
		"form_input",
		`{"target": {"type": "ref", "ref": "`+ref+`"}, "value": "Blue"}`,
	); got != "Set "+ref+"." {
		t.Errorf("form_input result = %q, want %q", got, "Set "+ref+".")
	}
	if got := evalJS(`document.getElementById("colour").value`); got != "b" {
		t.Errorf("after form_input Blue, the select's value = %#v, want %q", got, "b")
	}

	full, shallow := mustRun("read_page", `{}`), mustRun("read_page", `{"depth": 1}`)
	if strings.Count(shallow, "\n") >= strings.Count(full, "\n") {
		t.Errorf("read_page with depth 1 = %q, want fewer lines than without:\n%s", shallow, full)
	}
	if _, err := run("read_page", `{"depth": 0}`); err == nil {
		t.Error("read_page with depth 0 succeeded, want an error")
	}

	mustRun("navigate", `{"url": "http://testpages/scroll.html"}`)
	at := `"target": {"type": "coordinate", "x": 640, "y": 360}, "scroll_direction": "down"`
	if got := mustRun("scroll", "{"+at+"}"); got != "Scrolled down by 3." {
		t.Errorf("scroll result = %q, want the default 3 notches", got)
	}
	if got := evalJS("window.scrollY"); got != 300.0 {
		t.Errorf("after scrolling down by the default, scrollY = %#v, want 300", got)
	}
	if _, err := run("scroll", "{"+at+`, "scroll_amount": 11}`); err == nil {
		t.Error("scroll with scroll_amount 11 succeeded, want an error")
	}
}

func TestExecutorAddsADismissedDialogToTheNextResult(t *testing.T) {
	b := connectBrowser(t)
	site := policy.Site{Domain: "testpages"}
	s, err := b.NewSession(t.Context(), site)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	x := &browserExecutor{browser: b, session: s, site: site}
	run := func(name, input string) []string {
		t.Helper()
		content, err := x.Member(t.Context(), name, json.RawMessage(input))
		if err != nil {
			t.Fatalf("%s %s: %v", name, input, err)
		}
		var texts []string
		for _, c := range content {
			texts = append(texts, c.OfText.Text)
		}
		return texts
	}

	run("navigate", `{"url": "http://testpages/dialog.html"}`)
	m := regexp.MustCompile(`button "Say hi" \[(ref_\d+)\]`).FindStringSubmatch(run("find", `{"query": "say hi"}`)[0])
	if m == nil {
		t.Fatal("find(say hi) lists no button with a ref")
	}
	want := []string{"Clicked.", "A dialog was dismissed: alert"}
	if got := run("left_click", `{"target": {"type": "ref", "ref": "`+m[1]+`"}}`); !slices.Equal(got, want) {
		t.Errorf("left_click on the button that calls alert() = %q, want %q", got, want)
	}
	if got := run("get_page_text", `{}`); len(got) != 1 || strings.Contains(got[0], "dialog") {
		t.Errorf("the result after that = %q, want the page text alone", got)
	}
}

// serve starts handler on port 80 of the test container, which the browser reaches through the proxy as
// http://inttest/. The proxy allows only ports 80 and 443, and the tests run one at a time, so each can have the port.
func serve(t *testing.T, handler http.Handler) {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:80")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: handler}}
	srv.Start()
	t.Cleanup(srv.Close)
}

func TestReportRejectsARecipeThatDoesNotRun(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		js      string
		message string
	}{
		{
			"transient", http.StatusServiceUnavailable, `document.body.innerText`,
			"The app couldn't load the recipe URL just now: the page answered HTTP 503 Service Unavailable; " +
				"try again or choose another URL.",
		},
		{
			"recipe failure", http.StatusNotFound, `document.body.innerText`,
			"The app ran the recipe and it failed: the page answered HTTP 404 Not Found. " +
				"Test the recipe with javascript_exec on its URL, fix it and call report_result again.",
		},
		{
			"extract over 2,000 characters", http.StatusOK, `"x".repeat(2001)`,
			"The recipe's extract has 2001 characters; it must have at most 2000. Return only what the question needs.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(tt.status)
				io.WriteString(w, "<p>Stock: 3</p>")
			}))
			x := &browserExecutor{browser: connectBrowser(t), site: policy.Site{Domain: "inttest"}}
			input, err := json.Marshal(map[string]any{
				"answer": "Yes, 3 are left.", "condition": "Any are left", "condition_met": true,
				"recipe":           map[string]any{"url": "http://inttest/stock", "extract_js": tt.js},
				"interval_minutes": 60, "interval_reason": "Stock changes daily.", "outcome": "answered",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, rejection, err := acceptReport(t.Context(), x, x.site, input)
			if err != nil {
				t.Fatalf("acceptReport: %v", err)
			}
			if rejection != tt.message {
				t.Errorf("acceptReport's rejection = %q, want %q", rejection, tt.message)
			}
		})
	}
}
