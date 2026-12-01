package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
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
	if err != nil {
		return nil, err
	}
	// Notes wait for a successful result, since an error result carries only the error.
	notes, err := x.session.TakeNotes()
	if err != nil {
		return nil, err
	}
	if len(notes) > 0 {
		content = append(content, textContent(strings.Join(notes, "\n")))
	}
	return content, nil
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
		depth := int(in.Depth)
		if !in.JSON.Depth.Valid() {
			depth = browser.DefaultReadPageDepth
		}
		out, err := x.session.ReadPage(ctx, browser.ReadPageOptions{Filter: string(in.Filter), Depth: depth, Ref: in.Ref})
		if err != nil {
			return nil, err
		}
		return text(out), nil

	case "find":
		var in anthropic.BetaBrowserFindInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("find: bad input: %w", err)
		}
		out, err := x.session.Find(ctx, in.Query)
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

	case "scroll":
		var in anthropic.BetaBrowserScrollInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("scroll: bad input: %w", err)
		}
		if !in.Target.JSON.X.Valid() || !in.Target.JSON.Y.Valid() {
			return nil, errors.New("scroll needs a coordinate target: {\"type\": \"coordinate\", \"x\": …, \"y\": …}.")
		}
		amount := in.ScrollAmount
		if !in.JSON.ScrollAmount.Valid() {
			amount = browser.DefaultScrollAmount
		}
		if err := x.session.Scroll(ctx, float64(in.Target.X), float64(in.Target.Y), string(in.ScrollDirection), amount); err != nil {
			return nil, err
		}
		return text(fmt.Sprintf("Scrolled %s by %d.", in.ScrollDirection, amount)), nil

	case "form_input":
		var in anthropic.BetaBrowserFormInputInput
		if err := json.Unmarshal(input, &in); err != nil {
			return nil, fmt.Errorf("form_input: bad input: %w", err)
		}
		var value any
		if err := json.Unmarshal([]byte(in.Value.RawJSON()), &value); err != nil {
			return nil, fmt.Errorf("form_input: bad value: %w", err)
		}
		if err := x.session.FormInput(ctx, in.Target.Ref, value); err != nil {
			return nil, err
		}
		return text(fmt.Sprintf("Set %s.", in.Target.Ref)), nil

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

// Report checks a report_result call and, when it is answered, runs its recipe the way a routine check will.
func (x *browserExecutor) Report(ctx context.Context, input json.RawMessage) (Accepted, string, error) {
	var r Report
	if err := json.Unmarshal(input, &r); err != nil {
		return Accepted{}, fmt.Sprintf("report_result: bad input: %v", err), nil
	}
	if rejection := checkReport(x.site, r); rejection != "" {
		return Accepted{}, rejection, nil
	}
	if r.Outcome != OutcomeAnswered {
		return Accepted{Report: r}, "", nil
	}
	extract, rejection, err := x.runRecipe(ctx, *r.Recipe)
	if err != nil || rejection != "" {
		return Accepted{}, rejection, err
	}
	return Accepted{Report: r, Extract: extract}, "", nil
}

// runRecipe runs the recipe in a fresh session, as a routine check will. It returns the extract, or why the recipe is
// rejected.
func (x *browserExecutor) runRecipe(ctx context.Context, recipe Recipe) (extract, rejection string, err error) {
	s, err := x.browser.NewSession(ctx, x.site)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, s.Close()) }()

	out := s.RunRecipe(ctx, browser.Recipe{URL: recipe.URL, ExtractJS: recipe.ExtractJS})
	// A cancelled exploration ends here, rather than telling the model to try again.
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	switch out.Kind {
	case browser.Transient:
		return "", fmt.Sprintf("The app couldn't load the recipe URL just now: %s; try again or choose another URL.",
			out.Err), nil
	case browser.RecipeFailure:
		return "", "The app ran the recipe and it failed: " + out.Err, nil
	}
	if n := len([]rune(out.Extract)); n > maxExtractChars {
		return "", fmt.Sprintf("The recipe's extract has %d characters; it must have at most %d. "+
			"Return only what the question needs.", n, maxExtractChars), nil
	}
	return out.Extract, "", nil
}
