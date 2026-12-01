//go:build integration

package agent

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
	"changedetection/internal/store"
)

// The test stack's services, as seen from a container on the sandbox network.
const (
	cdpAddr     = "browser:9223"
	productPage = "http://testpages/product.html"
	// Reads the page's product data, as a recipe for a real shop reads its product JSON.
	recipeJS = `JSON.parse(document.getElementById("product-data").textContent).available ? "in stock" : "sold out"`
)

func connectBrowser(t *testing.T) *browser.Browser {
	t.Helper()
	// Not t.Context(): it ends before cleanups run, and sessions must be closed while the connection is still up.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b, err := browser.Connect(ctx, cdpAddr)
	if err != nil {
		t.Fatalf("Connect(%q): %v", cdpAddr, err)
	}
	return b
}

func TestExploreAgainstAFakeClaude(t *testing.T) {
	report := map[string]any{
		"answer": "No. The Test Switch is sold out.", "condition": "The Test Switch can be bought", "condition_met": false,
		"recipe":           map[string]any{"url": productPage, "extract_js": recipeJS},
		"interval_minutes": 60, "interval_reason": "Stock changes a few times a day at most.", "outcome": "answered",
	}
	fake := &fakeClaude{t: t, responses: []string{
		turn(t, 1, memberUse(1, "navigate", map[string]any{"url": productPage})),
		turn(t, 2, memberUse(2, "read_page", map[string]any{})),
		turn(t, 3, memberUse(3, "javascript_exec", map[string]any{"text": recipeJS})),
		turn(t, 4, map[string]any{"type": "tool_use", "id": "toolu_4", "name": "report_result", "input": report}),
	}}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := anthropic.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"))

	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	ledger := spend.NewLedger(s, time.Now)

	res, err := NewExplorer(client, connectBrowser(t), spend.NewGate(ledger, time.Now), ledger, t.Output()).Explore(t.Context(), ExploreRequest{
		Kind:     KindExploration,
		Question: "Can the Test Switch be bought right now?",
		StartURL: productPage,
		Site:     policy.Site{Domain: "testpages"},
	})
	if err != nil {
		t.Fatalf("Explore: %v", err)
	}

	if res.Failure != "" {
		t.Fatalf("exploration failed: %s", res.Failure)
	}
	if res.Extract != "sold out" {
		t.Errorf("extract from the app-run recipe = %q, want %q", res.Extract, "sold out")
	}
	if r := res.Report; r.Recipe == nil || r.Recipe.ExtractJS != recipeJS || r.IntervalMinutes != 60 || r.ConditionMet {
		t.Errorf("report = %+v, want the scripted one", r)
	}
	if res.Turns != 4 || len(res.Attempts) != 4 {
		t.Errorf("turns = %d, attempts = %d; want 4 and 4", res.Turns, len(res.Attempts))
	}
	// Each turn: 1,000 input tokens at $4 and 100 output tokens at $20 per million.
	if !near(res.CostUSD(), 4*0.006) {
		t.Errorf("cost = $%.4f, want $%.4f", res.CostUSD(), 4*0.006)
	}
	if spent, err := ledger.MonthSpend(t.Context(), time.Now()); err != nil || !near(spent, res.CostUSD()) {
		t.Errorf("the ledger's month spend = $%.4f, %v; want $%.4f", spent, err, res.CostUSD())
	}
	if len(res.Screenshot) == 0 {
		t.Error("no screenshot of the exploration tab")
	}
	if len(fake.requests) != 4 {
		t.Fatalf("the fake received %d requests, want 4", len(fake.requests))
	}

	t.Run("request", func(t *testing.T) { checkRequest(t, fake.requests[0]) })

	t.Run("navigate result", func(t *testing.T) {
		req := fake.requests[1].body
		messages := req["messages"].([]any)
		// The member's tool_use goes back as it came, toolset_name included.
		use := messages[1].(map[string]any)["content"].([]any)[0].(map[string]any)
		if use["toolset_name"] != "browser" {
			t.Errorf("echoed tool_use = %v, want toolset_name browser", use)
		}
		result := lastToolResult(t, req)
		if result["toolset_name"] != "browser" || result["is_error"] != nil {
			t.Errorf("tool_result = %v, want toolset_name browser and no is_error", result)
		}
		content := result["content"].([]any)
		state := content[len(content)-1].(map[string]any)
		tab := state["tabs"].([]any)[0].(map[string]any)
		if state["type"] != "browser_state" || tab["url"] != productPage || tab["title"] != "Test Switch - Shop" ||
			tab["active"] != true {
			t.Errorf("last content block = %v, want browser_state for the product page", state)
		}
	})

	t.Run("read_page result", func(t *testing.T) {
		text := firstText(t, lastToolResult(t, fake.requests[2].body))
		if !strings.Contains(text, `button "Sold out" [ref_`) {
			t.Errorf("read_page text does not list the Sold out button with a ref:\n%s", text)
		}
	})

	t.Run("javascript_exec result", func(t *testing.T) {
		if text := firstText(t, lastToolResult(t, fake.requests[3].body)); text != "sold out" {
			t.Errorf("javascript_exec text = %q, want %q", text, "sold out")
		}
	})
}

func checkRequest(t *testing.T, req recordedRequest) {
	if !strings.Contains(req.beta, "server-side-fallback-2026-07-01") {
		t.Errorf("anthropic-beta = %q, want server-side-fallback-2026-07-01", req.beta)
	}
	checkRequestBody(t, req.body)
	prompt, _ := json.Marshal(req.body["messages"].([]any)[0])
	for _, want := range []string{"Can the Test Switch be bought right now?", productPage} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the first message does not contain %q: %s", want, prompt)
		}
	}
}

func lastToolResult(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	messages := body["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)
	result := last["content"].([]any)[0].(map[string]any)
	if last["role"] != "user" || result["type"] != "tool_result" {
		t.Fatalf("last message = %v, want a user message with a tool_result", last)
	}
	return result
}

func firstText(t *testing.T, result map[string]any) string {
	t.Helper()
	block := result["content"].([]any)[0].(map[string]any)
	if block["type"] != "text" {
		t.Fatalf("first content block = %v, want text", block)
	}
	return block["text"].(string)
}
