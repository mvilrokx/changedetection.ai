package agent

import (
	"fmt"
	"net/url"

	"changedetection/internal/policy"
)

const (
	minIntervalMinutes = 5
	maxExtractChars    = 2000
)

// Report is the input of report_result.
type Report struct {
	Answer          string  `json:"answer"`
	Condition       string  `json:"condition"`
	ConditionMet    bool    `json:"condition_met"`
	Recipe          *Recipe `json:"recipe"`
	IntervalMinutes int     `json:"interval_minutes"`
	IntervalReason  string  `json:"interval_reason"`
	Blocked         bool    `json:"blocked"`
}

// Recipe answers the question again without a model: load URL, then evaluate ExtractJS for a short string.
type Recipe struct {
	URL       string `json:"url"`
	ExtractJS string `json:"extract_js"`
}

// Outcome is an accepted report_result. Extract is what the app got by running the recipe itself; it is empty for a
// blocked report.
type Outcome struct {
	Report  Report
	Extract string
}

// checkReport returns why a report must be rejected, or "" if the app can go on to run its recipe. The schema is
// strict but can't express the range and site rules, so they are checked here.
func checkReport(site policy.Site, r Report) string {
	if r.Blocked {
		return ""
	}
	if r.Recipe == nil {
		return "recipe is required unless blocked is true."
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
