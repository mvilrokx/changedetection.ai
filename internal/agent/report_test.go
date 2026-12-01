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
		{"complete", Report{Recipe: recipe, IntervalMinutes: 5}, ""},
		{"blocked needs no recipe", Report{Blocked: true}, ""},
		{"no recipe", Report{IntervalMinutes: 60}, "recipe is required"},
		{"interval below 5", Report{Recipe: recipe, IntervalMinutes: 4}, "interval_minutes must be at least 5"},
		{"recipe off the site", Report{Recipe: &Recipe{URL: "https://evil.example/x", ExtractJS: "1"}, IntervalMinutes: 60},
			"recipe.url must be on shop.example"},
		{"recipe without a scheme", Report{Recipe: &Recipe{URL: "shop.example/x", ExtractJS: "1"}, IntervalMinutes: 60},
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

func TestExtractString(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
		empty bool
	}{
		{"a string as it is", "  sold out ", "  sold out ", false},
		{"a number as JSON", float64(42), "42", false},
		{"an object as JSON", map[string]any{"available": false}, `{"available":false}`, false},
		{"null is empty", nil, "", true},
		{"blank is empty", " \n", " \n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, empty := extractString(tt.value)
			if got != tt.want || empty != tt.empty {
				t.Errorf("extractString(%#v) = %q, %v; want %q, %v", tt.value, got, empty, tt.want, tt.empty)
			}
		})
	}
}
