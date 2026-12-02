package spend

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

func message(t *testing.T, raw string) anthropic.BetaMessage {
	t.Helper()
	var m anthropic.BetaMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal message: %v", err)
	}
	return m
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestAttemptsPricesEachIterationAtItsOwnModel(t *testing.T) {
	m := message(t, `{"model": "claude-other", "usage": {
		"input_tokens": 1, "output_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
		"iterations": [
			{"type": "message", "model": "claude-opus-5-5", "input_tokens": 1000000, "cache_creation_input_tokens": 1000000,
				"cache_read_input_tokens": 1000000, "output_tokens": 1000000},
			{"type": "fallback_message", "model": "claude-other", "input_tokens": 2000000, "cache_creation_input_tokens": 0,
				"cache_read_input_tokens": 0, "output_tokens": 0}
		]}}`)

	got := Attempts(m)
	if len(got) != 2 {
		t.Fatalf("attempts = %+v, want 2", got)
	}
	// $4 input + $5 cache write + $0.20 cache read + $20 output.
	if got[0].Model != "claude-opus-5-5" || !near(got[0].CostUSD, 29.20) {
		t.Errorf("attempt 1 = %+v, want claude-opus-5-5 at $29.20", got[0])
	}
	// An unknown model is priced at the highest input rate in the table, Fable 5.1's $10, so the budget errs high.
	if got[1].Model != "claude-other" || !near(got[1].CostUSD, 20) {
		t.Errorf("attempt 2 = %+v, want claude-other at $20", got[1])
	}
}

func TestAttemptsPricesAnOpus5FallbackAtItsOwnRate(t *testing.T) {
	m := message(t, `{"model": "claude-opus-5", "usage": {
		"input_tokens": 1, "output_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
		"iterations": [
			{"type": "fallback_message", "model": "claude-opus-5", "input_tokens": 1000000, "cache_creation_input_tokens": 1000000,
				"cache_read_input_tokens": 1000000, "output_tokens": 1000000}
		]}}`)

	got := Attempts(m)
	// $5 input + $6.25 cache write + $0.50 cache read + $25 output.
	if len(got) != 1 || !near(got[0].CostUSD, 36.75) {
		t.Errorf("attempts = %+v, want one claude-opus-5 attempt at $36.75", got)
	}
}

func TestAttemptsFallsBackToTopLevelUsageWithoutIterations(t *testing.T) {
	m := message(t, `{"model": "claude-opus-5-5", "usage": {
		"input_tokens": 1000, "output_tokens": 500, "cache_creation_input_tokens": 2000, "cache_read_input_tokens": 3000}}`)

	got := Attempts(m)
	want := Attempt{
		Model: "claude-opus-5-5", InputTokens: 1000, CacheWriteTokens: 2000, CacheReadTokens: 3000,
		OutputTokens: 500, CostUSD: (1000*4 + 2000*5 + 3000*0.20 + 500*20) / 1e6,
	}
	if len(got) != 1 || got[0].Model != want.Model || got[0].InputTokens != want.InputTokens ||
		got[0].CacheWriteTokens != want.CacheWriteTokens || got[0].CacheReadTokens != want.CacheReadTokens ||
		got[0].OutputTokens != want.OutputTokens || !near(got[0].CostUSD, want.CostUSD) {
		t.Errorf("attempts = %+v, want [%+v]", got, want)
	}
}

// The live API leaves model empty on an ordinary iteration, so it is the response's own model.
func TestAttemptsPricesAnIterationWithoutModelAtTheResponseModel(t *testing.T) {
	m := message(t, `{"model": "claude-opus-5-5", "usage": {
		"input_tokens": 1, "output_tokens": 1, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
		"iterations": [
			{"type": "message", "model": "", "input_tokens": 1000000, "cache_creation_input_tokens": 0,
				"cache_read_input_tokens": 0, "output_tokens": 0}
		]}}`)

	got := Attempts(m)
	if len(got) != 1 || got[0].Model != "claude-opus-5-5" || !near(got[0].CostUSD, 4) {
		t.Errorf("attempts = %+v, want one claude-opus-5-5 attempt at $4", got)
	}
}

func TestAttemptsPricesHaiku55AtItsOwnRate(t *testing.T) {
	m := message(t, `{"model": "claude-haiku-5-5", "usage": {
		"input_tokens": 1000000, "output_tokens": 1000000, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}`)

	got := Attempts(m)
	// $0.10 input + $0.50 output.
	if len(got) != 1 || got[0].Model != "claude-haiku-5-5" || !near(got[0].CostUSD, 0.60) {
		t.Errorf("attempts = %+v, want one claude-haiku-5-5 attempt at $0.60", got)
	}
}
