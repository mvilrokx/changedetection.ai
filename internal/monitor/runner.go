package monitor

import (
	"context"
	"log/slog"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

// BrowserRunner runs each recipe in a session of its own, so no cookies or storage carry over between checks.
type BrowserRunner struct {
	Browser *browser.Browser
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
			slog.Error("monitor: close a recipe's browser session", "site", site.Domain, "err", err)
		}
	}()
	return sess.RunRecipe(ctx, rec)
}
