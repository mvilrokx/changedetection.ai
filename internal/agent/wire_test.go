package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// wireJSON marshals v the way the SDK sends it and decodes it into generic JSON, so tests assert on the wire format.
func wireJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", data, err)
	}
	return out
}

func assertWire(t *testing.T, v any, wantJSON string) {
	t.Helper()
	var want any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatalf("bad want JSON: %v", err)
	}
	if got := wireJSON(t, v); !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.Marshal(got)
		t.Errorf("wire JSON:\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestBrowserStateHasOneActiveTab(t *testing.T) {
	assertWire(t, browserState("Shop", "https://shop.example/x"), `{
		"type": "browser_state",
		"tabs": [{"tab_id": "tab-1", "title": "Shop", "url": "https://shop.example/x", "active": true}]
	}`)
}

func TestBrowserStateStripsControlCharactersAndLineSeparators(t *testing.T) {
	state := browserState("a\x00b\tc\nd\re f g\x7fh\u0085i", "https://x.example/\x1bpath")
	if got, want := state.Tabs[0].Title, "abcdefghi"; got != want {
		t.Errorf("title = %q, want %q", got, want)
	}
	if got, want := state.Tabs[0].URL, "https://x.example/path"; got != want {
		t.Errorf("url = %q, want %q", got, want)
	}
}

func TestBrowserStateCapsFieldsAt4096Characters(t *testing.T) {
	long := strings.Repeat("é", 5000)
	state := browserState(long, "https://x.example/"+long)
	if got := len([]rune(state.Tabs[0].Title)); got != 4096 {
		t.Errorf("title has %d characters, want 4096", got)
	}
	if got := len([]rune(state.Tabs[0].URL)); got != 4096 {
		t.Errorf("url has %d characters, want 4096", got)
	}
}

func TestMemberSuccessCarriesContentThenBrowserState(t *testing.T) {
	result := memberSuccess("toolu_1", []anthropic.BetaToolResultBlockParamContentUnion{textContent("done")},
		browserState("Shop", "https://shop.example/"))
	assertWire(t, result, `{
		"type": "tool_result",
		"tool_use_id": "toolu_1",
		"toolset_name": "browser",
		"content": [
			{"type": "text", "text": "done"},
			{"type": "browser_state", "tabs": [{"tab_id": "tab-1", "title": "Shop", "url": "https://shop.example/", "active": true}]}
		]
	}`)
}

func TestMemberErrorIsTextOnlyAndKeepsTheToolsetName(t *testing.T) {
	assertWire(t, memberError("toolu_1", "it broke"), `{
		"type": "tool_result",
		"tool_use_id": "toolu_1",
		"toolset_name": "browser",
		"is_error": true,
		"content": [{"type": "text", "text": "it broke"}]
	}`)
}

func TestToolErrorHasNoToolsetName(t *testing.T) {
	assertWire(t, toolError("toolu_1", "rejected"), `{
		"type": "tool_result",
		"tool_use_id": "toolu_1",
		"is_error": true,
		"content": [{"type": "text", "text": "rejected"}]
	}`)
}
