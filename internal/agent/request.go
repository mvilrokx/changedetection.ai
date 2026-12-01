package agent

import (
	"github.com/anthropics/anthropic-sdk-go/v2"
)

const (
	model     = "claude-opus-5-5"
	maxTokens = 8000
)

// newParams builds the first request of an exploration.
func newParams(req ExploreRequest) anthropic.BetaMessageNewParams {
	system, task := prompts(req)
	return anthropic.BetaMessageNewParams{
		Model:     model,
		MaxTokens: maxTokens,
		// Opus 5.5 always thinks adaptively, so effort is the only control.
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffortMedium},
		// Opus 5.5 rejects forced tool choice; the prompt and the nudge steer it to report_result instead.
		ToolChoice: anthropic.BetaToolChoiceUnionParam{OfAuto: &anthropic.BetaToolChoiceAutoParam{}},
		// The constructor, because a zero-value struct is silently left out of the request.
		CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		Betas:        []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
		// A refused request is served again by the server's fallback model, chosen by the refusal's category.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		System:    []anthropic.BetaTextBlockParam{{Text: system}},
		Tools: []anthropic.BetaToolUnionParam{
			{OfBrowserToolset20260801: new(browserToolset())},
			{OfTool: new(reportTool())},
		},
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(task))},
	}
}

// browserToolset enables the 10 members the browser driver implements. Every other member is disabled explicitly, so
// a member whose default is on never reaches the model.
func browserToolset() anthropic.BetaBrowserToolset20260801Param {
	on, off := anthropic.Bool(true), anthropic.Bool(false)
	return anthropic.BetaBrowserToolset20260801Param{Configs: anthropic.BetaBrowserToolsetConfigsParam{
		Navigate:       anthropic.BetaBrowserNavigateConfigParam{Enabled: on},
		ReadPage:       anthropic.BetaBrowserReadPageConfigParam{Enabled: on},
		Find:           anthropic.BetaBrowserFindConfigParam{Enabled: on},
		GetPageText:    anthropic.BetaBrowserGetPageTextConfigParam{Enabled: on},
		Screenshot:     anthropic.BetaBrowserScreenshotConfigParam{Enabled: on},
		Scroll:         anthropic.BetaBrowserScrollConfigParam{Enabled: on},
		LeftClick:      anthropic.BetaBrowserLeftClickConfigParam{Enabled: on},
		FormInput:      anthropic.BetaBrowserFormInputConfigParam{Enabled: on},
		Wait:           anthropic.BetaBrowserWaitConfigParam{Enabled: on},
		JavascriptExec: anthropic.BetaBrowserJavascriptExecConfigParam{Enabled: on},

		CloseTab:      anthropic.BetaBrowserCloseTabConfigParam{Enabled: off},
		DoubleClick:   anthropic.BetaBrowserDoubleClickConfigParam{Enabled: off},
		FileUpload:    anthropic.BetaBrowserFileUploadConfigParam{Enabled: off},
		HoldKey:       anthropic.BetaBrowserHoldKeyConfigParam{Enabled: off},
		Hover:         anthropic.BetaBrowserHoverConfigParam{Enabled: off},
		Key:           anthropic.BetaBrowserKeyConfigParam{Enabled: off},
		LeftClickDrag: anthropic.BetaBrowserLeftClickDragConfigParam{Enabled: off},
		LeftMouseDown: anthropic.BetaBrowserLeftMouseDownConfigParam{Enabled: off},
		LeftMouseUp:   anthropic.BetaBrowserLeftMouseUpConfigParam{Enabled: off},
		ListTabs:      anthropic.BetaBrowserListTabsConfigParam{Enabled: off},
		MiddleClick:   anthropic.BetaBrowserMiddleClickConfigParam{Enabled: off},
		MouseMove:     anthropic.BetaBrowserMouseMoveConfigParam{Enabled: off},
		NewTab:        anthropic.BetaBrowserNewTabConfigParam{Enabled: off},
		ReadConsole:   anthropic.BetaBrowserReadConsoleConfigParam{Enabled: off},
		ReadNetwork:   anthropic.BetaBrowserReadNetworkConfigParam{Enabled: off},
		RightClick:    anthropic.BetaBrowserRightClickConfigParam{Enabled: off},
		ScrollTo:      anthropic.BetaBrowserScrollToConfigParam{Enabled: off},
		SwitchTab:     anthropic.BetaBrowserSwitchTabConfigParam{Enabled: off},
		TripleClick:   anthropic.BetaBrowserTripleClickConfigParam{Enabled: off},
		Type:          anthropic.BetaBrowserTypeConfigParam{Enabled: off},
		Zoom:          anthropic.BetaBrowserZoomConfigParam{Enabled: off},
	}}
}

// reportTool is report_result. Strict tools don't support minimum, so the interval's range is checked in code. The
// recipe property is nullable because only an answered exploration has one.
//
//nolint:goconst // A JSON schema reads best with its keywords, such as "type" and "description", written out.
func reportTool() anthropic.BetaToolParam {
	str := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return anthropic.BetaToolParam{
		Name: reportToolName,
		Description: anthropic.String(
			"Report how the exploration ended: the answer and the recipe, or why there is no answer. This finishes the exploration.",
		),
		Strict: anthropic.Bool(true),
		InputSchema: anthropic.BetaToolInputSchemaParam{
			Properties: map[string]any{
				"outcome": map[string]any{
					"type": "string",
					"enum": outcomes,
					"description": `"answered" when you answered the question and have a tested recipe; "blocked" when a ` +
						`bot check didn't clear; "needs_login" when the answer is only shown after signing in; ` +
						`"not_found" when the page doesn't contain what the question asks about.`,
				},
				"answer": str("The answer to the question, in a sentence or two, as the site shows it now. When " +
					"outcome isn't answered, what kept you from answering."),
				"condition": str(`A statement drawn from the question that the person wants to hear about when it ` +
					`becomes true, for example "The Firewalla Switch SE can be bought".`),
				"condition_met": map[string]any{"type": "boolean", "description": "Whether the condition is true now."},
				"recipe": map[string]any{
					"description": `How a later check answers the question without you. null unless outcome is "answered".`,
					"anyOf": []any{
						map[string]any{
							"type": "object",
							"properties": map[string]any{
								"url": str("The page to load: an absolute http(s) URL on the site."),
								"extract_js": str(
									"A JavaScript expression that returns a short string once the page has loaded.",
								),
							},
							"required":             []string{"url", "extract_js"},
							"additionalProperties": false,
						},
						map[string]any{"type": "null"},
					},
				},
				"interval_minutes": map[string]any{
					"type":        "integer",
					"description": "How often to check, in minutes. At least 5.",
				},
				"interval_reason": str("Why that interval suits this page."),
			},
			Required: []string{
				"outcome", "answer", "condition", "condition_met", "recipe", "interval_minutes", "interval_reason",
			},
			ExtraFields: map[string]any{"additionalProperties": false},
		},
	}
}
