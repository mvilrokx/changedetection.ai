package agent

import (
	"encoding/json"
	"fmt"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// The budget gate needs a request's input size before the request is sent. Counting it exactly would take a call per
// turn. Instead, the estimate assumes about 3 bytes a token, which errs high for English text and JSON.

// bytesPerToken is the estimate's ratio of a request's JSON bytes to its tokens.
const bytesPerToken = 3

// toolsetTokens covers the tool definitions in the first request, which the prompt's length doesn't show.
const toolsetTokens = 8000

// maxImageTokens is the most one image can cost (2,576 px on the long edge). An image's base64 data says nothing
// about its tokens. A screenshot's PNG is often hundreds of kilobytes. At 3 bytes a token, that would count as 100K
// tokens or more, but a 1280×720 image costs about 1,200.
const maxImageTokens = 4784

func firstInputTokens(req ExploreRequest) int64 {
	system, task := prompts(req)
	return int64(len(system)+len(task))/bytesPerToken + toolsetTokens
}

// nextInputTokens estimates the next request's input: all the input the last response read, plus the messages
// added since.
func nextInputTokens(last anthropic.BetaUsage, added []anthropic.BetaMessageParam) (int64, error) {
	tokens := last.InputTokens + last.CacheCreationInputTokens + last.CacheReadInputTokens
	for _, m := range added {
		data, err := json.Marshal(m)
		if err != nil {
			return 0, fmt.Errorf("agent: estimate the next request's input: %w", err)
		}
		imageBytes, imageTokens := images(m)
		tokens += int64(len(data)-imageBytes)/bytesPerToken + imageTokens
	}
	return tokens, nil
}

// images returns the bytes of m's base64 image data, and the most tokens those images can cost.
func images(m anthropic.BetaMessageParam) (int, int64) {
	// Images reach the model only in tool results, which only user messages carry.
	if m.OfUser == nil {
		return 0, 0
	}
	var size int
	var tokens int64
	for _, b := range m.OfUser.Content {
		if r := b.OfToolResult; r != nil {
			for _, c := range r.Content {
				if img := c.OfImage; img != nil {
					size += len(img.Source.OfBase64.Data)
					tokens += maxImageTokens
				}
			}
		}
	}
	return size, tokens
}
