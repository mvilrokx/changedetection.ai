package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/policy"
	"changedetection/internal/spend"

	"github.com/anthropics/anthropic-sdk-go/v2"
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

// ErrExplorationFailed is wrapped by every error that means the exploration ran but has no answer. The causes are a
// report with an outcome other than answered, a limit, a refusal, cancellation or the budget. ExploreResult.Failure
// then says why, for people. Any other error from Explore is a bug or a broken dependency.
var ErrExplorationFailed = errors.New("agent: the exploration failed")

// outcomeFailures are the reasons shown for the outcomes that can't become a monitor. Answered can, so it has none.
var outcomeFailures = map[Outcome]string{
	OutcomeAnswered:   "",
	OutcomeBlocked:    "a bot check didn't clear",
	OutcomeNeedsLogin: "the answer is only shown after signing in, and monitors can't sign in",
	OutcomeNotFound:   "the page doesn't contain what the question asks about",
}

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
	// MonitorID and CheckID are what the spend, the steps and the events are recorded against. Only cmd/skeleton,
	// which has no store, leaves them 0.
	MonitorID, CheckID int64
}

// ExploreResult is what an exploration found and spent.
type ExploreResult struct {
	// Outcome is the accepted report's, and empty when no report was accepted.
	Outcome Outcome
	// Failure says why the exploration failed, and is empty when it answered.
	Failure string

	// From the accepted report. For an outcome other than answered, Answer says what kept Claude from answering.
	Answer          string
	Condition       string
	ConditionMet    bool
	Recipe          *browser.Recipe
	IntervalMinutes int
	IntervalReason  string
	// Extract is what the app got by running the recipe itself.
	Extract string

	Turns   int
	CostUSD float64
	// ScreenshotPath is a PNG of the exploration's final page, saved when it answered.
	ScreenshotPath string
}

// Gate refuses a request that could take the month's spend over the budget. *spend.Gate is the real one.
type Gate interface {
	Allow(ctx context.Context, worstCaseUSD float64) error
}

// Ledger records what each response cost. *spend.Ledger is the real one.
type Ledger interface {
	Record(ctx context.Context, monitorID, checkID *int64, attempts []spend.Attempt) (float64, error)
}

// Config is what an Explorer needs.
type Config struct {
	Client  anthropic.Client
	Browser *browser.Browser
	// Gate, Ledger, Steps and Events are nil only for cmd/skeleton, which has no store and so no budget or live feed.
	// Nothing else may leave them nil.
	Gate   Gate
	Ledger Ledger
	Steps  StepSink
	Events *events.Bus
	// ScreenshotDir is where a successful exploration's screenshot is saved, as <checkID>-<unix>.png.
	ScreenshotDir string
	// Out gets one line per turn and per tool call, as they happen.
	Out io.Writer
	// Now is the clock for the time limit, the events and the screenshot's name.
	Now func() time.Time
}

// Explorer runs explorations with Claude driving the sandboxed browser.
type Explorer struct {
	client anthropic.Client
	// open starts an exploration's browser session. Tests replace it.
	open          func(ctx context.Context, site policy.Site) (executor, error)
	gate          Gate
	ledger        Ledger
	steps         StepSink
	events        *events.Bus
	screenshotDir string
	out           io.Writer
	now           func() time.Time
}

func NewExplorer(c Config) *Explorer {
	return &Explorer{
		client: c.Client,
		open: func(ctx context.Context, site policy.Site) (executor, error) {
			return openBrowserExecutor(ctx, c.Browser, site)
		},
		gate:          c.Gate,
		ledger:        c.Ledger,
		steps:         c.Steps,
		events:        c.Events,
		screenshotDir: c.ScreenshotDir,
		out:           c.Out,
		now:           c.Now,
	}
}

// Explore runs one exploration. A failure, a reported outcome other than answered included, returns an error wrapping
// ErrExplorationFailed, with Failure set. Any other error means the exploration couldn't run to an end. Either way the
// result holds what was found and spent, and the browser session is closed.
func (e *Explorer) Explore(ctx context.Context, req ExploreRequest) (ExploreResult, error) {
	var res ExploreResult
	if err := req.check(); err != nil {
		return res, err
	}
	start := e.now()
	// The deadline stops a turn that is running; the loop checks the clock between turns.
	runCtx, cancel := context.WithTimeout(ctx, maxRunTime)
	defer cancel()

	x, err := e.open(runCtx, req.Site)
	if err != nil {
		return res, interrupted(ctx, runCtx, &res, err)
	}
	err = e.explore(ctx, runCtx, x, req, start, &res)
	return res, errors.Join(err, x.Close())
}

// explore runs the exploration in x's session and fills in res. ctx is the caller's context and runCtx the
// exploration's.
func (e *Explorer) explore(
	ctx, runCtx context.Context,
	x executor,
	req ExploreRequest,
	start time.Time,
	res *ExploreResult,
) error {
	a, err := e.loop(runCtx, x, req, start, res)
	if err != nil {
		return interrupted(ctx, runCtx, res, err)
	}
	r := a.report
	res.Outcome, res.Answer, res.Condition, res.ConditionMet = r.Outcome, r.Answer, r.Condition, r.ConditionMet
	res.IntervalMinutes, res.IntervalReason, res.Extract = r.IntervalMinutes, r.IntervalReason, a.extract
	if r.Outcome != OutcomeAnswered {
		return failed(res, outcomeFailures[r.Outcome], nil)
	}
	res.Recipe = &browser.Recipe{URL: r.Recipe.URL, ExtractJS: r.Recipe.ExtractJS}
	res.ScreenshotPath, err = e.saveScreenshot(ctx, x, req.CheckID)
	return err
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

// failed records reason as the exploration's failure and returns the error that says so. cause, if any, is wrapped
// too, so that callers can tell a cancellation or the budget from the rest.
func failed(res *ExploreResult, reason string, cause error) error {
	res.Failure = reason
	if cause != nil {
		return fmt.Errorf("%w: %s: %w", ErrExplorationFailed, reason, cause)
	}
	return fmt.Errorf("%w: %s", ErrExplorationFailed, reason)
}

// interrupted returns the failure behind err when the exploration was cancelled or ran out of time. It's needed because
// whatever was running then fails with a context error of its own. ctx is the caller's context and runCtx the
// exploration's.
func interrupted(ctx, runCtx context.Context, res *ExploreResult, err error) error {
	switch {
	case errors.Is(err, ErrExplorationFailed):
		return err
	case ctx.Err() != nil:
		return failed(res, "cancelled", context.Cause(ctx))
	case runCtx.Err() != nil:
		return failed(res, timeLimitFailure, nil)
	}
	return err
}

var timeLimitFailure = fmt.Sprintf("reached the %g-minute time limit", maxRunTime.Minutes())

// loop runs the conversation until report_result is accepted, and returns the accepted report.
func (e *Explorer) loop(
	ctx context.Context,
	x executor,
	req ExploreRequest,
	start time.Time,
	res *ExploreResult,
) (*accepted, error) {
	params := newParams(req)
	inputTokens := firstInputTokens(req)
	step := func(ctx context.Context, c toolCall) error { return e.step(ctx, req, c) }
	nudged := false
	for {
		if err := e.checkLimits(ctx, start, inputTokens, res); err != nil {
			return nil, err
		}
		sent := len(params.Messages)
		msg, err := e.turn(ctx, req, &params, res)
		if err != nil {
			return nil, err
		}
		switch msg.StopReason {
		case anthropic.BetaStopReasonToolUse:
			results, accepted, dispatchErr := dispatch(ctx, x, req.Site, toolCalls(msg), step, e.out)
			if dispatchErr != nil {
				return nil, dispatchErr
			}
			if accepted != nil {
				return accepted, nil
			}
			params.Messages = append(params.Messages, toolResultsMessage(results))
		case anthropic.BetaStopReasonEndTurn:
			if nudged {
				return nil, failed(res, "ended twice without calling report_result", nil)
			}
			nudged = true
			params.Messages = append(
				params.Messages,
				anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(nudgeText)),
			)
		case anthropic.BetaStopReasonRefusal:
			return nil, failed(res, refusalFailure(msg), nil)
		case anthropic.BetaStopReasonMaxTokens, anthropic.BetaStopReasonStopSequence, anthropic.BetaStopReasonPauseTurn,
			anthropic.BetaStopReasonCompaction, anthropic.BetaStopReasonModelContextWindowExceeded:
			fallthrough
		default:
			return nil, failed(res, fmt.Sprintf("the response stopped with %s", msg.StopReason), nil)
		}
		if inputTokens, err = nextInputTokens(msg.Usage, params.Messages[sent:]); err != nil {
			return nil, fmt.Errorf("agent: turn %d: %w", res.Turns, err)
		}
	}
}

// checkLimits fails the exploration when it has used up its turns or its time. It does the same when the next turn, of
// about inputTokens, could take the month's spend over the budget.
func (e *Explorer) checkLimits(ctx context.Context, start time.Time, inputTokens int64, res *ExploreResult) error {
	if res.Turns == maxTurns {
		return failed(res, fmt.Sprintf("reached the %d-turn limit", maxTurns), nil)
	}
	if e.now().Sub(start) >= maxRunTime {
		return failed(res, timeLimitFailure, nil)
	}
	if e.gate != nil {
		err := e.gate.Allow(ctx, spend.WorstCase(model, inputTokens, maxTokens))
		if errors.Is(err, spend.ErrBudgetExhausted) {
			return failed(res, "the monthly AI budget is used up", err)
		}
		if err != nil {
			return fmt.Errorf("agent: turn %d: %w", res.Turns+1, err)
		}
	}
	return nil
}

// turn sends the conversation in params, records what the response cost and appends the response to params. It fails
// the exploration once the cost is over the limit.
func (e *Explorer) turn(
	ctx context.Context,
	req ExploreRequest,
	params *anthropic.BetaMessageNewParams,
	res *ExploreResult,
) (*anthropic.BetaMessage, error) {
	res.Turns++
	msg, err := e.client.Beta.Messages.New(ctx, *params)
	if err != nil {
		return nil, fmt.Errorf("agent: turn %d: %w", res.Turns, err)
	}
	attempts := spend.Attempts(*msg)
	for _, a := range attempts {
		res.CostUSD += a.CostUSD
	}
	if e.ledger != nil {
		// The money is spent whether or not the exploration has been cancelled or run out of time. So the record
		// must not be cut short with the exploration.
		if _, err := e.ledger.Record(
			context.WithoutCancel(ctx),
			optionalID(req.MonitorID),
			optionalID(req.CheckID),
			attempts,
		); err != nil {
			return nil, fmt.Errorf("agent: turn %d: %w", res.Turns, err)
		}
	}
	// Appended unchanged, thinking blocks included: Opus 5.5 rejects an edited history.
	params.Messages = append(params.Messages, msg.ToParam())
	fmt.Fprintf(e.out, "turn %d (%s, %s, $%.4f so far)\n", res.Turns, msg.StopReason, models(attempts), res.CostUSD)
	printText(e.out, msg)

	if res.CostUSD > maxCostUSD {
		return nil, failed(res, fmt.Sprintf("spent $%.2f, over the $%.2f limit", res.CostUSD, maxCostUSD), nil)
	}
	return msg, nil
}

// refusalFailure is the failure reason for a response that Claude refused to finish.
func refusalFailure(msg *anthropic.BetaMessage) string {
	reason := "Claude declined to continue"
	if c := msg.StopDetails.Category; c != "" {
		reason += fmt.Sprintf(" (%s)", c)
	}
	return reason
}

// step records a tool call in the exploration's live feed and tells the open pages about it.
func (e *Explorer) step(ctx context.Context, req ExploreRequest, c toolCall) error {
	if e.steps != nil {
		if err := e.steps.Step(ctx, req.CheckID, stepText(c)); err != nil {
			return err
		}
	}
	if e.events != nil {
		e.events.Publish(events.Event{Kind: events.KindExplorationStep, MonitorID: req.MonitorID, At: e.now()})
	}
	return nil
}

// saveScreenshot saves a PNG of the exploration's tab in the screenshot directory and returns its path. It saves none
// and returns "" when the tab shows data rather than a web page.
func (e *Explorer) saveScreenshot(ctx context.Context, x executor, checkID int64) (string, error) {
	// The exploration has answered and been paid for, so neither its deadline nor a late cancellation should cost it
	// the screenshot.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), screenshotTimeout)
	defer cancel()
	contentType, err := x.ContentType(ctx)
	if err != nil {
		return "", fmt.Errorf("agent: screenshot: %w", err)
	}
	// A recipe can read a data feed, such as a shop's product JSON. A picture of raw data doesn't help the person
	// review the answer: the review page shows what each check reads instead.
	if contentType != "text/html" && contentType != "application/xhtml+xml" {
		return "", nil
	}
	png, err := x.Screenshot(ctx)
	if err != nil {
		return "", fmt.Errorf("agent: screenshot: %w", err)
	}
	if err := os.MkdirAll(e.screenshotDir, 0o750); err != nil {
		return "", fmt.Errorf("agent: screenshot: %w", err)
	}
	path := filepath.Join(e.screenshotDir, fmt.Sprintf("%d-%d.png", checkID, e.now().Unix()))
	//nolint:gosec // A screenshot isn't secret, and make skeleton writes it as root for the host user to open.
	if err := os.WriteFile(path, png, 0o644); err != nil {
		return "", fmt.Errorf("agent: screenshot: %w", err)
	}
	return path, nil
}

// optionalID is how the ledger takes an ID that cmd/skeleton leaves 0.
func optionalID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// models names the model of each [spend.Attempt] of a response, which shows a refusal fallback.
func models(attempts []spend.Attempt) string {
	names := make([]string, len(attempts))
	for i, a := range attempts {
		names[i] = a.Model
	}
	return strings.Join(names, " then ")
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
