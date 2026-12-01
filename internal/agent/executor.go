package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"changedetection/internal/browser"
	"changedetection/internal/policy"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// browserExecutor runs the model's calls against the exploration's tab, and report_result's recipe in a fresh
// session of the same browser.
type browserExecutor struct {
	browser *browser.Browser
	session *browser.Session
	site    policy.Site
}

// openBrowserExecutor opens the exploration's session on b.
func openBrowserExecutor(ctx context.Context, b *browser.Browser, site policy.Site) (executor, error) {
	s, err := b.NewSession(ctx, site)
	if err != nil {
		return nil, err
	}
	return &browserExecutor{browser: b, session: s, site: site}, nil
}

func (x *browserExecutor) Member(
	ctx context.Context,
	name string,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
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

func (x *browserExecutor) member(
	ctx context.Context,
	name string,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var common struct {
		TabID string `json:"tab_id"`
	}
	if err := json.Unmarshal(input, &common); err != nil {
		return nil, fmt.Errorf("%s: bad input: %w", name, err)
	}
	if common.TabID != "" && common.TabID != tabID {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return nil, fmt.Errorf("there is no tab %q; the only tab is %s.", common.TabID, tabID)
	}

	switch name {
	case "navigate":
		return x.navigate(ctx, input)
	case "read_page":
		return x.readPage(ctx, input)
	case "find":
		return x.find(ctx, input)
	case "get_page_text":
		out, err := x.session.PageText(ctx)
		if err != nil {
			return nil, err
		}
		return textResult(out), nil
	case "screenshot":
		png, err := x.session.Screenshot(ctx)
		if err != nil {
			return nil, err
		}
		return []anthropic.BetaToolResultBlockParamContentUnion{pngContent(png)}, nil
	case "left_click":
		return x.leftClick(ctx, input)
	case "scroll":
		return x.scroll(ctx, input)
	case "form_input":
		return x.formInput(ctx, input)
	case "wait":
		return x.wait(ctx, input)
	case "javascript_exec":
		return x.execJS(ctx, input)
	}
	//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
	return nil, fmt.Errorf("the %s member isn't available.", name)
}

// textResult is a member's result that is only text.
func textResult(s string) []anthropic.BetaToolResultBlockParamContentUnion {
	return []anthropic.BetaToolResultBlockParamContentUnion{textContent(s)}
}

func (x *browserExecutor) navigate(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserNavigateInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("navigate: bad input: %w", err)
	}
	if err := x.session.GoTo(ctx, in.URL); err != nil {
		return nil, err
	}
	return textResult("Navigated."), nil
}

func (x *browserExecutor) readPage(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserReadPageInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("read_page: bad input: %w", err)
	}
	depth := int(in.Depth)
	if !in.JSON.Depth.Valid() {
		depth = browser.DefaultReadPageDepth
	}
	out, err := x.session.ReadPage(
		ctx,
		browser.ReadPageOptions{Filter: string(in.Filter), Depth: depth, Ref: in.Ref},
	)
	if err != nil {
		return nil, err
	}
	return textResult(out), nil
}

func (x *browserExecutor) find(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserFindInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("find: bad input: %w", err)
	}
	out, err := x.session.Find(ctx, in.Query)
	if err != nil {
		return nil, err
	}
	return textResult(out), nil
}

func (x *browserExecutor) leftClick(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserLeftClickInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("left_click: bad input: %w", err)
	}
	if in.Modifiers != "" {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return nil, errors.New("left_click doesn't support modifiers.")
	}
	var err error
	switch in.Target.Type {
	case "ref":
		err = x.session.ClickRef(ctx, in.Target.Ref)
	case "coordinate":
		err = x.session.ClickAt(ctx, float64(in.Target.X), float64(in.Target.Y))
	default:
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		err = fmt.Errorf("left_click: unknown target type %q.", in.Target.Type)
	}
	if err != nil {
		return nil, err
	}
	return textResult("Clicked."), nil
}

func (x *browserExecutor) scroll(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserScrollInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("scroll: bad input: %w", err)
	}
	if !in.Target.JSON.X.Valid() || !in.Target.JSON.Y.Valid() {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return nil, errors.New("scroll needs a coordinate target: {\"type\": \"coordinate\", \"x\": …, \"y\": …}.")
	}
	amount := in.ScrollAmount
	if !in.JSON.ScrollAmount.Valid() {
		amount = browser.DefaultScrollAmount
	}
	if err := x.session.Scroll(
		ctx,
		float64(in.Target.X),
		float64(in.Target.Y),
		string(in.ScrollDirection),
		amount,
	); err != nil {
		return nil, err
	}
	return textResult(fmt.Sprintf("Scrolled %s by %d.", in.ScrollDirection, amount)), nil
}

func (x *browserExecutor) formInput(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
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
	return textResult(fmt.Sprintf("Set %s.", in.Target.Ref)), nil
}

func (x *browserExecutor) wait(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserWaitInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("wait: bad input: %w", err)
	}
	if err := x.session.Wait(ctx, in.Duration); err != nil {
		return nil, err
	}
	return textResult(fmt.Sprintf("Waited %g s.", in.Duration)), nil
}

func (x *browserExecutor) execJS(
	ctx context.Context,
	input json.RawMessage,
) ([]anthropic.BetaToolResultBlockParamContentUnion, error) {
	var in anthropic.BetaBrowserJavascriptExecInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("javascript_exec: bad input: %w", err)
	}
	out, err := x.session.ExecJS(ctx, in.Text)
	if err != nil {
		return nil, err
	}
	return textResult(out), nil
}

func (x *browserExecutor) Tab(ctx context.Context) (string, string, error) {
	return x.session.Tab(ctx)
}

func (x *browserExecutor) Screenshot(ctx context.Context) ([]byte, error) {
	return x.session.Screenshot(ctx)
}

func (x *browserExecutor) Close() error {
	return x.session.Close()
}

// RunRecipe runs the recipe in a fresh session, as a routine check will. It returns the extract, or why the recipe is
// rejected.
func (x *browserExecutor) RunRecipe(ctx context.Context, recipe browser.Recipe) (string, string, error) {
	s, err := x.browser.NewSession(ctx, x.site)
	if err != nil {
		return "", "", err
	}
	extract, rejection, err := recipeVerdict(ctx, s.RunRecipe(ctx, recipe))
	return extract, rejection, errors.Join(err, s.Close())
}

// recipeVerdict returns the extract of a recipe run, or why the recipe is rejected.
func recipeVerdict(ctx context.Context, out browser.RecipeOutcome) (string, string, error) {
	// A cancelled exploration ends here, rather than telling the model to try again.
	if err := ctx.Err(); err != nil {
		return "", "", err
	}
	switch out.Kind {
	case browser.OK:
	case browser.Transient:
		return "", fmt.Sprintf("The app couldn't load the recipe URL just now: %s; try again or choose another URL.",
			out.Err), nil
	case browser.RecipeFailure:
		return "", fmt.Sprintf("The app ran the recipe and it failed: %s. Test the recipe with javascript_exec on "+
			"its URL, fix it and call report_result again.", out.Err), nil
	}
	if n := len([]rune(out.Extract)); n > maxExtractChars {
		return "", fmt.Sprintf("The recipe's extract has %d characters; it must have at most %d. "+
			"Return only what the question needs.", n, maxExtractChars), nil
	}
	return out.Extract, "", nil
}
