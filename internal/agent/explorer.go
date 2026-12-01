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

// Kind is what an exploration is for. The values are the store's check kinds.
type Kind string

const (
	// KindExploration answers a new monitor's question.
	KindExploration Kind = "exploration"
	// KindRepair finds a new recipe after the old one kept failing. It starts from the old recipe and last answer.
	KindRepair Kind = "repair"
	// KindReexplore answers the question again from scratch, at the user's request.
	KindReexplore Kind = "reexplore"
	// KindCrosscheck answers the question again from scratch after the weekly cross-check disagreed.
	KindCrosscheck Kind = "crosscheck"
)

// ExploreRequest is one exploration: a question about a page, locked to the page's site.
type ExploreRequest struct {
	Kind     Kind
	Question string
	StartURL string
	Site     policy.Site
	// PrevRecipe, PrevAnswer and FailureReason are a repair's context: the recipe that kept failing, the last answer
	// it gave, and why it failed. Only a repair uses them, and it needs PrevRecipe.
	PrevRecipe    *browser.Recipe
	PrevAnswer    string
	FailureReason string
	// MonitorID and CheckID are what the spend is recorded against. Either may be nil.
	MonitorID, CheckID *int64
}

// ExploreResult is what an exploration produced and spent. Failure is empty when an answered report_result was
// accepted.
type ExploreResult struct {
	Accepted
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

// Gate refuses a request that could take the month's spend over the budget. *spend.Gate is the real one.
type Gate interface {
	Allow(ctx context.Context, worstCaseUSD float64) error
}

// Ledger records what each response cost. *spend.Ledger is the real one.
type Ledger interface {
	Record(ctx context.Context, monitorID, checkID *int64, attempts []spend.Attempt) (float64, error)
}

// Explorer runs explorations with Claude driving the sandboxed browser.
type Explorer struct {
	client  anthropic.Client
	browser *browser.Browser
	// gate and ledger are nil only for cmd/skeleton, which has no store and so no budget. Nothing else may leave them
	// nil.
	gate   Gate
	ledger Ledger
	// out gets one line per turn and per tool call, as they happen.
	out io.Writer
}

func NewExplorer(client anthropic.Client, b *browser.Browser, gate Gate, ledger Ledger, out io.Writer) *Explorer {
	return &Explorer{client: client, browser: b, gate: gate, ledger: ledger, out: out}
}

// Explore runs one exploration. A report with an outcome other than answered, a limit or a refusal is a result with
// Failure set. An error means the exploration couldn't run to an end; the result still holds what it spent.
func (e *Explorer) Explore(ctx context.Context, req ExploreRequest) (res ExploreResult, err error) {
	if err := req.check(); err != nil {
		return res, err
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

func (r ExploreRequest) check() error {
	switch r.Kind {
	case KindExploration, KindReexplore, KindCrosscheck:
	case KindRepair:
		if r.PrevRecipe == nil {
			return errors.New("agent: a repair needs the recipe it repairs")
		}
	default:
		return fmt.Errorf("agent: unknown exploration kind %q", r.Kind)
	}
	if !r.Site.Allows(r.StartURL) {
		return fmt.Errorf("agent: the start URL %s is not on %s", r.StartURL, r.Site.Domain)
	}
	return nil
}

// loop runs the conversation until report_result is accepted or the exploration fails, and returns why it failed.
func (e *Explorer) loop(ctx context.Context, x executor, req ExploreRequest, res *ExploreResult) (string, error) {
	params := newParams(req)
	inputTokens := firstInputTokens(req)
	nudged := false
	for res.Turns < maxTurns {
		if e.gate != nil {
			if err := e.gate.Allow(ctx, spend.WorstCase(model, inputTokens, maxTokens)); err != nil {
				return "", fmt.Errorf("agent: turn %d: %w", res.Turns+1, err)
			}
		}
		res.Turns++
		sent := len(params.Messages)
		msg, err := e.client.Beta.Messages.New(ctx, params)
		if err != nil {
			return "", fmt.Errorf("agent: turn %d: %w", res.Turns, err)
		}
		attempts := spend.Attempts(*msg)
		res.Attempts = append(res.Attempts, attempts...)
		if e.ledger != nil {
			// The money is spent whether or not the exploration has run out of time, so the record must not be cut
			// short with it.
			if _, err := e.ledger.Record(context.WithoutCancel(ctx), req.MonitorID, req.CheckID, attempts); err != nil {
				return "", fmt.Errorf("agent: turn %d: %w", res.Turns, err)
			}
		}
		// Appended unchanged, thinking blocks included: Opus 5.5 rejects an edited history.
		params.Messages = append(params.Messages, msg.ToParam())
		fmt.Fprintf(e.out, "turn %d (%s, $%.4f so far)\n", res.Turns, msg.StopReason, res.CostUSD())
		printText(e.out, msg)

		if cost := res.CostUSD(); cost > maxCostUSD {
			return fmt.Sprintf("spent $%.2f, over the $%.2f limit", cost, maxCostUSD), nil
		}
		switch msg.StopReason {
		case anthropic.BetaStopReasonToolUse:
			results, accepted, err := dispatch(ctx, x, toolCalls(msg), e.out)
			if err != nil {
				return "", err
			}
			if accepted != nil {
				res.Accepted = *accepted
				if o := accepted.Report.Outcome; o != OutcomeAnswered {
					return string(o), nil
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
		if inputTokens, err = nextInputTokens(msg.Usage, params.Messages[sent:]); err != nil {
			return "", fmt.Errorf("agent: turn %d: %w", res.Turns, err)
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
