package agent

import (
	"strings"
	"testing"

	"changedetection/internal/policy"
)

func TestCheckReport(t *testing.T) {
	site := policy.Site{Domain: "shop.example"}
	recipe := &reportRecipe{URL: "https://www.shop.example/products/x.json", ExtractJS: "document.body.innerText"}
	tests := []struct {
		name   string
		report report
		want   string // a substring of the rejection; empty means accepted
	}{
		{"complete", report{Outcome: OutcomeAnswered, Recipe: recipe, IntervalMinutes: 5}, ""},
		{"blocked needs no recipe", report{Outcome: OutcomeBlocked}, ""},
		{"needs_login needs no recipe", report{Outcome: OutcomeNeedsLogin}, ""},
		{"not_found needs no recipe", report{Outcome: OutcomeNotFound}, ""},
		// The recipe and interval of a failed exploration are never used, so they aren't checked.
		{"not_found with a bad recipe", report{
			Outcome: OutcomeNotFound,
			Recipe:  &reportRecipe{URL: "https://evil.example/x", ExtractJS: "1"},
		}, ""},
		{
			"answered without a recipe",
			report{Outcome: OutcomeAnswered, IntervalMinutes: 60},
			`outcome "answered" needs a recipe`,
		},
		{
			"unknown outcome",
			report{Outcome: "maybe", Recipe: recipe, IntervalMinutes: 60},
			`outcome must be one of "answered", "blocked", "needs_login" or "not_found"`,
		},
		{
			"interval below 5",
			report{Outcome: OutcomeAnswered, Recipe: recipe, IntervalMinutes: 4},
			"interval_minutes must be at least 5",
		},
		{
			"recipe off the site",
			report{
				Outcome: OutcomeAnswered,
				Recipe:  &reportRecipe{URL: "https://evil.example/x", ExtractJS: "1"}, IntervalMinutes: 60,
			},
			"recipe.url must be on shop.example",
		},
		{
			"recipe without a scheme",
			report{
				Outcome: OutcomeAnswered,
				Recipe:  &reportRecipe{URL: "shop.example/x", ExtractJS: "1"}, IntervalMinutes: 60,
			},
			"recipe.url must be an absolute http(s) URL",
		},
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
