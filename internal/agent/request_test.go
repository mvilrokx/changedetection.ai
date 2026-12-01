package agent

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// enabledMembers are the members the browser driver implements.
var enabledMembers = []string{
	"find", "form_input", "get_page_text", "javascript_exec", "left_click", "navigate", "read_page", "screenshot",
	"scroll", "wait",
}

func TestBrowserToolsetEnablesTheDriversMembersAndDisablesTheRest(t *testing.T) {
	toolset := wireJSON(t, browserToolset()).(map[string]any)
	checkConfigs(t, toolset["configs"].(map[string]any))
}

// checkConfigs checks that a toolset's configs set enabled explicitly for every member the SDK knows, and enable
// exactly enabledMembers.
func checkConfigs(t *testing.T, configs map[string]any) {
	t.Helper()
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

func TestRequestJSON(t *testing.T) {
	req := testRequest()
	params := newParams(req)

	if !slices.Contains(params.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01) {
		t.Errorf("betas = %v, want server-side-fallback-2026-07-01", params.Betas)
	}
	body := wireJSON(t, params).(map[string]any)
	checkRequestBody(t, body)

	prompt, _ := json.Marshal(body["messages"].([]any)[0])
	for _, want := range []string{req.Question, req.StartURL} {
		if !strings.Contains(string(prompt), want) {
			t.Errorf("the first message does not contain %q: %s", want, prompt)
		}
	}
}

// checkRequestBody checks the settings every exploration request carries, on the JSON the API receives.
func checkRequestBody(t *testing.T, body map[string]any) {
	t.Helper()
	for key, want := range map[string]string{
		"model":         `"claude-opus-5-5"`,
		"max_tokens":    `8000`,
		"output_config": `{"effort": "medium"}`,
		"tool_choice":   `{"type": "auto"}`,
		// Present at all only when built with the SDK's constructor: a zero-value struct is left out.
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
	checkConfigs(t, toolset["configs"].(map[string]any))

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
	properties := schema["properties"].(map[string]any)
	wantProperties := []string{
		"answer", "condition", "condition_met", "interval_minutes", "interval_reason", "outcome", "recipe",
	}
	if got := slices.Sorted(maps.Keys(properties)); !slices.Equal(got, wantProperties) {
		t.Errorf("report_result properties = %v, want %v", got, wantProperties)
	}
	// Strict tools need every property listed as required.
	required := make([]string, 0, len(wantProperties))
	for _, r := range schema["required"].([]any) {
		required = append(required, r.(string))
	}
	if slices.Sort(required); !slices.Equal(required, wantProperties) {
		t.Errorf("report_result required = %v, want %v", required, wantProperties)
	}
	outcome, _ := properties["outcome"].(map[string]any)
	if want := []any{"answered", "blocked", "needs_login", "not_found"}; outcome["type"] != "string" ||
		!reflect.DeepEqual(outcome["enum"], want) {
		t.Errorf("outcome schema = %v, want a string enum of %v", outcome, want)
	}
	recipe := properties["recipe"].(map[string]any)
	if !slices.ContainsFunc(recipe["anyOf"].([]any), func(s any) bool { return s.(map[string]any)["type"] == "null" }) {
		t.Errorf("recipe schema = %v, want it nullable", recipe)
	}
}
