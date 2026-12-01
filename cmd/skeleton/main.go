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
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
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
	// The skeleton has no store, so it runs without a budget: a nil gate and ledger. It is the only caller allowed to.
	res, exploreErr := agent.NewExplorer(anthropic.NewClient(), b, nil, nil, os.Stdout).Explore(ctx, agent.ExploreRequest{
		Kind:     agent.KindExploration,
		Question: question,
		StartURL: startURL,
		Site:     site,
	})
	printResult(res, exploreErr)
	if len(res.Screenshot) > 0 {
		path, err := saveScreenshot(startURL, res.Screenshot)
		if err != nil {
			return errors.Join(exploreErr, err)
		}
		fmt.Printf("Screenshot: %s\n", path)
	}
	return exploreErr
}

func printResult(res agent.ExploreResult, exploreErr error) {
	fmt.Println()
	switch {
	case exploreErr != nil:
		fmt.Println("Result: the exploration stopped with an error (printed last)")
	case res.Failure != "":
		fmt.Printf("Result: failed: %s\n", res.Failure)
	default:
		fmt.Println("Result: accepted")
	}
	if r := res.Report; r != (agent.Report{}) {
		fmt.Printf("Answer: %s\n", r.Answer)
		fmt.Printf("Condition: %s\n", r.Condition)
		fmt.Printf("condition_met: %v\n", r.ConditionMet)
		if r.Recipe != nil {
			fmt.Printf("Recipe URL: %s\n", r.Recipe.URL)
			fmt.Printf("Recipe extract_js: %s\n", r.Recipe.ExtractJS)
		}
		fmt.Printf("Interval: %d minutes (%s)\n", r.IntervalMinutes, r.IntervalReason)
	}
	if res.Extract != "" {
		fmt.Printf("Extract (the app ran the recipe): %s\n", res.Extract)
	}
	fmt.Printf("Turns: %d\n", res.Turns)
	fmt.Println("Spend per attempt:")
	for i, a := range res.Attempts {
		fmt.Printf("  %2d  %s  input %d, cache write %d, cache read %d, output %d  $%.4f\n", i+1, a.Model,
			a.InputTokens, a.CacheWriteTokens, a.CacheReadTokens, a.OutputTokens, a.CostUSD)
	}
	fmt.Printf("Total: $%.4f\n", res.CostUSD())
}

func saveScreenshot(startURL string, png []byte) (string, error) {
	u, err := url.Parse(startURL)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(screenshotDir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(screenshotDir, fmt.Sprintf("%s-%s.png", u.Hostname(), time.Now().UTC().Format("20060102T150405Z")))
	if err := os.WriteFile(path, png, 0o644); err != nil {
		return "", err
	}
	return path, nil
}
