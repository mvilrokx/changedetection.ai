package agent

import (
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
