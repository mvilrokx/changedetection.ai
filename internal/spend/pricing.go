// Package spend prices Claude responses, records what they cost in the append-only spend ledger, and keeps
// model calls inside the monthly budget. The explorer and the judge both go through it, so every call is priced and
// gated the same way.
package spend

import (
	"github.com/anthropics/anthropic-sdk-go/v2"
)

// price is in dollars per million tokens. A cache write is the 5-minute kind, which top-level cache_control uses.
type price struct {
	input, cacheWrite, cacheRead, output float64
}

// million is the number of tokens a price is for.
const million = 1e6

const haiku = "claude-haiku-5-5"

// prices lists every model that can appear in usage.iterations. Known as of 2026-11.
//
//nolint:mnd // A price table: each number is a published rate, named by its model and field.
var prices = map[string]price{
	"claude-opus-5-5": {input: 4, cacheWrite: 5, cacheRead: 0.20, output: 20},
	// The judge. These are the rates for prompts up to 100K tokens, and the judge never sends more. It uses no cache,
	// so its cache rates are set to the input rate: an unexpected cache write or read then errs high.
	haiku: {input: 0.10, cacheWrite: 0.10, cacheRead: 0.10, output: 0.50},
	// Possible refusal fallbacks. Fable 5.1 is also the most expensive model, so an unknown model is priced at its
	// rates and the budget errs high.
	"claude-opus-5":    {input: 5, cacheWrite: 6.25, cacheRead: 0.50, output: 25},
	"claude-opus-4-8":  {input: 5, cacheWrite: 6.25, cacheRead: 0.50, output: 25},
	"claude-fable-5-1": {input: 10, cacheWrite: 12.50, cacheRead: 0.25, output: 50},
}

// Attempt is one try at sampling a response, and what it cost.
type Attempt struct {
	Model            string
	InputTokens      int64
	CacheWriteTokens int64
	CacheReadTokens  int64
	OutputTokens     int64
	CostUSD          float64
}

// Attempts prices each [Attempt] of a response. With a refusal fallback, the top-level usage covers only the iteration
// that produced the message. The fallback model may cost more, so each entry of usage.iterations is priced at its
// own model.
func Attempts(m anthropic.BetaMessage) []Attempt {
	u := m.Usage
	// Without iterations the response had a single try, which the top-level usage describes.
	if len(u.Iterations) == 0 {
		return []Attempt{newAttempt(m.Model, u.InputTokens, u.CacheCreationInputTokens,
			u.CacheReadInputTokens, u.OutputTokens)}
	}
	var out []Attempt
	for _, it := range u.Iterations {
		// The API leaves model empty on an ordinary iteration. The response's model is then the right price, or, when
		// a fallback followed, the fallback's price, which errs high.
		model := it.Model
		if model == "" {
			model = m.Model
		}
		out = append(out, newAttempt(model, it.InputTokens, it.CacheCreationInputTokens,
			it.CacheReadInputTokens, it.OutputTokens))
	}
	return out
}

// newAttempt prices an [Attempt] at model's rates, or at the highest rates for a model with no price, which Record
// logs.
func newAttempt(model string, input, cacheWrite, cacheRead, output int64) Attempt {
	p, ok := prices[model]
	if !ok {
		p = highestPrice()
	}
	return Attempt{
		Model:            model,
		InputTokens:      input,
		CacheWriteTokens: cacheWrite,
		CacheReadTokens:  cacheRead,
		OutputTokens:     output,
		CostUSD: (float64(input)*p.input + float64(cacheWrite)*p.cacheWrite + float64(cacheRead)*p.cacheRead +
			float64(output)*p.output) / million,
	}
}

func highestPrice() price {
	var h price
	for _, p := range prices {
		h.input = max(h.input, p.input)
		h.cacheWrite = max(h.cacheWrite, p.cacheWrite)
		h.cacheRead = max(h.cacheRead, p.cacheRead)
		h.output = max(h.output, p.output)
	}
	return h
}
