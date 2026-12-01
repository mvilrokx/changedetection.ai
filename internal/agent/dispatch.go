package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"changedetection/internal/browser"
	"changedetection/internal/policy"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

const reportToolName = "report_result"

// toolCall is one tool_use block from the model.
type toolCall struct {
	ID          string
	Name        string
	ToolsetName string
	Input       json.RawMessage
}

// executor carries out the model's tool calls in the exploration's browser session.
type executor interface {
	// Member runs a browser toolset member. An error is reported to the model.
	Member(
		ctx context.Context,
		name string,
		input json.RawMessage,
	) ([]anthropic.BetaToolResultBlockParamContentUnion, error)
	// Tab returns the tab's title and URL for browser_state. An error ends the exploration.
	Tab(ctx context.Context) (title, url string, err error)
	// RunRecipe runs a recipe in a fresh session, as a routine check will, and returns its extract. A rejection says
	// why the recipe isn't good enough and is reported to the model; an error ends the exploration.
	RunRecipe(ctx context.Context, r browser.Recipe) (extract, rejection string, err error)
	// Screenshot returns a PNG of the tab.
	Screenshot(ctx context.Context) ([]byte, error)
	// Close ends the session.
	Close() error
}

// dispatch runs one turn's calls in order and stops at the first failure: every later call gets the skip text. step
// hears about each call just before it runs; a skipped call did nothing, so it isn't one. dispatch returns the
// accepted report when a report_result call was accepted, which ends the exploration, so no later call runs.
func dispatch(ctx context.Context, x executor, site policy.Site, calls []toolCall,
	step func(context.Context, toolCall) error, out io.Writer,
) ([]anthropic.BetaToolResultBlockParam, *accepted, error) {
	var results []anthropic.BetaToolResultBlockParam
	failed := false
	fail := func(r anthropic.BetaToolResultBlockParam, text string) {
		failed = true
		results = append(results, r)
		fmt.Fprintf(out, "    error: %s\n", text)
	}
	for _, c := range calls {
		isMember := c.ToolsetName == toolsetName
		if failed {
			if isMember {
				results = append(results, memberError(c.ID, skipText))
			} else {
				results = append(results, toolError(c.ID, skipText))
			}
			continue
		}
		// A cancelled exploration stops before its next call, rather than after the turn.
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if err := step(ctx, c); err != nil {
			return nil, nil, err
		}
		fmt.Fprintf(out, "  %s %s\n", c.Name, shortInput(c.Input))
		switch {
		case isMember:
			content, err := x.Member(ctx, c.Name, c.Input)
			// A call cut short by the end of the exploration is not the model's to fix.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, nil, ctxErr
			}
			if err != nil {
				fail(memberError(c.ID, err.Error()), err.Error())
				continue
			}
			title, url, err := x.Tab(ctx)
			if err != nil {
				return nil, nil, fmt.Errorf("agent: read the tab after %s: %w", c.Name, err)
			}
			results = append(results, memberSuccess(c.ID, content, browserState(title, url)))
		case c.ToolsetName == "" && c.Name == reportToolName:
			accepted, rejection, err := acceptReport(ctx, x, site, c.Input)
			if err != nil {
				return nil, nil, fmt.Errorf("agent: check report_result: %w", err)
			}
			if rejection != "" {
				fail(toolError(c.ID, rejection), rejection)
				continue
			}
			return results, accepted, nil
		default:
			text := fmt.Sprintf("There is no tool named %s outside the browser toolset.", c.Name)
			fail(toolError(c.ID, text), text)
		}
	}
	return results, nil, nil
}

// shortInput is a one-line preview of a call's input for the step log.
func shortInput(input json.RawMessage) string {
	const max = 160
	s := string(input)
	if r := []rune(s); len(r) > max {
		s = string(r[:max]) + "…"
	}
	return s
}
