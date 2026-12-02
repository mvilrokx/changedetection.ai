// Command skeleton runs one exploration in the target configuration and prints what happened. It is the walking
// skeleton of plan Task 1.6, and each run costs money.
//
// Usage: skeleton <start-url> <question…>
//
// It reads ANTHROPIC_API_KEY from the environment, and ANTHROPIC_BASE_URL when it is set.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/policy"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

const (
	cdpAddr       = "browser:9223"
	screenshotDir = "out/skeleton"
	// The program's name, the start URL and at least one word of the question.
	minArgs = 3
)

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "skeleton:", err)
		os.Exit(1)
	}
}

func run(out io.Writer) error {
	if len(os.Args) < minArgs {
		return errors.New("usage: skeleton <start-url> <question…>")
	}
	startURL, question := os.Args[1], strings.Join(os.Args[2:], " ")
	site, err := policy.SiteOf(startURL)
	if err != nil {
		return err
	}
	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		return errors.New("ANTHROPIC_API_KEY is not set")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	b, err := browser.Connect(ctx, cdpAddr)
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "Exploring %s (site %s)\nQuestion: %s\n\n", startURL, site.Domain, question)
	// The skeleton has no store, so it runs without a budget or a live feed: a nil gate, ledger, step sink and event
	// bus. It is the only caller allowed to.
	explorer := agent.NewExplorer(agent.Config{
		Client:        anthropic.NewClient(),
		Browser:       b,
		ScreenshotDir: screenshotDir,
		Out:           out,
		Now:           time.Now,
	})
	res, err := explorer.Explore(ctx, agent.ExploreRequest{
		Kind:     agent.KindExploration,
		Question: question,
		StartURL: startURL,
		Site:     site,
	})
	printResult(out, res, err)
	return err
}

func printResult(out io.Writer, res agent.ExploreResult, err error) {
	fmt.Fprintln(out)
	switch {
	case errors.Is(err, agent.ErrExplorationFailed):
		fmt.Fprintf(out, "Result: failed: %s\n", res.Failure)
	case err != nil:
		fmt.Fprintln(out, "Result: the exploration stopped with an error (printed last)")
	default:
		fmt.Fprintln(out, "Result: answered")
	}
	if res.Outcome != "" {
		fmt.Fprintf(out, "Outcome: %s\n", res.Outcome)
		fmt.Fprintf(out, "Answer: %s\n", res.Answer)
		fmt.Fprintf(out, "Condition: %s\n", res.Condition)
		fmt.Fprintf(out, "condition_met: %v\n", res.ConditionMet)
		fmt.Fprintf(out, "Interval: %d minutes (%s)\n", res.IntervalMinutes, res.IntervalReason)
	}
	if res.Recipe != nil {
		fmt.Fprintf(out, "Recipe URL: %s\n", res.Recipe.URL)
		fmt.Fprintf(out, "Recipe extract_js: %s\n", res.Recipe.ExtractJS)
		fmt.Fprintf(out, "Extract (the app ran the recipe): %s\n", res.Extract)
	}
	if res.ScreenshotPath != "" {
		fmt.Fprintf(out, "Screenshot: %s\n", res.ScreenshotPath)
	}
	fmt.Fprintf(out, "Turns: %d\n", res.Turns)
	fmt.Fprintf(out, "Total: $%.4f\n", res.CostUSD)
}
