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

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// fakeExecutor records what it ran. Members named in fail return that error text; Report rejects when reject is set.
type fakeExecutor struct {
	fail    map[string]string
	reject  string
	members []string
	reports int
}

func (f *fakeExecutor) Member(_ context.Context, name string, _ json.RawMessage) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	f.members = append(f.members, name)
	if text, ok := f.fail[name]; ok {
		return nil, errors.New(text)
	}
	return []anthropic.BetaToolResultBlockParamContentUnion{textContent(name + " ok")}, nil
}

func (f *fakeExecutor) Tab(context.Context) (string, string, error) {
	return "Shop", "https://shop.example/", nil
}

func (f *fakeExecutor) Report(_ context.Context, _ json.RawMessage) (Accepted, string, error) {
	f.reports++
	if f.reject != "" {
		return Accepted{}, f.reject, nil
	}
	return Accepted{Report: Report{Outcome: OutcomeAnswered}, Extract: "sold out"}, "", nil
}

func member(id, name string) toolCall {
	return toolCall{ID: id, Name: name, ToolsetName: "browser", Input: json.RawMessage(`{}`)}
}

func reportCall(id string) toolCall {
	return toolCall{ID: id, Name: "report_result", Input: json.RawMessage(`{}`)}
}

func dispatchFake(t *testing.T, x *fakeExecutor, calls ...toolCall) ([]anthropic.BetaToolResultBlockParam, *Accepted) {
	t.Helper()
	results, outcome, err := dispatch(t.Context(), x, calls, io.Discard)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	return results, outcome
}

func TestDispatchRunsCallsInOrderWithState(t *testing.T) {
	x := &fakeExecutor{}
	results, outcome := dispatchFake(t, x, member("a", "navigate"), member("b", "read_page"))

	if want := []string{"navigate", "read_page"}; !reflect.DeepEqual(x.members, want) {
		t.Errorf("members run = %v, want %v", x.members, want)
	}
	if outcome != nil {
		t.Errorf("outcome = %+v, want none without report_result", outcome)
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
	results, outcome := dispatchFake(t, x,
		member("a", "navigate"), member("b", "left_click"), member("c", "read_page"), reportCall("d"))

	if want := []string{"navigate", "left_click"}; !reflect.DeepEqual(x.members, want) {
		t.Errorf("members run = %v, want %v", x.members, want)
	}
	if x.reports != 0 {
		t.Errorf("report_result ran %d times after a failure, want 0", x.reports)
	}
	if outcome != nil {
		t.Errorf("outcome = %+v, want none for a skipped report_result", outcome)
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
	results, _ := dispatchFake(t, x, custom, member("b", "read_page"))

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
	_, outcome := dispatchFake(t, x, member("a", "javascript_exec"), reportCall("b"))

	if outcome == nil || outcome.Extract != "sold out" {
		t.Errorf("outcome = %+v, want the accepted report with extract %q", outcome, "sold out")
	}
}

func TestDispatchReportsARejectionAndSkipsLaterMembers(t *testing.T) {
	x := &fakeExecutor{reject: "interval_minutes must be at least 5"}
	results, outcome := dispatchFake(t, x, reportCall("a"), member("b", "read_page"))

	if outcome != nil {
		t.Errorf("outcome = %+v, want none for a rejected report", outcome)
	}
	if len(x.members) != 0 {
		t.Errorf("members run = %v, want none after the rejection", x.members)
	}
	assertWire(t, results, `[
		{"type": "tool_result", "tool_use_id": "a", "is_error": true,
			"content": [{"type": "text", "text": "interval_minutes must be at least 5"}]},
		{"type": "tool_result", "tool_use_id": "b", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "Not executed: an earlier action in this turn failed."}]}
	]`)
}

func TestDispatchKeepsLocalPathsOutOfErrorResults(t *testing.T) {
	cause := &fs.PathError{Op: "open", Path: "/tmp/chromedp-runner1/shot.png", Err: fs.ErrNotExist}
	x := &fakeExecutor{fail: map[string]string{"screenshot": fmt.Errorf("browser: screenshot: %w", cause).Error()}}
	results, _ := dispatchFake(t, x, member("a", "screenshot"))

	assertWire(t, results, `[
		{"type": "tool_result", "tool_use_id": "a", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "browser: screenshot: open <path>: file does not exist"}]}
	]`)
}
