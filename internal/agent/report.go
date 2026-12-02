package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

const (
	minIntervalMinutes = 5
	maxExtractChars    = 2000
)

// Outcome is how an exploration ended, as report_result reports it. Only OutcomeAnswered can become a monitor.
type Outcome string

const (
	OutcomeAnswered Outcome = "answered"
	// OutcomeBlocked means a bot check didn't clear.
	OutcomeBlocked Outcome = "blocked"
	// OutcomeNeedsLogin means the answer is only shown after signing in, which monitors never do.
	OutcomeNeedsLogin Outcome = "needs_login"
	// OutcomeNotFound means the page doesn't contain what the question asks about.
	OutcomeNotFound Outcome = "not_found"
)

// outcomes are the values of report_result's outcome enum, in the schema's order.
var outcomes = []Outcome{OutcomeAnswered, OutcomeBlocked, OutcomeNeedsLogin, OutcomeNotFound}

// report is the input of report_result.
type report struct {
	Answer          string        `json:"answer"`
	Condition       string        `json:"condition"`
	ConditionMet    bool          `json:"condition_met"`
	Recipe          *reportRecipe `json:"recipe"`
	IntervalMinutes int           `json:"interval_minutes"`
	IntervalReason  string        `json:"interval_reason"`
	Outcome         Outcome       `json:"outcome"`
}

type reportRecipe struct {
	URL       string `json:"url"`
	ExtractJS string `json:"extract_js"`
}

// accepted is an accepted report_result. extract is what the app got by running the recipe itself; it is empty unless
// the outcome is answered.
type accepted struct {
	report  report
	extract string
}

// acceptReport checks a report_result call and, when it is answered, runs its recipe the way a routine check will.
// It returns the accepted report, or why the model must change it.
func acceptReport(ctx context.Context, x executor, site policy.Site, input json.RawMessage) (*accepted, string, error) {
	var r report
	if err := json.Unmarshal(input, &r); err != nil {
		return nil, fmt.Sprintf("report_result: bad input: %v", err), nil
	}
	if rejection := checkReport(site, r); rejection != "" {
		return nil, rejection, nil
	}
	if r.Outcome != OutcomeAnswered {
		return &accepted{report: r}, "", nil
	}
	extract, rejection, err := x.RunRecipe(ctx, browser.Recipe{URL: r.Recipe.URL, ExtractJS: r.Recipe.ExtractJS})
	if err != nil || rejection != "" {
		return nil, rejection, err
	}
	return &accepted{report: r, extract: extract}, "", nil
}

// checkReport returns why a report must be rejected, or "" if it is accepted. For an answered report, accepted means
// the app goes on to run its recipe. The schema is strict but can't express the range and site rules, so they are
// checked here. A report with any other outcome fails the exploration, and its recipe and interval are never used, so
// they aren't checked.
func checkReport(site policy.Site, r report) string {
	switch r.Outcome {
	case OutcomeAnswered:
	case OutcomeBlocked, OutcomeNeedsLogin, OutcomeNotFound:
		return ""
	default:
		// The strict schema rules this out; the input still comes from outside the app.
		return `outcome must be one of "answered", "blocked", "needs_login" or "not_found".`
	}
	if r.Recipe == nil {
		return `outcome "answered" needs a recipe: a URL on the site and the extract_js that answers the question ` +
			`there. Test it with javascript_exec, then call report_result again.`
	}
	if r.IntervalMinutes < minIntervalMinutes {
		return fmt.Sprintf("interval_minutes must be at least %d.", minIntervalMinutes)
	}
	// Site.Allows reads a URL with no scheme as https, but a recipe is loaded exactly as written.
	if u, err := url.Parse(r.Recipe.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "recipe.url must be an absolute http(s) URL."
	}
	if !site.Allows(r.Recipe.URL) {
		return fmt.Sprintf("recipe.url must be on %s.", site.Domain)
	}
	return ""
}
