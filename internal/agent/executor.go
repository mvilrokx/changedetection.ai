package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

const (
	// recipeRetryWindow covers pages that fill in their data after the load event.
	recipeRetryWindow = 15 * time.Second
	recipeRetryEvery  = 500 * time.Millisecond
)

// browserExecutor runs the model's calls against the exploration's tab, and report_result's recipe in a fresh
// session of the same browser.
type browserExecutor struct {
	browser *browser.Browser
	session *browser.Session
	site    policy.Site
}

func (x *browserExecutor) Member(ctx context.Context, name string, input json.RawMessage) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	content, err := x.member(ctx, name, input)
	// Even a failed action can have moved the page, so the site lock runs after every member.
	if siteErr := x.session.CheckSite(ctx); siteErr != nil {
		return nil, siteErr
	}
	return content, err
}

func (x *browserExecutor) member(ctx context.Context, name string, input json.RawMessage) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var common struct {
		TabID string `json:"tab_id"`
	}
	if err := json.Unmarshal(input, &common); err != nil {
		return nil, fmt.Errorf("%s: bad input: %w", name, err)
	}
	if common.TabID != "" && common.TabID != tabID {
		return nil, fmt.Errorf("there is no tab %q; the only tab is %s.", common.TabID, tabID)
	}
	text := func(s string) []anthropic.BetaToolResultBlockParamContentUnion {
		return []anthropic.BetaToolResultBlockParamContentUnion{textContent(s)}
	}

	switch name {
	case "navigate":
		var in anthropic.BetaBrowserNavigateInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("navigate: bad input: %w", err)
		}
		if err := x.session.GoTo(ctx, in.URL); err != nil {
			return nil, err
		}
		return text("Navigated."), nil

	case "read_page":
		var in anthropic.BetaBrowserReadPageInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("read_page: bad input: %w", err)
		}
		if in.Ref != "" || in.Depth != 0 {
			return nil, errors.New("read_page doesn't support ref or depth yet. Read the whole page, or use filter \"interactive\".")
		}
		// Without a viewport filter, the default and "all" both list the whole page.
		out, err := x.session.ReadPage(ctx, in.Filter == anthropic.BetaBrowserReadPageFilterInteractive)
		if err != nil {
			return nil, err
		}
		return text(out), nil

	case "get_page_text":
		out, err := x.session.PageText(ctx)
		if err != nil {
			return nil, err
		}
		return text(out), nil

	case "screenshot":
		png, err := x.session.Screenshot(ctx)
		if err != nil {
			return nil, err
		}
		return []anthropic.BetaToolResultBlockParamContentUnion{pngContent(png)}, nil

	case "left_click":
		var in anthropic.BetaBrowserLeftClickInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("left_click: bad input: %w", err)
		}
		if in.Modifiers != "" {
			return nil, errors.New("left_click doesn't support modifiers.")
		}
		var err error
		switch in.Target.Type {
		case "ref":
			err = x.session.ClickRef(ctx, in.Target.Ref)
		case "coordinate":
			err = x.session.ClickAt(ctx, float64(in.Target.X), float64(in.Target.Y))
		default:
			err = fmt.Errorf("left_click: unknown target type %q.", in.Target.Type)
		}
		if err != nil {
			return nil, err
		}
		return text("Clicked."), nil

	case "wait":
		var in anthropic.BetaBrowserWaitInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("wait: bad input: %w", err)
		}
		if err := x.session.Wait(ctx, in.Duration); err != nil {
			return nil, err
		}
		return text(fmt.Sprintf("Waited %g s.", in.Duration)), nil

	case "javascript_exec":
		var in anthropic.BetaBrowserJavascriptExecInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("javascript_exec: bad input: %w", err)
		}
		out, err := x.session.ExecJS(ctx, in.Text)
		if err != nil {
			return nil, err
		}
		return text(out), nil
	}
	return nil, fmt.Errorf("the %s member isn't available.", name)
}

func (x *browserExecutor) Tab(ctx context.Context) (string, string, error) {
	return x.session.Tab(ctx)
}

// Report checks a report_result call and, unless it is blocked, runs its recipe the way a routine check will.
func (x *browserExecutor) Report(ctx context.Context, input json.RawMessage) (Outcome, string, error) {
	var r Report
	if err := json.Unmarshal(input, &r); err != nil {
		return Outcome{}, fmt.Sprintf("report_result: bad input: %v", err), nil
	}
	if rejection := checkReport(x.site, r); rejection != "" {
		return Outcome{}, rejection, nil
	}
	if r.Blocked {
		return Outcome{Report: r}, "", nil
	}
	extract, rejection, err := x.runRecipe(ctx, *r.Recipe)
	if err != nil || rejection != "" {
		return Outcome{}, rejection, err
	}
	return Outcome{Report: r, Extract: extract}, "", nil
}

// runRecipe loads the recipe in a fresh session and evaluates extract_js, retrying while it throws or comes back
// empty. It returns the extract, or why the recipe is rejected.
func (x *browserExecutor) runRecipe(ctx context.Context, recipe Recipe) (extract, rejection string, err error) {
	s, err := x.browser.NewSession(ctx, x.site)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, s.Close()) }()

	if err := s.Navigate(ctx, recipe.URL); err != nil {
		return "", fmt.Sprintf("The app could not load the recipe's URL: %v", err), nil
	}
	if err := s.CheckSite(ctx); err != nil {
		return "", fmt.Sprintf("The recipe's URL redirected off the site: %v", err), nil
	}
	deadline := time.Now().Add(recipeRetryWindow)
	for {
		v, evalErr := s.EvalOnSite(ctx, recipe.ExtractJS)
		if errors.Is(evalErr, browser.ErrLeftSite) {
			return "", fmt.Sprintf("The page left the site while the app ran the recipe: %v", evalErr), nil
		}
		got, empty := extractString(v)
		if evalErr == nil && !empty {
			if n := len([]rune(got)); n > maxExtractChars {
				return "", fmt.Sprintf("The recipe's extract has %d characters; it must have at most %d. "+
					"Return only what the question needs.", n, maxExtractChars), nil
			}
			return got, "", nil
		}
		if time.Now().After(deadline) {
			if evalErr != nil {
				return "", fmt.Sprintf("The app ran the recipe and extract_js kept failing for %s: %v",
					recipeRetryWindow, evalErr), nil
			}
			return "", fmt.Sprintf("The app ran the recipe and extract_js returned nothing for %s.",
				recipeRetryWindow), nil
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(recipeRetryEvery):
		}
	}
}
