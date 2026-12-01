package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
)

// Limits per exploration. Hitting any of them fails it.
const (
	maxTurns   = 25
	maxRunTime = 5 * time.Minute
	maxCostUSD = 0.50
)

const (
	nudgeText         = "Call report_result to finish."
	screenshotTimeout = 10 * time.Second
)

// ExploreRequest is one exploration: a question about a page, locked to the page's site.
type ExploreRequest struct {
	Question string
	StartURL string
	Site     policy.Site
}

// ExploreResult is what an exploration produced and spent. Failure is empty when report_result was accepted.
type ExploreResult struct {
	Outcome
	Failure  string
	Turns    int
	Attempts []spend.Attempt
	// Screenshot is the exploration's tab at the end, as a PNG.
	Screenshot []byte
}

// CostUSD is the exploration's total spend.
func (r ExploreResult) CostUSD() float64 {
	var total float64
	for _, a := range r.Attempts {
		total += a.CostUSD
	}
	return total
}

// Explorer runs explorations with Claude driving the sandboxed browser.
type Explorer struct {
	client  anthropic.Client
	browser *browser.Browser
	// out gets one line per turn and per tool call, as they happen.
	out io.Writer
}

func NewExplorer(client anthropic.Client, b *browser.Browser, out io.Writer) *Explorer {
	return &Explorer{client: client, browser: b, out: out}
}

// Explore runs one exploration. A blocked report, a limit or a refusal is a result with Failure set. An error means
// the exploration couldn't run to an end; the result still holds what it spent.
func (e *Explorer) Explore(ctx context.Context, req ExploreRequest) (res ExploreResult, err error) {
	if !req.Site.Allows(req.StartURL) {
		return res, fmt.Errorf("agent: the start URL %s is not on %s", req.StartURL, req.Site.Domain)
	}
	runCtx, cancel := context.WithTimeout(ctx, maxRunTime)
	defer cancel()

	session, err := e.browser.NewSession(runCtx, req.Site)
	if err != nil {
		return res, err
	}
	defer func() { err = errors.Join(err, session.Close()) }()

	res.Failure, err = e.loop(runCtx, &browserExecutor{browser: e.browser, session: session, site: req.Site}, req, &res)
	if err != nil && runCtx.Err() != nil && ctx.Err() == nil {
		res.Failure, err = fmt.Sprintf("reached the %s time limit", maxRunTime), nil
	}

	// Taken after the time limit too, because a screenshot of where it got stuck is the most useful one.
	shotCtx, cancelShot := context.WithTimeout(context.WithoutCancel(ctx), screenshotTimeout)
	defer cancelShot()
	png, shotErr := session.Screenshot(shotCtx)
	res.Screenshot = png
	return res, errors.Join(err, shotErr)
}

// loop runs the conversation until report_result is accepted or the exploration fails, and returns why it failed.
func (e *Explorer) loop(ctx context.Context, x executor, req ExploreRequest, res *ExploreResult) (string, error) {
	params := newParams(req)
	nudged := false
	for res.Turns < maxTurns {
		res.Turns++
		msg, err := e.client.Beta.Messages.New(ctx, params)
		if err != nil {
			return "", fmt.Errorf("agent: turn %d: %w", res.Turns, err)
		}
		res.Attempts = append(res.Attempts, spend.Attempts(*msg)...)
		// Appended unchanged, thinking blocks included: Opus 5.5 rejects an edited history.
		params.Messages = append(params.Messages, msg.ToParam())
		fmt.Fprintf(e.out, "turn %d (%s, $%.4f so far)\n", res.Turns, msg.StopReason, res.CostUSD())
		printText(e.out, msg)

		if cost := res.CostUSD(); cost > maxCostUSD {
			return fmt.Sprintf("spent $%.2f, over the $%.2f limit", cost, maxCostUSD), nil
		}
		switch msg.StopReason {
		case anthropic.BetaStopReasonToolUse:
			results, outcome, err := dispatch(ctx, x, toolCalls(msg), e.out)
			if err != nil {
				return "", err
			}
			if outcome != nil {
				res.Outcome = *outcome
				if outcome.Report.Blocked {
					return "blocked", nil
				}
				return "", nil
			}
			params.Messages = append(params.Messages, toolResultsMessage(results))
		case anthropic.BetaStopReasonEndTurn:
			if nudged {
				return "ended twice without calling report_result", nil
			}
			nudged = true
			params.Messages = append(params.Messages, anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(nudgeText)))
		case anthropic.BetaStopReasonRefusal:
			return fmt.Sprintf("refusal (%s)", msg.StopDetails.Category), nil
		default:
			return fmt.Sprintf("the response stopped with %s", msg.StopReason), nil
		}
	}
	return fmt.Sprintf("reached the %d-turn limit", maxTurns), nil
}

func toolCalls(msg *anthropic.BetaMessage) []toolCall {
	var calls []toolCall
	for _, b := range msg.Content {
		if b.Type == "tool_use" {
			calls = append(calls, toolCall{ID: b.ID, Name: b.Name, ToolsetName: b.ToolsetName, Input: b.Input})
		}
	}
	return calls
}

func toolResultsMessage(results []anthropic.BetaToolResultBlockParam) anthropic.BetaMessageParam {
	blocks := make([]anthropic.BetaContentBlockParamUnion, len(results))
	for i := range results {
		blocks[i] = anthropic.BetaContentBlockParamUnion{OfToolResult: &results[i]}
	}
	return anthropic.NewBetaUserMessage(blocks...)
}

func printText(out io.Writer, msg *anthropic.BetaMessage) {
	for _, b := range msg.Content {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			fmt.Fprintf(out, "  says: %s\n", strings.Join(strings.Fields(b.Text), " "))
		}
	}
}
