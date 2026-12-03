package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

func TestStepText(t *testing.T) {
	call := func(name, input string) toolCall {
		return toolCall{ID: "toolu_1", Name: name, ToolsetName: "browser", Input: json.RawMessage(input)}
	}
	report := func(input string) toolCall {
		return toolCall{ID: "toolu_1", Name: "report_result", Input: json.RawMessage(input)}
	}
	long := "https://shop.example/" + strings.Repeat("a", 300)
	tests := []struct {
		call toolCall
		want string
	}{
		{call("navigate", `{"url": "https://shop.example/p"}`), "Opened https://shop.example/p"},
		{call("navigate", `{"url": "back"}`), "Went back"},
		{call("navigate", `{"url": "forward"}`), "Went forward"},
		{call("navigate", `{"url": "reload"}`), "Reloaded the page"},
		{call("read_page", `{"filter": "interactive"}`), "Read the page"},
		{call("find", `{"query": "add to cart"}`), `Looked for "add to cart"`},
		{call("get_page_text", `{}`), "Read the page's text"},
		{call("screenshot", `{}`), "Took a screenshot"},
		{
			call("scroll", `{"target": {"type": "coordinate", "x": 1, "y": 2}, "scroll_direction": "down"}`),
			"Scrolled down",
		},
		{call("left_click", `{"target": {"type": "ref", "ref": "ref_12"}}`), "Clicked ref_12"},
		{call("left_click", `{"target": {"type": "coordinate", "x": 640, "y": 360}}`), "Clicked at 640, 360"},
		{call("form_input", `{"target": {"type": "ref", "ref": "ref_3"}, "value": "Blue"}`), "Filled in ref_3"},
		{call("wait", `{"duration": 2.5}`), "Waited 2.5 s"},
		{call("javascript_exec", `{"text": "document.title"}`), "Ran a script"},
		{call("hover", `{}`), "Used hover"},
		{
			report(`{"outcome": "answered", "recipe": {"url": "https://shop.example/p.js", "extract_js": "1"}}`),
			"Testing the recipe",
		},
		{report(`{"outcome": "answered", "recipe": null}`), "Reported an answer without a recipe"},
		{report(`{"outcome": "blocked", "recipe": null}`), "Reported a bot check that didn't clear"},
		{report(`{"outcome": "needs_login", "recipe": null}`), "Reported that the answer needs a login"},
		{report(`{"outcome": "not_found", "recipe": null}`), "Reported that the page doesn't have the answer"},
		{report(`{"outcome": "maybe"}`), "Reported a result"},
		{toolCall{ID: "toolu_1", Name: "navigate", Input: json.RawMessage(`{}`)}, "Called navigate"},
		// The model chooses what's in a step, and the page can steer the model, so steps are one short line.
		{call("navigate", `{"url": "https://shop.example/a b\nc"}`), "Opened https://shop.example/abc"},
		{call("navigate", `{"url": "`+long+`"}`), "Opened " + long[:maxStepChars-len("Opened ")-1] + "…"},
	}
	for _, tt := range tests {
		if got := stepText(tt.call); got != tt.want {
			t.Errorf("stepText(%s %s) = %q, want %q", tt.call.Name, tt.call.Input, got, tt.want)
		}
	}
}

func TestStepLogRecordsStepsInOrder(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	m, err := s.Q().CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  store.LocalUserID,
		Question: "q", StartUrl: "https://shop.example/", Site: "shop.example", CreatedAt: at.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	c, err := s.Q().
		InsertCheck(ctx, db.InsertCheckParams{MonitorID: m.ID, Kind: "exploration", StartedAt: at.Format(time.RFC3339)})
	if err != nil {
		t.Fatalf("InsertCheck: %v", err)
	}
	// A clock off UTC and with nanoseconds, which the table's time format doesn't allow as they are.
	log := NewStepLog(s, func() time.Time { return at.Add(500 * time.Millisecond).In(time.FixedZone("CET", 3600)) })

	for _, text := range []string{"Opened https://shop.example/", "Read the page"} {
		if err = log.Step(ctx, c.ID, text); err != nil {
			t.Fatalf("Step(%q): %v", text, err)
		}
	}

	steps, err := s.Q().ListSteps(ctx, c.ID)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}
	want := []db.Step{
		{ID: steps[0].ID, CheckID: c.ID, Seq: 1, At: "2026-12-01T09:00:00Z", Text: "Opened https://shop.example/"},
		{ID: steps[1].ID, CheckID: c.ID, Seq: 2, At: "2026-12-01T09:00:00Z", Text: "Read the page"},
	}
	if len(steps) != 2 || steps[0] != want[0] || steps[1] != want[1] {
		t.Errorf("steps = %+v, want %+v", steps, want)
	}

	if err := log.Step(ctx, c.ID+1, "x"); err == nil {
		t.Error("Step for a check that doesn't exist succeeded, want an error")
	}
}
