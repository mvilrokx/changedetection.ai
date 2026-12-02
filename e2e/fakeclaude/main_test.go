package main

import (
	"encoding/json"
	"strings"
	"testing"

	"changedetection/internal/spend"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

const testStartURL = "http://shop.e2e.test/e2e-product.html"

// send puts params on the wire as the SDK does, and decodes the fake's reply as the SDK does. That way, the test checks
// the shapes both ways.
func send(t *testing.T, params anthropic.BetaMessageNewParams) anthropic.BetaMessage {
	t.Helper()
	body, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal the request: %v", err)
	}
	var req request
	if err = json.Unmarshal(body, &req); err != nil {
		t.Fatalf("the fake can't read the request %s: %v", body, err)
	}
	reply, err := respond(req, 7)
	if err != nil {
		t.Fatalf("respond: %v", err)
	}
	data, err := json.Marshal(reply)
	if err != nil {
		t.Fatalf("marshal the reply: %v", err)
	}
	var msg anthropic.BetaMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		t.Fatalf("the SDK can't read the reply %s: %v", data, err)
	}
	return msg
}

func explorationStart() anthropic.BetaMessageNewParams {
	task := "Question: Is the e2e product in stock?\nStart at: " + testStartURL + "\nSite: e2e.test (its subdomains are part of it)"
	return anthropic.BetaMessageNewParams{
		Model:     explorerModel,
		MaxTokens: 8000,
		Messages:  []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(task))},
	}
}

// answerWith appends msg and a result for its one tool call, as the explorer does.
func answerWith(
	t *testing.T,
	params *anthropic.BetaMessageNewParams,
	msg anthropic.BetaMessage,
	result anthropic.BetaToolResultBlockParam,
) {
	t.Helper()
	if len(msg.Content) != 1 || msg.Content[0].Type != "tool_use" {
		t.Fatalf("reply content = %+v, want one tool_use", msg.Content)
	}
	result.ToolUseID = msg.Content[0].ID
	params.Messages = append(params.Messages, msg.ToParam(),
		anthropic.NewBetaUserMessage(anthropic.BetaContentBlockParamUnion{OfToolResult: &result}))
}

func memberResult(text string) anthropic.BetaToolResultBlockParam {
	state := anthropic.BetaBrowserStateBlockParam{Tabs: []anthropic.BetaBrowserStateTabEntryParam{{
		TabID: "tab-1", Title: "E2E product", URL: testStartURL, Active: anthropic.Bool(true),
	}}}
	return anthropic.BetaToolResultBlockParam{
		ToolsetName: anthropic.String("browser"),
		Content: []anthropic.BetaToolResultBlockParamContentUnion{
			{OfText: &anthropic.BetaTextBlockParam{Text: text}},
			{OfBrowserState: &state},
		},
	}
}

func wantToolUse(t *testing.T, msg anthropic.BetaMessage, name, toolset string) map[string]any {
	t.Helper()
	if msg.StopReason != anthropic.BetaStopReasonToolUse || len(msg.Content) != 1 {
		t.Fatalf("reply = %s with %+v, want one tool_use", msg.StopReason, msg.Content)
	}
	b := msg.Content[0]
	if b.Type != "tool_use" || b.Name != name || b.ToolsetName != toolset {
		t.Fatalf(
			"reply block = %s %q in toolset %q, want tool_use %q in %q",
			b.Type,
			b.Name,
			b.ToolsetName,
			name,
			toolset,
		)
	}
	var input map[string]any
	if err := json.Unmarshal(b.Input, &input); err != nil {
		t.Fatalf("tool input %s: %v", b.Input, err)
	}
	return input
}

func TestExplorationNavigatesReadsReportsAndStops(t *testing.T) {
	params := explorationStart()

	msg := send(t, params)
	if input := wantToolUse(t, msg, "navigate", "browser"); input["url"] != testStartURL {
		t.Errorf("navigate input = %v, want the start URL", input)
	}
	attempts := spend.Attempts(msg)
	if len(msg.Usage.Iterations) != 1 || len(attempts) != 1 || attempts[0].Model != explorerModel {
		t.Errorf("usage = %+v, want one iteration priced as %s", msg.Usage, explorerModel)
	}

	answerWith(t, &params, msg, memberResult("Navigated."))
	msg = send(t, params)
	wantToolUse(t, msg, "get_page_text", "browser")

	answerWith(t, &params, msg, memberResult("E2E product\nStock: Sold out\nShips in 2 days."))
	msg = send(t, params)
	input := wantToolUse(t, msg, "report_result", "")
	recipe, _ := input["recipe"].(map[string]any)
	if input["outcome"] != "answered" || input["condition"] != "the product is in stock" ||
		input["condition_met"] != false || !strings.Contains(input["answer"].(string), "Sold out") ||
		recipe["url"] != testStartURL || recipe["extract_js"] != "document.querySelector('#stock').innerText" ||
		input["interval_minutes"].(float64) < 5 {
		t.Errorf("report_result input = %v, want an answered report of Sold out with the #stock recipe", input)
	}

	answerWith(t, &params, msg, anthropic.BetaToolResultBlockParam{
		IsError: anthropic.Bool(true),
		Content: []anthropic.BetaToolResultBlockParamContentUnion{
			{OfText: &anthropic.BetaTextBlockParam{Text: "The recipe returned nothing."}},
		},
	})
	if msg = send(t, params); msg.StopReason != anthropic.BetaStopReasonEndTurn {
		t.Errorf("after report_result's result: stop %s, want end_turn", msg.StopReason)
	}
}

func TestExplorationReportsInStockFromThePageText(t *testing.T) {
	params := explorationStart()
	msg := send(t, params)
	answerWith(t, &params, msg, memberResult("Navigated."))
	msg = send(t, params)
	answerWith(t, &params, msg, memberResult("E2E product\nStock: In stock"))

	input := wantToolUse(t, send(t, params), "report_result", "")
	if input["condition_met"] != true || !strings.Contains(input["answer"].(string), "In stock") {
		t.Errorf("report_result input = %v, want the condition met and an answer naming In stock", input)
	}
}

func TestExplorationStopsWhenAToolFails(t *testing.T) {
	params := explorationStart()
	msg := send(t, params)
	answerWith(t, &params, msg, anthropic.BetaToolResultBlockParam{
		ToolsetName: anthropic.String("browser"),
		IsError:     anthropic.Bool(true),
		Content: []anthropic.BetaToolResultBlockParamContentUnion{
			{OfText: &anthropic.BetaTextBlockParam{Text: "The page left e2e.test; it was closed."}},
		},
	})
	if msg = send(t, params); msg.StopReason != anthropic.BetaStopReasonEndTurn {
		t.Errorf("after a failed navigate: stop %s, want end_turn", msg.StopReason)
	}
}

// judgeRequest is a judge request with these output properties and this user text.
func judgeRequest(user string, properties ...string) anthropic.BetaMessageNewParams {
	props := map[string]any{}
	for _, p := range properties {
		props[p] = map[string]any{"type": "boolean"}
	}
	return anthropic.BetaMessageNewParams{
		Model:     judgeModel,
		MaxTokens: 2000,
		OutputConfig: anthropic.BetaOutputConfigParam{
			Format: anthropic.BetaJSONOutputFormatParam{Schema: map[string]any{"type": "object", "properties": props}},
		},
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(user))},
	}
}

func dataBlock(name, text string) string {
	return "<page_data name=\"" + name + "\">\n" + text + "\n</page_data>"
}

func TestJudgeAnswersFromTheLastPageData(t *testing.T) {
	change := "Question: Is the e2e product in stock?\nCondition: the product is in stock\n\nThe previous answer:\n" +
		dataBlock(
			"previous answer",
			`No. The page says "Sold out".`,
		) + "\n\nThe new extract:\n" + dataBlock("new extract", "In stock")
	for _, tt := range []struct {
		name string
		req  anthropic.BetaMessageNewParams
		want map[string]any
	}{
		{
			"a change to In stock",
			judgeRequest(change, "condition_met", "answer", "answer_changed", "message", "extract_answers_question"),
			map[string]any{
				"condition_met": true, "answer": `Yes. The page says "In stock".`, "answer_changed": true,
				"message": `Yes. The page says "In stock".`, "extract_answers_question": true,
			},
		},
		{
			"a condition on page text that says Sold out",
			judgeRequest("Question: q\nCondition: c\n\nThe page text:\n"+dataBlock("page text", "E2E product\nSold out"),
				"condition_met", "answer"),
			map[string]any{"condition_met": false, "answer": `No. The page says "Sold out".`},
		},
		{
			"two answers that mean the same",
			judgeRequest("Question: q\n\n"+dataBlock("earlier answer", "Sold out")+"\n\n"+dataBlock("later answer", "Still sold out"),
				"answers_differ"),
			map[string]any{"answers_differ": false},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			msg := send(t, tt.req)
			if msg.StopReason != anthropic.BetaStopReasonEndTurn {
				t.Fatalf("stop %s, want end_turn", msg.StopReason)
			}
			var got map[string]any
			if err := msg.ParseOutput(&got); err != nil {
				t.Fatalf("ParseOutput: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Errorf("output = %v, want %v", got, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Errorf("output %s = %v, want %v", k, got[k], v)
				}
			}
		})
	}
}

func TestJudgeRefusesWhatItHasNoScriptFor(t *testing.T) {
	for name, params := range map[string]anthropic.BetaMessageNewParams{
		"an unknown output property": judgeRequest(dataBlock("page text", "In stock"), "price"),
		"no page data":               judgeRequest("Question: q", "condition_met"),
		"an unknown model": {
			Model: "claude-sonnet-5-5", MaxTokens: 10,
			Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("hi"))},
		},
	} {
		body, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var req request
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		if _, err := respond(req, 1); err == nil {
			t.Errorf("%s: respond succeeded, want an error", name)
		}
	}
}
