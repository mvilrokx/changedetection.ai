//go:build integration

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

// The test stack's services, as seen from a container on the sandbox network.
const (
	cdpAddr     = "browser:9223"
	productPage = "http://testpages/product.html"
	// Reads the page's product data, as a recipe for a real shop reads its product JSON.
	recipeJS = `JSON.parse(document.getElementById("product-data").textContent).available ? "in stock" : "sold out"`
)

var enabledMembers = []string{"get_page_text", "javascript_exec", "left_click", "navigate", "read_page", "screenshot", "wait"}

// fakeClaude serves scripted Messages API responses in order and records every request.
type fakeClaude struct {
	t         *testing.T
	responses []string

	mu       sync.Mutex
	requests []recordedRequest
}

type recordedRequest struct {
	beta string
	body map[string]any
}

func (f *fakeClaude) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		f.t.Errorf("fake Claude: unexpected request %s %s", r.Method, r.URL)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("fake Claude: read request: %v", err)
		return
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		f.t.Errorf("fake Claude: decode request: %v", err)
		return
	}
	f.mu.Lock()
	n := len(f.requests)
	f.requests = append(f.requests, recordedRequest{beta: r.Header.Get("anthropic-beta"), body: body})
	f.mu.Unlock()
	if n >= len(f.responses) {
		f.t.Errorf("fake Claude: request %d has no scripted response", n+1)
		// A 400, because the SDK retries a 5xx.
		http.Error(w, "no scripted response", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, f.responses[n])
}

// turn is a scripted response with one tool_use block, at 1,000 input and 100 output tokens of Opus 5.5.
func turn(t *testing.T, n int, block map[string]any) string {
	t.Helper()
	usage := map[string]any{
		"input_tokens": 1000, "output_tokens": 100, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
	}
	iteration := maps.Clone(usage)
	iteration["type"] = "message"
	iteration["model"] = "claude-opus-5-5"
	usage["iterations"] = []any{iteration}
	data, err := json.Marshal(map[string]any{
		"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "claude-opus-5-5",
		"content": []any{block}, "stop_reason": "tool_use", "stop_sequence": nil, "usage": usage,
	})
	if err != nil {
		t.Fatalf("marshal scripted response: %v", err)
	}
	return string(data)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func memberUse(n int, name string, input any) map[string]any {
	return map[string]any{
		"type": "tool_use", "id": fmt.Sprintf("toolu_%d", n), "name": name, "toolset_name": "browser", "input": input,
	}
}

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
		"interval_minutes": 60, "interval_reason": "Stock changes a few times a day at most.", "blocked": false,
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

	res, err := NewExplorer(client, connectBrowser(t), t.Output()).Explore(t.Context(), ExploreRequest{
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
	body := req.body
	if !strings.Contains(req.beta, "server-side-fallback-2026-07-01") {
		t.Errorf("anthropic-beta = %q, want server-side-fallback-2026-07-01", req.beta)
	}
	for key, want := range map[string]string{
		"model":         `"claude-opus-5-5"`,
		"max_tokens":    `8000`,
		"output_config": `{"effort": "medium"}`,
		"tool_choice":   `{"type": "auto"}`,
		"cache_control": `{"type": "ephemeral"}`,
		"fallbacks":     `"default"`,
	} {
		var w any
		if err := json.Unmarshal([]byte(want), &w); err != nil {
			t.Fatalf("bad want JSON for %s: %v", key, err)
		}
		if !reflect.DeepEqual(body[key], w) {
			t.Errorf("%s = %v, want %s", key, body[key], want)
		}
	}

	tools := body["tools"].([]any)
	if len(tools) != 2 {
		t.Fatalf("tools = %v, want the browser toolset and report_result", tools)
	}
	toolset, report := tools[0].(map[string]any), tools[1].(map[string]any)

	if toolset["type"] != "browser_toolset_20260801" {
		t.Errorf("tools[0].type = %v, want browser_toolset_20260801", toolset["type"])
	}
	configs := toolset["configs"].(map[string]any)
	var enabled []string
	for name, c := range configs {
		switch c.(map[string]any)["enabled"] {
		case true:
			enabled = append(enabled, name)
		case false:
		default:
			t.Errorf("configs.%s = %v, want enabled set explicitly", name, c)
		}
	}
	slices.Sort(enabled)
	if !slices.Equal(enabled, enabledMembers) {
		t.Errorf("enabled members = %v, want %v", enabled, enabledMembers)
	}
	if got, want := slices.Sorted(maps.Keys(configs)), sdkMembers(); !slices.Equal(got, want) {
		t.Errorf("configs cover %v, want every member the SDK knows: %v", got, want)
	}

	if report["name"] != "report_result" || report["strict"] != true {
		t.Errorf("tools[1] = name %v, strict %v; want report_result with strict true", report["name"], report["strict"])
	}
	schema := report["input_schema"].(map[string]any)
	if schema["additionalProperties"] != false {
		t.Errorf("report_result schema additionalProperties = %v, want false", schema["additionalProperties"])
	}
	schemaJSON, _ := json.Marshal(schema)
	if strings.Contains(string(schemaJSON), `"minimum"`) {
		t.Errorf("report_result schema uses minimum, which strict tools reject: %s", schemaJSON)
	}
	recipe := schema["properties"].(map[string]any)["recipe"].(map[string]any)
	if !slices.ContainsFunc(recipe["anyOf"].([]any), func(s any) bool { return s.(map[string]any)["type"] == "null" }) {
		t.Errorf("recipe schema = %v, want it nullable", recipe)
	}

	prompt, _ := json.Marshal(body["messages"].([]any)[0])
	for _, want := range []string{"Can the Test Switch be bought right now?", productPage} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the first message does not contain %q: %s", want, prompt)
		}
	}
}

// sdkMembers lists every member of the browser toolset the SDK knows, from its configs type.
func sdkMembers() []string {
	var names []string
	typ := reflect.TypeFor[anthropic.BetaBrowserToolsetConfigsParam]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Anonymous {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		names = append(names, name)
	}
	slices.Sort(names)
	return names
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
