package monitor

import (
	"context"
	"fmt"
	"log/slog"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

// BrowserRunner runs each recipe in a session of its own, so no cookies or storage carry over between checks.
type BrowserRunner struct {
	Browser *browser.Browser
	Logger  *slog.Logger
}

func (r BrowserRunner) RunRecipe(ctx context.Context, site policy.Site, rec browser.Recipe) browser.RecipeOutcome {
	sess, err := r.Browser.NewSession(ctx, site)
	if err != nil {
		// Mostly the browser restarting, which the spec counts as transient.
		return browser.RecipeOutcome{Kind: browser.Transient, Err: "couldn't open a browser session: " + err.Error()}
	}
	defer func() {
		// The outcome doesn't depend on a clean close, so a failed close is logged rather than failing the check.
		if err := sess.Close(); err != nil {
			r.Logger.ErrorContext(ctx, "monitor: close a recipe's browser session", "site", site.Domain, "err", err)
		}
	}()
	return sess.RunRecipe(ctx, rec)
}

// PageText loads url in a session of its own and returns the page's visible text.
func (r BrowserRunner) PageText(ctx context.Context, site policy.Site, url string) (string, error) {
	sess, err := r.Browser.NewSession(ctx, site)
	if err != nil {
		return "", fmt.Errorf("open a browser session: %w", err)
	}
	defer func() {
		// The text doesn't depend on a clean close, so a failed close is logged rather than failing the check.
		if err := sess.Close(); err != nil {
			r.Logger.ErrorContext(ctx, "monitor: close a page text's browser session", "site", site.Domain, "err", err)
		}
	}()
	if err := sess.GoTo(ctx, url); err != nil {
		return "", err
	}
	// A redirect off the site must not have its text judged as the monitored page's.
	if err := sess.CheckSite(ctx); err != nil {
		return "", err
	}
	return sess.PageText(ctx)
}
