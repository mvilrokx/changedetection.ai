package agent

import (
	"encoding/json"
	"fmt"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// The budget gate needs a request's input size before the request is sent. Counting it exactly would take a call per
// turn, so it is estimated at about 3 bytes a token, which errs high for English text and JSON.

// toolsetTokens covers the tool definitions in the first request, which the prompt's length doesn't show.
const toolsetTokens = 8000

// maxImageTokens is the most one image can cost (2,576 px on the long edge). An image's base64 data says nothing
// about its tokens: a screenshot's PNG is often hundreds of kilobytes, which at 3 bytes a token would count as 100K
// tokens or more, against about 1,200 for a 1280×720 image.
const maxImageTokens = 4784

func firstInputTokens(req ExploreRequest) int64 {
	system, task := prompts(req)
	return int64(len(system)+len(task))/3 + toolsetTokens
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
		size := len(data)
		// Images reach the model only in tool results, which only user messages carry.
		if u := m.OfUser; u != nil {
			for _, b := range u.Content {
				if r := b.OfToolResult; r != nil {
					for _, c := range r.Content {
						if img := c.OfImage; img != nil {
							size -= len(img.Source.OfBase64.Data)
							tokens += maxImageTokens
						}
					}
				}
			}
		}
		tokens += int64(size) / 3
	}
	return tokens, nil
}
