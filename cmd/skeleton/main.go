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
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"changedetection/internal/agent"
	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

const (
	cdpAddr       = "browser:9223"
	screenshotDir = "out/skeleton"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "skeleton:", err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) < 3 {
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

	fmt.Printf("Exploring %s (site %s)\nQuestion: %s\n\n", startURL, site.Domain, question)
	// The skeleton has no store, so it runs without a budget or a live feed: a nil gate, ledger, step sink and event
	// bus. It is the only caller allowed to.
	explorer := agent.NewExplorer(agent.Config{
		Client:        anthropic.NewClient(),
		Browser:       b,
		ScreenshotDir: screenshotDir,
		Out:           os.Stdout,
		Now:           time.Now,
	})
	res, err := explorer.Explore(ctx, agent.ExploreRequest{
		Kind:     agent.KindExploration,
		Question: question,
		StartURL: startURL,
		Site:     site,
	})
	printResult(res, err)
	return err
}

func printResult(res agent.ExploreResult, err error) {
	fmt.Println()
	switch {
	case errors.Is(err, agent.ErrExplorationFailed):
		fmt.Printf("Result: failed: %s\n", res.Failure)
	case err != nil:
		fmt.Println("Result: the exploration stopped with an error (printed last)")
	default:
		fmt.Println("Result: answered")
	}
	if res.Outcome != "" {
		fmt.Printf("Outcome: %s\n", res.Outcome)
		fmt.Printf("Answer: %s\n", res.Answer)
		fmt.Printf("Condition: %s\n", res.Condition)
		fmt.Printf("condition_met: %v\n", res.ConditionMet)
		fmt.Printf("Interval: %d minutes (%s)\n", res.IntervalMinutes, res.IntervalReason)
	}
	if res.Recipe != nil {
		fmt.Printf("Recipe URL: %s\n", res.Recipe.URL)
		fmt.Printf("Recipe extract_js: %s\n", res.Recipe.ExtractJS)
		fmt.Printf("Extract (the app ran the recipe): %s\n", res.Extract)
	}
	if res.ScreenshotPath != "" {
		fmt.Printf("Screenshot: %s\n", res.ScreenshotPath)
	}
	fmt.Printf("Turns: %d\n", res.Turns)
	fmt.Printf("Total: $%.4f\n", res.CostUSD)
}
