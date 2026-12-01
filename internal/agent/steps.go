package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// maxStepChars keeps a step to one line of the live feed.
const maxStepChars = 200

// StepSink records an exploration's steps for its live feed: one short line per tool call. *StepLog is the real one.
type StepSink interface {
	Step(ctx context.Context, checkID int64, text string) error
}

// StepLog records steps in the store's steps table.
type StepLog struct {
	store *store.Store
	now   func() time.Time
}

func NewStepLog(s *store.Store, now func() time.Time) *StepLog {
	return &StepLog{store: s, now: now}
}

func (l *StepLog) Step(ctx context.Context, checkID int64, text string) error {
	_, err := l.store.Q().InsertStep(ctx, db.InsertStepParams{
		CheckID: checkID,
		At:      l.now().UTC().Format(time.RFC3339),
		Text:    text,
	})
	if err != nil {
		return fmt.Errorf("agent: record a step of check %d: %w", checkID, err)
	}
	return nil
}

// stepText says in a few words what a tool call does, for the live feed.
func stepText(c toolCall) string {
	// Only what the text needs. A malformed input reaches the model as the call's error, so here it only means the
	// text has less to say.
	var in struct {
		URL    string `json:"url"`
		Query  string `json:"query"`
		Target struct {
			Type string  `json:"type"`
			Ref  string  `json:"ref"`
			X    float64 `json:"x"`
			Y    float64 `json:"y"`
		} `json:"target"`
		ScrollDirection string          `json:"scroll_direction"`
		Duration        float64         `json:"duration"`
		Outcome         Outcome         `json:"outcome"`
		Recipe          json.RawMessage `json:"recipe"`
	}
	_ = json.Unmarshal(c.Input, &in)

	if c.ToolsetName != toolsetName {
		if c.Name != reportToolName {
			return oneLine("Called " + c.Name)
		}
		switch in.Outcome {
		case OutcomeAnswered:
			if len(in.Recipe) == 0 || string(in.Recipe) == "null" {
				return "Reported an answer without a recipe"
			}
			return "Testing the recipe"
		case OutcomeBlocked:
			return "Reported a bot check that didn't clear"
		case OutcomeNeedsLogin:
			return "Reported that the answer needs a login"
		case OutcomeNotFound:
			return "Reported that the page doesn't have the answer"
		}
		return "Reported a result"
	}

	switch c.Name {
	case "navigate":
		switch in.URL {
		case "back":
			return "Went back"
		case "forward":
			return "Went forward"
		case "reload":
			return "Reloaded the page"
		}
		return oneLine("Opened " + in.URL)
	case "read_page":
		return "Read the page"
	case "find":
		return oneLine(fmt.Sprintf("Looked for %q", in.Query))
	case "get_page_text":
		return "Read the page's text"
	case "screenshot":
		return "Took a screenshot"
	case "scroll":
		return oneLine("Scrolled " + in.ScrollDirection)
	case "left_click":
		if in.Target.Type == "coordinate" {
			return fmt.Sprintf("Clicked at %s, %s", number(in.Target.X), number(in.Target.Y))
		}
		return oneLine("Clicked " + in.Target.Ref)
	case "form_input":
		return oneLine("Filled in " + in.Target.Ref)
	case "wait":
		return fmt.Sprintf("Waited %s s", number(in.Duration))
	case "javascript_exec":
		return "Ran a script"
	}
	return oneLine("Used " + c.Name)
}

func number(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// oneLine strips control characters and line separators from text the model chose, and cuts it to maxStepChars.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxStepChars {
		s = string(r[:maxStepChars-1]) + "…"
	}
	return s
}
