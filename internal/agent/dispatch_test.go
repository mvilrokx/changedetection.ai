package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"testing"

	"changedetection/internal/browser"
	"changedetection/internal/policy"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// fakePNG stands in for a screenshot.
var fakePNG = []byte("\x89PNG fake screenshot")

// fakeExecutor records what it ran. Members named in fail return that error text, and onMember runs at the start of
// every member. RunRecipe returns rejections in turn, then the extract "sold out". The tab shows an HTML page unless
// contentType says otherwise.
type fakeExecutor struct {
	fail        map[string]string
	onMember    func(name string)
	rejections  []string
	contentType string

	members []string
	recipes []browser.Recipe
	closed  int
}

func (f *fakeExecutor) Member(
	_ context.Context,
	name string,
	_ json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	f.members = append(f.members, name)
	if f.onMember != nil {
		f.onMember(name)
	}
	if text, ok := f.fail[name]; ok {
		return nil, errors.New(text)
	}
	return []anthropic.BetaToolResultBlockParamContentUnion{textContent(name + " ok")}, nil
}

func (f *fakeExecutor) Tab(context.Context) (string, string, error) {
	return "Shop", "https://shop.example/", nil
}

func (f *fakeExecutor) RunRecipe(_ context.Context, r browser.Recipe) (string, string, error) {
	f.recipes = append(f.recipes, r)
	if n := len(f.recipes); n <= len(f.rejections) {
		return "", f.rejections[n-1], nil
	}
	return "sold out", "", nil
}

func (f *fakeExecutor) ContentType(context.Context) (string, error) {
	if f.contentType == "" {
		return "text/html", nil
	}
	return f.contentType, nil
}

func (f *fakeExecutor) Screenshot(context.Context) ([]byte, error) {
	return fakePNG, nil
}

func (f *fakeExecutor) Close() error {
	f.closed++
	return nil
}

var testSite = policy.Site{Domain: "shop.example"}

func member(id, name string) toolCall {
	return toolCall{ID: id, Name: name, ToolsetName: "browser", Input: json.RawMessage(`{}`)}
}

func reportCall(t *testing.T, id string) toolCall {
	t.Helper()
	input, err := json.Marshal(answered())
	if err != nil {
		t.Fatal(err)
	}
	return toolCall{ID: id, Name: "report_result", Input: input}
}

// dispatchFake dispatches calls to x and returns the results, the accepted report and the IDs of the calls the step
// function heard about.
func dispatchFake(
	t *testing.T,
	x *fakeExecutor,
	calls ...toolCall,
) ([]anthropic.BetaToolResultBlockParam, *accepted, []string) {
	t.Helper()
	var stepped []string
	step := func(_ context.Context, c toolCall) error {
		stepped = append(stepped, c.ID)
		return nil
	}
	results, accepted, err := dispatch(t.Context(), x, testSite, calls, step, io.Discard)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	return results, accepted, stepped
}

func TestDispatchRunsCallsInOrderWithState(t *testing.T) {
	x := &fakeExecutor{}
	results, accepted, stepped := dispatchFake(t, x, member("a", "navigate"), member("b", "read_page"))

	if want := []string{"navigate", "read_page"}; !reflect.DeepEqual(x.members, want) {
		t.Errorf("members run = %v, want %v", x.members, want)
	}
	if want := []string{"a", "b"}; !reflect.DeepEqual(stepped, want) {
		t.Errorf("steps = %v, want %v", stepped, want)
	}
	if accepted != nil {
		t.Errorf("accepted = %+v, want none without report_result", accepted)
	}
	assertWire(t, results, `[
		{"type": "tool_result", "tool_use_id": "a", "toolset_name": "browser", "content": [
			{"type": "text", "text": "navigate ok"},
			{"type": "browser_state", "tabs": [{"tab_id": "tab-1", "title": "Shop", "url": "https://shop.example/", "active": true}]}
		]},
		{"type": "tool_result", "tool_use_id": "b", "toolset_name": "browser", "content": [
			{"type": "text", "text": "read_page ok"},
			{"type": "browser_state", "tabs": [{"tab_id": "tab-1", "title": "Shop", "url": "https://shop.example/", "active": true}]}
		]}
	]`)
}

func TestDispatchSkipsEveryCallAfterAFailure(t *testing.T) {
	x := &fakeExecutor{fail: map[string]string{"left_click": "no such ref"}}
	results, accepted, stepped := dispatchFake(t, x,
		member("a", "navigate"), member("b", "left_click"), member("c", "read_page"), reportCall(t, "d"))

	if want := []string{"navigate", "left_click"}; !reflect.DeepEqual(x.members, want) {
		t.Errorf("members run = %v, want %v", x.members, want)
	}
	// A skipped call did nothing, so it is no step.
	if want := []string{"a", "b"}; !reflect.DeepEqual(stepped, want) {
		t.Errorf("steps = %v, want %v", stepped, want)
	}
	if len(x.recipes) != 0 {
		t.Errorf("report_result ran %d recipes after a failure, want 0", len(x.recipes))
	}
	if accepted != nil {
		t.Errorf("accepted = %+v, want none for a skipped report_result", accepted)
	}
	assertWire(t, results[1:], `[
		{"type": "tool_result", "tool_use_id": "b", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "no such ref"}]},
		{"type": "tool_result", "tool_use_id": "c", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "Not executed: an earlier action in this turn failed."}]},
		{"type": "tool_result", "tool_use_id": "d", "is_error": true,
			"content": [{"type": "text", "text": "Not executed: an earlier action in this turn failed."}]}
	]`)
}

func TestDispatchRoutesByToolsetAndName(t *testing.T) {
	x := &fakeExecutor{}
	// A custom tool that shares a member's name is not that member.
	custom := toolCall{ID: "a", Name: "navigate", Input: json.RawMessage(`{}`)}
	results, _, _ := dispatchFake(t, x, custom, member("b", "read_page"))

	if len(x.members) != 0 {
		t.Errorf("members run = %v, want none", x.members)
	}
	assertWire(t, results, `[
		{"type": "tool_result", "tool_use_id": "a", "is_error": true,
			"content": [{"type": "text", "text": "There is no tool named navigate outside the browser toolset."}]},
		{"type": "tool_result", "tool_use_id": "b", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "Not executed: an earlier action in this turn failed."}]}
	]`)
}

func TestDispatchReturnsAnAcceptedReport(t *testing.T) {
	x := &fakeExecutor{}
	_, accepted, _ := dispatchFake(t, x, member("a", "javascript_exec"), reportCall(t, "b"))

	if accepted == nil || accepted.extract != "sold out" || accepted.report.Outcome != OutcomeAnswered {
		t.Errorf("accepted = %+v, want the answered report with extract %q", accepted, "sold out")
	}
	want := browser.Recipe{URL: "https://shop.example/products/switch.js", ExtractJS: testRecipeJS}
	if !reflect.DeepEqual(x.recipes, []browser.Recipe{want}) {
		t.Errorf("recipes run = %+v, want the report's %+v", x.recipes, want)
	}
}

func TestDispatchReportsARejectionAndSkipsLaterMembers(t *testing.T) {
	x := &fakeExecutor{rejections: []string{"The app ran the recipe and it failed: it threw"}}
	results, accepted, _ := dispatchFake(t, x, reportCall(t, "a"), member("b", "read_page"))

	if accepted != nil {
		t.Errorf("accepted = %+v, want none for a rejected report", accepted)
	}
	if len(x.members) != 0 {
		t.Errorf("members run = %v, want none after the rejection", x.members)
	}
	assertWire(t, results, `[
		{"type": "tool_result", "tool_use_id": "a", "is_error": true,
			"content": [{"type": "text", "text": "The app ran the recipe and it failed: it threw"}]},
		{"type": "tool_result", "tool_use_id": "b", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "Not executed: an earlier action in this turn failed."}]}
	]`)
}

func TestDispatchKeepsLocalPathsOutOfErrorResults(t *testing.T) {
	cause := &fs.PathError{Op: "open", Path: "/tmp/chromedp-runner1/shot.png", Err: fs.ErrNotExist}
	x := &fakeExecutor{fail: map[string]string{"screenshot": fmt.Errorf("browser: screenshot: %w", cause).Error()}}
	results, _, _ := dispatchFake(t, x, member("a", "screenshot"))

	assertWire(t, results, `[
		{"type": "tool_result", "tool_use_id": "a", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "browser: screenshot: open <path>: file does not exist"}]}
	]`)
}

func TestDispatchStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	x := &fakeExecutor{onMember: func(string) { cancel() }}
	var stepped []string
	step := func(_ context.Context, c toolCall) error {
		stepped = append(stepped, c.ID)
		return nil
	}

	_, _, err := dispatch(ctx, x, testSite, []toolCall{member("a", "wait"), member("b", "read_page")}, step, io.Discard)

	if !errors.Is(err, context.Canceled) {
		t.Errorf("dispatch error = %v, want context.Canceled", err)
	}
	if want := []string{"wait"}; !reflect.DeepEqual(x.members, want) {
		t.Errorf("members run = %v, want %v: nothing after the cancellation", x.members, want)
	}
	if want := []string{"a"}; !reflect.DeepEqual(stepped, want) {
		t.Errorf("steps = %v, want %v", stepped, want)
	}
}

// A failed step record is a broken store, which ends the exploration rather than the call.
func TestDispatchEndsWhenAStepCannotBeRecorded(t *testing.T) {
	x := &fakeExecutor{}
	broken := errors.New("disk full")
	step := func(context.Context, toolCall) error { return broken }

	_, _, err := dispatch(t.Context(), x, testSite, []toolCall{member("a", "read_page")}, step, io.Discard)

	if !errors.Is(err, broken) || len(x.members) != 0 {
		t.Errorf("dispatch = %v after running %v, want the step's error and no member run", err, x.members)
	}
}
