// Command fakeclaude stands in for the Claude API and for a notification webhook in the end-to-end test. With it, the
// test never calls the real API. Each reply is worked out from its request alone, so every run gets the same ones.
//
// It serves these routes:
//   - POST /v1/messages: the explorer (claude-opus-5-5) and the judge (claude-haiku-5-5).
//   - POST /notify: records a notification's body.
//   - GET /notifications: the recorded bodies, as a JSON array of strings.
//   - DELETE /notifications: forgets them.
//   - GET /health.
//
// It is only built into the e2e stack's own image, never into a shipped one.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	explorerModel = "claude-opus-5-5"
	judgeModel    = "claude-haiku-5-5"

	condition       = "the product is in stock"
	recipeJS        = "document.querySelector('#stock').innerText"
	intervalMinutes = 60

	// exploreTurnDelay holds each explorer reply back. Without it the exploration can end before the monitor page has
	// loaded, and the test couldn't watch the feed fill in.
	exploreTurnDelay = time.Second

	// Bounds only how long a client may take to send its request headers. Responses stay unbounded, because the
	// explorer's are held back on purpose.
	readHeaderTimeout = 10 * time.Second
)

// The Messages API's type field, and values of it and of stop_reason.
const (
	fieldType   = "type"
	typeMessage = "message"
	typeText    = "text"
	typeToolUse = "tool_use"
	stopEndTurn = "end_turn"
	stopToolUse = "tool_use"
)

// request is the part of a Messages API request that the replies depend on.
type request struct {
	Model        string    `json:"model"`
	Messages     []message `json:"messages"`
	OutputConfig struct {
		Format struct {
			Schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schema"`
		} `json:"format"`
	} `json:"output_config"`
}

type message struct {
	Role    string  `json:"role"`
	Content []block `json:"content"`
}

// block is any content block. Each type uses some of the fields.
type block struct {
	Type      string  `json:"type"`
	Text      string  `json:"text"`
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	ToolUseID string  `json:"tool_use_id"`
	IsError   bool    `json:"is_error"`
	Content   []block `json:"content"`
}

// respond returns the reply to req as a Messages API response, whose id ends in n.
func respond(req request, n int64) (map[string]any, error) {
	switch req.Model {
	case explorerModel:
		blocks, stop, err := exploreReply(req)
		if err != nil {
			return nil, err
		}
		return reply(req.Model, n, blocks, stop), nil
	case judgeModel:
		text, err := judgeReply(req)
		if err != nil {
			return nil, err
		}
		return reply(req.Model, n, []map[string]any{{fieldType: typeText, "text": text}}, stopEndTurn), nil
	}
	return nil, fmt.Errorf("no script for model %q", req.Model)
}

// reply is a response with one iteration, which usage.iterations lists as the explorer's pricing expects.
func reply(model string, n int64, content []map[string]any, stop string) map[string]any {
	const input, output = 1000, 100
	return map[string]any{
		"id": fmt.Sprintf("msg_fake_%d", n), fieldType: typeMessage, "role": "assistant", "model": model,
		"content": content, "stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":                input,
			"output_tokens":               output,
			"cache_creation_input_tokens": 0,
			"cache_read_input_tokens":     0,
			"iterations": []map[string]any{{
				fieldType: typeMessage, "model": model, "input_tokens": input, "output_tokens": output,
				"cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
			}},
		},
	}
}

var startAt = regexp.MustCompile(`(?m)^Start at: (\S+)$`)

// exploreReply scripts the explorer's next turn from the conversation so far. The script opens the start URL, reads the
// page's text, reports what it says, then stops. A failed tool, or anything else unexpected, ends the turn, which fails
// the exploration after the explorer's one reminder.
func exploreReply(req request) ([]map[string]any, string, error) {
	if len(req.Messages) == 0 || len(req.Messages[0].Content) == 0 {
		return nil, "", errors.New("the exploration has no task")
	}
	m := startAt.FindStringSubmatch(req.Messages[0].Content[0].Text)
	if m == nil {
		return nil, "", errors.New(`the task has no "Start at:" line`)
	}
	start := m[1]
	// One tool call per turn, so the turn number keeps the IDs unique.
	id := fmt.Sprintf("toolu_fake_%d", len(req.Messages)/2+1)
	if len(req.Messages) == 1 {
		return []map[string]any{memberUse(id, "navigate", map[string]any{"url": start})}, stopToolUse, nil
	}

	result, ok := toolResult(req.Messages[len(req.Messages)-1])
	if !ok {
		return endTurn("There is nothing more to do."), stopEndTurn, nil
	}
	if result.IsError {
		return endTurn("The last tool failed: " + text(result.Content)), stopEndTurn, nil
	}
	switch toolName(req.Messages, result.ToolUseID) {
	case "navigate":
		return []map[string]any{memberUse(id, "get_page_text", map[string]any{})}, stopToolUse, nil
	case "get_page_text":
		answer, met := stockAnswer(text(result.Content))
		report := map[string]any{
			"outcome": "answered", "answer": answer, "condition": condition, "condition_met": met,
			"recipe":           map[string]any{"url": start, "extract_js": recipeJS},
			"interval_minutes": intervalMinutes, "interval_reason": "The end-to-end test checks it with Check now.",
		}
		return []map[string]any{
			{fieldType: typeToolUse, "id": id, "name": "report_result", "input": report},
		}, stopToolUse, nil
	}
	return endTurn("The report is done."), stopEndTurn, nil
}

func memberUse(id, name string, input map[string]any) map[string]any {
	return map[string]any{fieldType: typeToolUse, "id": id, "name": name, "toolset_name": "browser", "input": input}
}

func endTurn(text string) []map[string]any {
	return []map[string]any{{fieldType: typeText, "text": text}}
}

func toolResult(m message) (block, bool) {
	for _, b := range m.Content {
		if b.Type == "tool_result" {
			return b, true
		}
	}
	return block{}, false
}

// toolName finds the name of the tool call that id answers.
func toolName(messages []message, id string) string {
	for _, m := range messages {
		for _, b := range m.Content {
			if b.Type == typeToolUse && b.ID == id {
				return b.Name
			}
		}
	}
	return ""
}

func text(blocks []block) string {
	var parts []string
	for _, b := range blocks {
		if b.Type == typeText {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// stockAnswer is the scripted answer to "is it in stock?" from a page's text, and whether it is in stock.
func stockAnswer(pageText string) (string, bool) {
	switch {
	case strings.Contains(pageText, "In stock"):
		return `Yes. The page says "In stock".`, true
	case strings.Contains(pageText, "Sold out"):
		return `No. The page says "Sold out".`, false
	}
	return "No. The page doesn't say it is in stock.", false
}

var pageData = regexp.MustCompile(`(?s)<page_data name="[^"]*">\n(.*?)\n</page_data>`)

// judgeReply answers the judge from the page data in its request. The last block is the text being judged. When there
// are two blocks, the first is the earlier answer it is compared with. The reply holds exactly the properties the
// request's output schema asks for.
func judgeReply(req request) (string, error) {
	if len(req.Messages) == 0 {
		return "", errors.New("the judge request has no messages")
	}
	blocks := pageData.FindAllStringSubmatch(text(req.Messages[len(req.Messages)-1].Content), -1)
	if len(blocks) == 0 {
		return "", errors.New("the judge request has no page data")
	}
	answer, met := stockAnswer(blocks[len(blocks)-1][1])
	_, wasMet := stockAnswer(blocks[0][1])
	values := map[string]any{
		"condition_met": met, "answer": answer, "answer_changed": met != wasMet, "message": answer,
		"extract_answers_question": true, "answers_differ": met != wasMet,
	}
	out := map[string]any{}
	for name := range req.OutputConfig.Format.Schema.Properties {
		v, ok := values[name]
		if !ok {
			return "", fmt.Errorf("no scripted value for the output property %q", name)
		}
		out[name] = v
	}
	data, err := json.Marshal(out)
	return string(data), err
}

// sink records the notifications the app sends to POST /notify.
type sink struct {
	mu     sync.Mutex
	bodies []string
}

func main() {
	var replies atomic.Int64
	var notes sink
	mux := http.NewServeMux()

	mux.HandleFunc("POST /v1/messages", func(w http.ResponseWriter, r *http.Request) {
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			apiError(w, fmt.Errorf("read the request: %w", err))
			return
		}
		resp, err := respond(req, replies.Add(1))
		if err != nil {
			apiError(w, err)
			return
		}
		if req.Model == explorerModel {
			time.Sleep(exploreTurnDelay)
		}
		log.Printf("%s: %d messages in, stop_reason %s", req.Model, len(req.Messages), resp["stop_reason"])
		writeJSON(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /notify", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		log.Printf("notification: %s", body)
		notes.mu.Lock()
		notes.bodies = append(notes.bodies, string(body))
		notes.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /notifications", func(w http.ResponseWriter, _ *http.Request) {
		notes.mu.Lock()
		defer notes.mu.Unlock()
		writeJSON(w, http.StatusOK, append([]string{}, notes.bodies...))
	})
	mux.HandleFunc("DELETE /notifications", func(w http.ResponseWriter, _ *http.Request) {
		notes.mu.Lock()
		notes.bodies = nil
		notes.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, "ok\n"); err != nil {
			log.Printf("write the response: %v", err)
		}
	})

	srv := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: readHeaderTimeout}
	log.Print("fakeclaude: listening on :8080")
	log.Fatal(srv.ListenAndServe())
}

// apiError answers 400 in the API's error shape. The SDK doesn't retry a 400. So a request the script can't answer
// fails the exploration or the check at once, with this message.
func apiError(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	writeJSON(w, http.StatusBadRequest, map[string]any{
		fieldType: "error",
		"error":   map[string]any{fieldType: "invalid_request_error", "message": "fakeclaude: " + err.Error()},
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write the response: %v", err)
	}
}
