package agent

import (
	"strings"
	"testing"

	"changedetection/internal/policy"
)

func TestCheckReport(t *testing.T) {
	site := policy.Site{Domain: "shop.example"}
	recipe := &Recipe{URL: "https://www.shop.example/products/x.json", ExtractJS: "document.body.innerText"}
	tests := []struct {
		name   string
		report Report
		want   string // a substring of the rejection; empty means accepted
	}{
		{"complete", Report{Outcome: OutcomeAnswered, Recipe: recipe, IntervalMinutes: 5}, ""},
		{"blocked needs no recipe", Report{Outcome: OutcomeBlocked}, ""},
		{"needs_login needs no recipe", Report{Outcome: OutcomeNeedsLogin}, ""},
		{"not_found needs no recipe", Report{Outcome: OutcomeNotFound}, ""},
		// The recipe and interval of a failed exploration are never used, so they aren't checked.
		{"not_found with a bad recipe", Report{Outcome: OutcomeNotFound,
			Recipe: &Recipe{URL: "https://evil.example/x", ExtractJS: "1"}}, ""},
		{"answered without a recipe", Report{Outcome: OutcomeAnswered, IntervalMinutes: 60},
			`outcome "answered" needs a recipe`},
		{"unknown outcome", Report{Outcome: "maybe", Recipe: recipe, IntervalMinutes: 60},
			`outcome must be one of "answered", "blocked", "needs_login" or "not_found"`},
		{"interval below 5", Report{Outcome: OutcomeAnswered, Recipe: recipe, IntervalMinutes: 4},
			"interval_minutes must be at least 5"},
		{"recipe off the site", Report{Outcome: OutcomeAnswered,
			Recipe: &Recipe{URL: "https://evil.example/x", ExtractJS: "1"}, IntervalMinutes: 60},
			"recipe.url must be on shop.example"},
		{"recipe without a scheme", Report{Outcome: OutcomeAnswered,
			Recipe: &Recipe{URL: "shop.example/x", ExtractJS: "1"}, IntervalMinutes: 60},
			"recipe.url must be an absolute http(s) URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkReport(site, tt.report)
			if tt.want == "" && got != "" {
				t.Errorf("checkReport rejected it: %q", got)
			}
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Errorf("checkReport = %q, want a rejection containing %q", got, tt.want)
			}
		})
	}
}
