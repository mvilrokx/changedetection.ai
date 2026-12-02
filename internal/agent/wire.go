// Package agent runs the exploration loop: Claude drives the sandboxed browser through the browser toolset and
// finishes with report_result.
package agent

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

const (
	toolsetName = "browser"
	tabID       = "tab-1"
	// skipText is the exact result of every call after the first failure in a turn.
	skipText      = "Not executed: an earlier action in this turn failed."
	maxStateField = 4096
)

// browserState is the state block that ends every successful member result. There is only ever one tab.
func browserState(title, url string) anthropic.BetaBrowserStateBlockParam {
	return anthropic.BetaBrowserStateBlockParam{
		Tabs: []anthropic.BetaBrowserStateTabEntryParam{{
			TabID:  tabID,
			Title:  stateField(title),
			URL:    stateField(url),
			Active: anthropic.Bool(true),
		}},
	}
}

// stateField makes page-controlled text safe for the state block, which the server renders into the model's view.
func stateField(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxStateField {
		s = string(r[:maxStateField])
	}
	return s
}

func textContent(text string) anthropic.BetaToolResultBlockParamContentUnion {
	return anthropic.BetaToolResultBlockParamContentUnion{OfText: &anthropic.BetaTextBlockParam{Text: text}}
}

func pngContent(png []byte) anthropic.BetaToolResultBlockParamContentUnion {
	return anthropic.BetaToolResultBlockParamContentUnion{OfImage: &anthropic.BetaImageBlockParam{
		Source: anthropic.BetaImageBlockParamSourceUnion{OfBase64: &anthropic.BetaBase64ImageSourceParam{
			Data:      base64.StdEncoding.EncodeToString(png),
			MediaType: anthropic.BetaBase64ImageSourceMediaTypeImagePNG,
		}},
	}}
}

// memberSuccess is the result of a member call that worked.
func memberSuccess(toolUseID string, content []anthropic.BetaToolResultBlockParamContentUnion,
	state anthropic.BetaBrowserStateBlockParam,
) anthropic.BetaToolResultBlockParam {
	return anthropic.BetaToolResultBlockParam{
		ToolUseID:   toolUseID,
		ToolsetName: anthropic.String(toolsetName),
		Content:     append(content, anthropic.BetaToolResultBlockParamContentUnion{OfBrowserState: &state}),
	}
}

// memberError is the result of a member call that failed or was skipped. It carries no browser_state.
func memberError(toolUseID, text string) anthropic.BetaToolResultBlockParam {
	r := toolError(toolUseID, text)
	r.ToolsetName = anthropic.String(toolsetName)
	return r
}

// toolError is an error result for a call that isn't a toolset member. The API rejects toolset_name on those.
func toolError(toolUseID, text string) anthropic.BetaToolResultBlockParam {
	return anthropic.BetaToolResultBlockParam{
		ToolUseID: toolUseID,
		IsError:   anthropic.Bool(true),
		Content:   []anthropic.BetaToolResultBlockParamContentUnion{textContent(withoutLocalPaths(text))},
	}
}

// localPath matches an absolute path under the roots where this app's files live, but not a URL's path. A URL's path
// follows a letter, digit, dot or slash.
var localPath = regexp.MustCompile(`(^|[^\w./])/(?:tmp|data|src|home|root|go)(?:/[^\s"'()<>\[\]{},;:]*|\b)`)

// withoutLocalPaths keeps the app's file layout out of what the model sees, since errors from Go and chromedp name
// the files they touched.
func withoutLocalPaths(text string) string {
	return localPath.ReplaceAllString(text, "${1}<path>")
}
