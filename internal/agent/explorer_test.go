package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/policy"
	"changedetection/internal/spend"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// fakeClaude serves scripted Messages API responses in order and records every request.
type fakeClaude struct {
	t         *testing.T
	responses []string

	mu       sync.Mutex
	requests []recordedRequest
}

type recordedRequest struct {
	beta string
	body map[string]any
}

func (f *fakeClaude) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		f.t.Errorf("fake Claude: unexpected request %s %s", r.Method, r.URL)
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("fake Claude: read request: %v", err)
		return
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		f.t.Errorf("fake Claude: decode request: %v", err)
		return
	}
	f.mu.Lock()
	n := len(f.requests)
	f.requests = append(f.requests, recordedRequest{beta: r.Header.Get("anthropic-beta"), body: body})
	f.mu.Unlock()
	if n >= len(f.responses) {
		f.t.Errorf("fake Claude: request %d has no scripted response", n+1)
		// A 400, because the SDK retries a 5xx.
		http.Error(w, "no scripted response", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, f.responses[n])
}

func (f *fakeClaude) received() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// reply is a scripted response. Left unset, it stops for tool use after one Opus 5.5 iteration of 1,000 input and
// 100 output tokens.
type reply struct {
	stop        string
	blocks      []map[string]any
	attempts    []map[string]any // usage.iterations
	stopDetails map[string]any
}

func attempt(model string, input, output int) map[string]any {
	return map[string]any{
		"type": "message", "model": model, "input_tokens": input, "output_tokens": output,
		"cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
	}
}

func (r reply) json(t *testing.T, n int) string {
	t.Helper()
	if r.stop == "" {
		r.stop = "tool_use"
	}
	if r.blocks == nil {
		r.blocks = []map[string]any{}
	}
	if r.attempts == nil {
		r.attempts = []map[string]any{attempt("claude-opus-5-5", 1000, 100)}
	}
	// The top-level usage covers only the last iteration.
	last := r.attempts[len(r.attempts)-1]
	usage := maps.Clone(last)
	delete(usage, "type")
	delete(usage, "model")
	usage["iterations"] = r.attempts
	msg := map[string]any{
		"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": last["model"],
		"content": r.blocks, "stop_reason": r.stop, "stop_sequence": nil, "usage": usage,
	}
	if r.stopDetails != nil {
		msg["stop_details"] = r.stopDetails
	}
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatalf("marshal scripted response: %v", err)
	}
	return string(data)
}

// turn is a scripted response with one tool_use block.
func turn(t *testing.T, n int, block map[string]any) string {
	t.Helper()
	return reply{blocks: []map[string]any{block}}.json(t, n)
}

func uses(blocks ...map[string]any) reply { return reply{blocks: blocks} }

func memberUse(n int, name string, input any) map[string]any {
	return map[string]any{
		"type": "tool_use", "id": fmt.Sprintf("toolu_%d", n), "name": name, "toolset_name": "browser", "input": input,
	}
}

func reportUse(n int, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_%d", n), "name": "report_result", "input": input}
}

const testRecipeJS = `JSON.parse(document.body.innerText).available ? "in stock" : "sold out"`

// answered is a complete report_result input with outcome answered. Each call returns a new map to change.
func answered() map[string]any {
	return map[string]any{
		"outcome":       "answered",
		"answer":        "No. The switch is sold out.",
		"condition":     "The switch can be bought",
		"condition_met": false,
		"recipe": map[string]any{
			"url":        "https://shop.example/products/switch.js",
			"extract_js": testRecipeJS,
		},
		"interval_minutes": 60,
		"interval_reason":  "Stock changes a few times a day at most.",
	}
}

// threeTurns navigates, reads the page and reports an answer.
func threeTurns() []reply {
	return []reply{
		uses(memberUse(1, "navigate", map[string]any{"url": "https://shop.example/"})),
		uses(memberUse(2, "read_page", map[string]any{})),
		uses(reportUse(3, answered())),
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// The explorer's interfaces are what the spend package and StepLog provide.
var (
	_ Gate     = (*spend.Gate)(nil)
	_ Ledger   = (*spend.Ledger)(nil)
	_ StepSink = (*StepLog)(nil)
)

// fakeGate records each Allow call and how many requests the fake Claude had received by then. It refuses call
// number refuseAt, counting from 1; 0 refuses none.
type fakeGate struct {
	claude   *fakeClaude
	refuseAt int
	calls    []gateCall
}

type gateCall struct {
	worstCaseUSD   float64
	requestsBefore int
}

func (g *fakeGate) Allow(_ context.Context, worstCaseUSD float64) error {
	g.calls = append(g.calls, gateCall{worstCaseUSD: worstCaseUSD, requestsBefore: g.claude.received()})
	if len(g.calls) == g.refuseAt {
		return fmt.Errorf("%w: refused by the test", spend.ErrBudgetExhausted)
	}
	return nil
}

// fakeLedger records each Record call and how many requests the fake Claude had received by then.
type fakeLedger struct {
	claude  *fakeClaude
	records []ledgerRecord
}

type ledgerRecord struct {
	monitorID, checkID *int64
	attempts           []spend.Attempt
	requestsBefore     int
}

func (l *fakeLedger) Record(_ context.Context, monitorID, checkID *int64, attempts []spend.Attempt) (float64, error) {
	l.records = append(l.records, ledgerRecord{
		monitorID: monitorID, checkID: checkID, attempts: attempts, requestsBefore: l.claude.received(),
	})
	var total float64
	for _, a := range attempts {
		total += a.CostUSD
	}
	return total, nil
}

type fakeSteps struct {
	steps []recordedStep
}

type recordedStep struct {
	checkID int64
	text    string
}

func (s *fakeSteps) Step(_ context.Context, checkID int64, text string) error {
	s.steps = append(s.steps, recordedStep{checkID: checkID, text: text})
	return nil
}

func (s *fakeSteps) texts() []string {
	var out []string
	for _, st := range s.steps {
		out = append(out, st.text)
	}
	return out
}

// fakeClock stands still until a test moves it.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time          { return c.now }
func (c *fakeClock) advance(d time.Duration) { c.now = c.now.Add(d) }

func fakeClient(t *testing.T, fake *fakeClaude) anthropic.Client {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return anthropic.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"))
}

// harness is an Explorer with every dependency faked, except the event bus, which is real.
type harness struct {
	claude *fakeClaude
	x      *fakeExecutor
	gate   *fakeGate
	ledger *fakeLedger
	steps  *fakeSteps
	events <-chan events.Event
	clock  *fakeClock
	dir    string
	e      *Explorer
}

func newHarness(t *testing.T, replies ...reply) *harness {
	t.Helper()
	claude := &fakeClaude{t: t}
	for i, r := range replies {
		claude.responses = append(claude.responses, r.json(t, i+1))
	}
	h := &harness{
		claude: claude,
		x:      &fakeExecutor{},
		gate:   &fakeGate{claude: claude},
		ledger: &fakeLedger{claude: claude},
		steps:  &fakeSteps{},
		clock:  &fakeClock{now: time.Unix(1_800_000_000, 0)},
		dir:    t.TempDir(),
	}
	bus := events.New()
	var unsubscribe func()
	h.events, unsubscribe = bus.Subscribe()
	t.Cleanup(unsubscribe)
	h.e = NewExplorer(Config{
		Client: fakeClient(t, claude), Gate: h.gate, Ledger: h.ledger, Steps: h.steps, Events: bus,
		ScreenshotDir: h.dir, Out: t.Output(), Now: h.clock.Now,
	})
	h.e.open = func(context.Context, policy.Site) (executor, error) { return h.x, nil }
	return h
}

// published returns the events published so far. Publish is synchronous, so they are all buffered by now.
func (h *harness) published() []events.Event {
	var out []events.Event
	for {
		select {
		case e := <-h.events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func testRequest() ExploreRequest {
	return ExploreRequest{
		Kind:      KindExploration,
		Question:  "Can the switch be bought?",
		StartURL:  "https://shop.example/",
		Site:      policy.Site{Domain: "shop.example"},
		MonitorID: 7,
		CheckID:   42,
	}
}

func checkRequest(t *testing.T, req recordedRequest) {
	t.Helper()
	if !strings.Contains(req.beta, "server-side-fallback-2026-07-01") {
		t.Errorf("anthropic-beta = %q, want server-side-fallback-2026-07-01", req.beta)
	}
	checkRequestBody(t, req.body)
}

// firstUserText is the text of the request's first message, the task.
func firstUserText(t *testing.T, body map[string]any) string {
	t.Helper()
	first := body["messages"].([]any)[0].(map[string]any)
	return first["content"].([]any)[0].(map[string]any)["text"].(string)
}

// lastMessage is the request's last message, which carries what the app says after a response.
func lastMessage(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	messages := body["messages"].([]any)
	last := messages[len(messages)-1].(map[string]any)
	if last["role"] != "user" {
		t.Fatalf("last message = %v, want a user message", last)
	}
	return last
}

func lastToolResult(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	content := lastMessage(t, body)["content"].([]any)
	result := content[len(content)-1].(map[string]any)
	if result["type"] != "tool_result" {
		t.Fatalf("last block = %v, want a tool_result", result)
	}
	return result
}

func firstText(t *testing.T, result map[string]any) string {
	t.Helper()
	block := result["content"].([]any)[0].(map[string]any)
	if block["type"] != "text" {
		t.Fatalf("first content block = %v, want text", block)
	}
	return block["text"].(string)
}

// checkFailed checks that err is an exploration failure for reason, and that the session was closed.
func checkFailed(t *testing.T, h *harness, res ExploreResult, err error, reason string) {
	t.Helper()
	if !errors.Is(err, ErrExplorationFailed) {
		t.Errorf("Explore error = %v, want ErrExplorationFailed", err)
	}
	if res.Failure != reason || err == nil || !strings.Contains(err.Error(), reason) {
		t.Errorf("Explore = failure %q, error %v; want %q in both", res.Failure, err, reason)
	}
	if res.ScreenshotPath != "" {
		t.Errorf("a failed exploration saved a screenshot at %s", res.ScreenshotPath)
	}
	if h.x.closed != 1 {
		t.Errorf("the session was closed %d times, want 1", h.x.closed)
	}
}

// A recipe can read a data feed, such as a shop's product JSON. A picture of raw data doesn't help the person review
// the answer, so the exploration saves no screenshot of it.
func TestExploreSavesNoScreenshotOfADataPage(t *testing.T) {
	h := newHarness(t,
		uses(memberUse(1, "navigate", map[string]any{"url": "https://shop.example/products/switch.js"})),
		uses(reportUse(2, answered())),
	)
	h.x.contentType = "application/json"

	res, err := h.e.Explore(t.Context(), testRequest())
	if err != nil {
		t.Fatalf("Explore: %v", err)
	}
	if res.Outcome != OutcomeAnswered {
		t.Fatalf("outcome %q, want answered", res.Outcome)
	}
	if res.ScreenshotPath != "" {
		t.Errorf("the exploration saved a screenshot of a JSON page at %s", res.ScreenshotPath)
	}
	if files, _ := os.ReadDir(h.dir); len(files) != 0 {
		t.Errorf("the screenshot folder holds %d files, want none", len(files))
	}
}

func TestExploreAnswers(t *testing.T) {
	h := newHarness(t,
		uses(memberUse(1, "navigate", map[string]any{"url": "https://shop.example/"})),
		uses(memberUse(2, "read_page", map[string]any{})),
		uses(memberUse(3, "javascript_exec", map[string]any{"text": testRecipeJS})),
		uses(reportUse(4, answered())),
	)

	res, err := h.e.Explore(t.Context(), testRequest())
	if err != nil {
		t.Fatalf("Explore: %v", err)
	}

	recipe := browser.Recipe{URL: "https://shop.example/products/switch.js", ExtractJS: testRecipeJS}
	want := ExploreResult{
		Outcome:         OutcomeAnswered,
		Answer:          "No. The switch is sold out.",
		Condition:       "The switch can be bought",
		ConditionMet:    false,
		Recipe:          &recipe,
		Extract:         "sold out",
		IntervalMinutes: 60,
		IntervalReason:  "Stock changes a few times a day at most.",
		Turns:           4,
		// Each turn: 1,000 input tokens at $4 and 100 output tokens at $20 per million.
		CostUSD:        res.CostUSD,
		ScreenshotPath: filepath.Join(h.dir, "42-1800000000.png"),
	}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("result:\n got %+v\nwant %+v", res, want)
	}
	if !near(res.CostUSD, 4*0.006) {
		t.Errorf("cost = $%.4f, want $%.4f", res.CostUSD, 4*0.006)
	}

	if !reflect.DeepEqual(h.x.recipes, []browser.Recipe{recipe}) {
		t.Errorf("the app ran %+v, want the reported recipe once", h.x.recipes)
	}
	if png, err := os.ReadFile(want.ScreenshotPath); err != nil || !bytes.Equal(png, fakePNG) {
		t.Errorf("screenshot file = %q, %v; want the session's screenshot", png, err)
	}
	if h.x.closed != 1 {
		t.Errorf("the session was closed %d times, want 1", h.x.closed)
	}

	if len(h.ledger.records) != 4 {
		t.Fatalf("the ledger recorded %d responses, want 4", len(h.ledger.records))
	}
	for i, r := range h.ledger.records {
		if r.monitorID == nil || *r.monitorID != 7 || r.checkID == nil || *r.checkID != 42 || len(r.attempts) != 1 {
			t.Errorf("record %d = %+v, want one attempt for monitor 7 and check 42", i+1, r)
		}
	}

	wantSteps := []string{"Opened https://shop.example/", "Read the page", "Ran a script", "Testing the recipe"}
	checkStepsPublished(t, h, wantSteps)

	if len(h.claude.requests) != 4 {
		t.Fatalf("the fake received %d requests, want 4", len(h.claude.requests))
	}
	checkRequest(t, h.claude.requests[0])
	if text := firstText(t, lastToolResult(t, h.claude.requests[3].body)); text != "javascript_exec ok" {
		t.Errorf("javascript_exec's result = %q, want the member's text", text)
	}
}

// checkStepsPublished checks that the exploration of check 42 of monitor 7 recorded wantSteps, and published an event
// for each.
func checkStepsPublished(t *testing.T, h *harness, wantSteps []string) {
	t.Helper()
	if got := h.steps.texts(); !slices.Equal(got, wantSteps) {
		t.Errorf("steps = %q, want %q", got, wantSteps)
	}
	for _, st := range h.steps.steps {
		if st.checkID != 42 {
			t.Errorf("step %q is for check %d, want 42", st.text, st.checkID)
		}
	}
	published := h.published()
	if len(published) != len(wantSteps) {
		t.Errorf("%d events published, want one per step (%d)", len(published), len(wantSteps))
	}
	for _, e := range published {
		if e.Kind != events.KindExplorationStep || e.MonitorID != 7 || !e.At.Equal(h.clock.now) {
			t.Errorf("event = %+v, want an exploration step of monitor 7 at %s", e, h.clock.now)
		}
	}
}

func TestExploreGatesEveryRequestAndRecordsEveryResponse(t *testing.T) {
	h := newHarness(t, threeTurns()...)
	req := testRequest()

	if _, err := h.e.Explore(t.Context(), req); err != nil {
		t.Fatalf("Explore: %v", err)
	}

	if len(h.gate.calls) != 3 {
		t.Fatalf("the gate was consulted %d times, want 3", len(h.gate.calls))
	}
	for i, c := range h.gate.calls {
		if c.requestsBefore != i {
			t.Errorf("gate call %d came after %d requests, want %d", i+1, c.requestsBefore, i)
		}
	}
	// The first request is the prompt plus the toolset definitions.
	system, task := prompts(req)
	first := spend.WorstCase(model, int64(len(system)+len(task))/3+8000, maxTokens)
	if !near(h.gate.calls[0].worstCaseUSD, first) {
		t.Errorf("worst case of request 1 = $%.4f, want $%.4f", h.gate.calls[0].worstCaseUSD, first)
	}
	// A later request holds at least the 1,000 input tokens of the one before.
	for i, c := range h.gate.calls[1:] {
		if floor := spend.WorstCase(model, 1000, maxTokens); c.worstCaseUSD <= floor {
			t.Errorf("worst case of request %d = $%.4f, want more than $%.4f", i+2, c.worstCaseUSD, floor)
		}
	}

	want := spend.Attempt{Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 100, CostUSD: 0.006}
	for i, r := range h.ledger.records {
		if r.requestsBefore != i+1 {
			t.Errorf("record %d came after %d requests, want %d", i+1, r.requestsBefore, i+1)
		}
		if len(r.attempts) != 1 || r.attempts[0].Model != want.Model || r.attempts[0].InputTokens != want.InputTokens ||
			r.attempts[0].OutputTokens != want.OutputTokens || !near(r.attempts[0].CostUSD, want.CostUSD) {
			t.Errorf("record %d = %+v, want [%+v]", i+1, r.attempts, want)
		}
	}
}

func TestExploreFailsWhenTheBudgetIsUsedUp(t *testing.T) {
	h := newHarness(t, threeTurns()...)
	h.gate.refuseAt = 2

	res, err := h.e.Explore(t.Context(), testRequest())

	checkFailed(t, h, res, err, "the monthly AI budget is used up")
	if !errors.Is(err, spend.ErrBudgetExhausted) {
		t.Errorf("Explore error = %v, want it to wrap ErrBudgetExhausted", err)
	}
	if n := h.claude.received(); n != 1 || res.Turns != 1 {
		t.Errorf("requests = %d, turns = %d; want 1 and 1", n, res.Turns)
	}
	if len(h.ledger.records) != 1 {
		t.Errorf("the ledger recorded %d responses, want the 1 that was sent", len(h.ledger.records))
	}
}

// cmd/skeleton runs without a store, so without a gate, a ledger, a step sink or an event bus.
func TestExploreRunsWithoutAStore(t *testing.T) {
	h := newHarness(t, threeTurns()...)
	e := NewExplorer(Config{Client: h.e.client, ScreenshotDir: h.dir, Out: t.Output(), Now: h.clock.Now})
	e.open = h.e.open

	res, err := e.Explore(t.Context(), testRequest())

	if err != nil || res.Turns != 3 || res.Outcome != OutcomeAnswered {
		t.Errorf("Explore = %+v, %v; want an answer after 3 turns", res, err)
	}
}

func TestExploreFailsOnAnOutcomeOtherThanAnswered(t *testing.T) {
	tests := []struct {
		outcome Outcome
		failure string
		step    string
	}{
		{OutcomeBlocked, "a bot check didn't clear", "Reported a bot check that didn't clear"},
		{
			OutcomeNeedsLogin, "the answer is only shown after signing in, and monitors can't sign in",
			"Reported that the answer needs a login",
		},
		{
			OutcomeNotFound, "the page doesn't contain what the question asks about",
			"Reported that the page doesn't have the answer",
		},
	}
	for _, tt := range tests {
		t.Run(string(tt.outcome), func(t *testing.T) {
			report := answered()
			report["outcome"] = string(tt.outcome)
			report["recipe"] = nil
			report["answer"] = "The parking calendar is only shown to signed-in users."
			h := newHarness(t, uses(reportUse(1, report)))

			res, err := h.e.Explore(t.Context(), testRequest())

			checkFailed(t, h, res, err, tt.failure)
			if res.Outcome != tt.outcome || res.Answer != report["answer"] || res.Recipe != nil {
				t.Errorf("result = %+v, want outcome %s with the report's answer and no recipe", res, tt.outcome)
			}
			if len(h.x.recipes) != 0 {
				t.Errorf("the app ran %d recipes, want none", len(h.x.recipes))
			}
			if got := h.steps.texts(); !slices.Equal(got, []string{tt.step}) {
				t.Errorf("steps = %q, want [%q]", got, tt.step)
			}
		})
	}
}

func TestExploreAsksForTheRecipeOfAnAnsweredReport(t *testing.T) {
	noRecipe := answered()
	noRecipe["recipe"] = nil
	h := newHarness(t, uses(reportUse(1, noRecipe)), uses(reportUse(2, answered())))

	res, err := h.e.Explore(t.Context(), testRequest())
	if err != nil || res.Outcome != OutcomeAnswered {
		t.Fatalf("Explore = %+v, %v; want the second report accepted", res, err)
	}

	result := lastToolResult(t, h.claude.requests[1].body)
	if _, ok := result["toolset_name"]; ok || result["is_error"] != true {
		t.Errorf("tool_result = %v, want an error without toolset_name", result)
	}
	if text := firstText(t, result); !strings.Contains(text, `outcome "answered" needs a recipe`) {
		t.Errorf("tool_result text = %q, want it to ask for a recipe", text)
	}
	if len(h.x.recipes) != 1 {
		t.Errorf("the app ran %d recipes, want 1: only the second report has one", len(h.x.recipes))
	}
}

func TestExploreTellsClaudeWhyItsRecipeFailed(t *testing.T) {
	h := newHarness(t, uses(reportUse(1, answered())), uses(reportUse(2, answered())))
	rejection := "The app ran the recipe and it failed: extract_js returned nothing for 15s."
	h.x.rejections = []string{rejection}

	res, err := h.e.Explore(t.Context(), testRequest())
	if err != nil || res.Extract != "sold out" {
		t.Fatalf("Explore = %+v, %v; want the second report accepted", res, err)
	}
	result := lastToolResult(t, h.claude.requests[1].body)
	if text := firstText(t, result); result["is_error"] != true || text != rejection {
		t.Errorf("tool_result = %v, want the error %q", result, rejection)
	}
}

func TestExploreNudgesOnceThenFails(t *testing.T) {
	endTurn := reply{stop: "end_turn", blocks: []map[string]any{{"type": "text", "text": "The switch is sold out."}}}
	h := newHarness(t, endTurn, endTurn)

	res, err := h.e.Explore(t.Context(), testRequest())

	checkFailed(t, h, res, err, "ended twice without calling report_result")
	if len(h.claude.requests) != 2 {
		t.Fatalf("the fake received %d requests, want 2", len(h.claude.requests))
	}
	nudge := lastMessage(t, h.claude.requests[1].body)["content"].([]any)[0].(map[string]any)
	if nudge["type"] != "text" || nudge["text"] != "Call report_result to finish." {
		t.Errorf("the message after the first end_turn = %v, want the nudge", nudge)
	}
}

func TestExploreFailsOnARefusal(t *testing.T) {
	tests := []struct {
		name    string
		details map[string]any
		failure string
	}{
		{
			"with a category",
			map[string]any{"type": "refusal", "category": "cyber", "explanation": "Declined."},
			"Claude declined to continue (cyber)",
		},
		{
			"without one",
			map[string]any{"type": "refusal", "category": nil, "explanation": nil},
			"Claude declined to continue",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, reply{stop: "refusal", stopDetails: tt.details})

			res, err := h.e.Explore(t.Context(), testRequest())

			checkFailed(t, h, res, err, tt.failure)
			if res.Failure != tt.failure {
				t.Errorf("failure = %q, want exactly %q", res.Failure, tt.failure)
			}
		})
	}
}

func TestExploreStopsAt25Turns(t *testing.T) {
	var replies []reply
	for i := range 26 {
		replies = append(replies, uses(memberUse(i+1, "read_page", map[string]any{})))
	}
	h := newHarness(t, replies...)

	res, err := h.e.Explore(t.Context(), testRequest())

	checkFailed(t, h, res, err, "reached the 25-turn limit")
	if n := h.claude.received(); n != 25 || res.Turns != 25 {
		t.Errorf("requests = %d, turns = %d; want 25 and 25", n, res.Turns)
	}
}

func TestExploreStopsAfter5Minutes(t *testing.T) {
	var replies []reply
	for i := range 5 {
		replies = append(replies, uses(memberUse(i+1, "wait", map[string]any{"duration": 30})))
	}
	h := newHarness(t, replies...)
	h.x.onMember = func(string) { h.clock.advance(2 * time.Minute) }

	res, err := h.e.Explore(t.Context(), testRequest())

	checkFailed(t, h, res, err, "reached the 5-minute time limit")
	// After 3 turns, 6 minutes have passed.
	if n := h.claude.received(); n != 3 {
		t.Errorf("requests = %d, want 3", n)
	}
}

func TestExploreStopsAt50Cents(t *testing.T) {
	// 70,000 input tokens at $4 and 100 output tokens at $20 per million: $0.282 a turn.
	costly := uses(memberUse(1, "read_page", map[string]any{}))
	costly.attempts = []map[string]any{attempt("claude-opus-5-5", 70_000, 100)}
	h := newHarness(t, costly, costly, costly)

	res, err := h.e.Explore(t.Context(), testRequest())

	checkFailed(t, h, res, err, "spent $0.56, over the $0.50 limit")
	if n := h.claude.received(); n != 2 || !near(res.CostUSD, 2*0.282) {
		t.Errorf("requests = %d, cost = $%.4f; want 2 and $%.4f", n, res.CostUSD, 2*0.282)
	}
	if len(h.ledger.records) != 2 {
		t.Errorf("the ledger recorded %d responses, want both", len(h.ledger.records))
	}
}

func TestExploreSkipsTheRestOfABatchAfterAFailure(t *testing.T) {
	h := newHarness(t,
		uses(
			memberUse(1, "navigate", map[string]any{"url": "https://shop.example/"}),
			memberUse(2, "left_click", map[string]any{"target": map[string]any{"type": "ref", "ref": "ref_9"}}),
			memberUse(3, "read_page", map[string]any{}),
		),
		uses(reportUse(4, answered())),
	)
	h.x.fail = map[string]string{"left_click": "There is no element ref_9."}

	if _, err := h.e.Explore(t.Context(), testRequest()); err != nil {
		t.Fatalf("Explore: %v", err)
	}

	results := lastMessage(t, h.claude.requests[1].body)["content"].([]any)
	var want []any
	if err := json.Unmarshal([]byte(`[
		{"type": "tool_result", "tool_use_id": "toolu_2", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "There is no element ref_9."}]},
		{"type": "tool_result", "tool_use_id": "toolu_3", "toolset_name": "browser", "is_error": true,
			"content": [{"type": "text", "text": "Not executed: an earlier action in this turn failed."}]}
	]`), &want); err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 || !reflect.DeepEqual(results[1:], want) {
		t.Errorf("tool results = %v, want the failure, then the skip text: %v", results, want)
	}
	if want := []string{"navigate", "left_click"}; !slices.Equal(h.x.members, want) {
		t.Errorf("members run = %v, want %v", h.x.members, want)
	}
	if got, want := h.steps.texts(), []string{
		"Opened https://shop.example/",
		"Clicked ref_9",
		"Testing the recipe",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Errorf("steps = %q, want %q", got, want)
	}
}

func TestExplorePricesAFallbackAtTheFallbackModelsRate(t *testing.T) {
	fallback := uses(reportUse(1, answered()))
	fallback.attempts = []map[string]any{attempt("claude-opus-5-5", 1000, 20), attempt("claude-opus-5", 1000, 100)}
	h := newHarness(t, fallback)

	res, err := h.e.Explore(t.Context(), testRequest())
	if err != nil {
		t.Fatalf("Explore: %v", err)
	}

	if len(h.ledger.records) != 1 {
		t.Fatalf("the ledger recorded %d responses, want 1", len(h.ledger.records))
	}
	got := h.ledger.records[0].attempts
	// Opus 5.5 at $4 and $20 per million, Opus 5 at $5 and $25.
	want := []spend.Attempt{
		{Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 20, CostUSD: 0.0044},
		{Model: "claude-opus-5", InputTokens: 1000, OutputTokens: 100, CostUSD: 0.0075},
	}
	if len(got) != 2 {
		t.Fatalf("attempts = %+v, want %+v", got, want)
	}
	for i := range want {
		g := got[i]
		if g.Model != want[i].Model || g.InputTokens != want[i].InputTokens || g.OutputTokens != want[i].OutputTokens ||
			!near(g.CostUSD, want[i].CostUSD) {
			t.Errorf("attempt %d = %+v, want %+v", i+1, g, want[i])
		}
	}
	if !near(res.CostUSD, 0.0119) {
		t.Errorf("cost = $%.4f, want $0.0119", res.CostUSD)
	}
}

func TestExploreStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	h := newHarness(t,
		uses(memberUse(1, "navigate", map[string]any{"url": "https://shop.example/"})),
		uses(memberUse(2, "wait", map[string]any{"duration": 5}), memberUse(3, "read_page", map[string]any{})),
		uses(reportUse(4, answered())),
	)
	h.x.onMember = func(name string) {
		if name == "wait" {
			cancel()
		}
	}

	res, err := h.e.Explore(ctx, testRequest())

	checkFailed(t, h, res, err, "cancelled")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Explore error = %v, want it to wrap context.Canceled", err)
	}
	if n := h.claude.received(); n != 2 {
		t.Errorf("requests = %d, want 2: none after the cancellation", n)
	}
	if want := []string{"navigate", "wait"}; !slices.Equal(h.x.members, want) {
		t.Errorf("members run = %v, want %v", h.x.members, want)
	}
}

func TestExploreSendsARepairItsContext(t *testing.T) {
	req := repairRequest()
	h := newHarness(t, uses(reportUse(1, answered())))

	if _, err := h.e.Explore(t.Context(), req); err != nil {
		t.Fatalf("Explore: %v", err)
	}

	task := firstUserText(t, h.claude.requests[0].body)
	for _, want := range []string{req.PrevRecipe.URL, req.PrevRecipe.ExtractJS, req.PrevAnswer, req.FailureReason} {
		if !strings.Contains(task, want) {
			t.Errorf("the first user message does not contain %q:\n%s", want, task)
		}
	}
}

func TestNextInputTokens(t *testing.T) {
	usage := anthropic.BetaUsage{InputTokens: 100, CacheCreationInputTokens: 2000, CacheReadInputTokens: 30000}
	text := strings.Repeat("x", 3000)
	png := make([]byte, 1<<20)
	added := []anthropic.BetaMessageParam{
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(text)),
		toolResultsMessage([]anthropic.BetaToolResultBlockParam{
			memberSuccess(
				"toolu_1",
				[]anthropic.BetaToolResultBlockParamContentUnion{textContent(text), pngContent(png)},
				browserState("Shop", "https://shop.example/"),
			),
		}),
	}

	got, err := nextInputTokens(usage, added)
	if err != nil {
		t.Fatalf("nextInputTokens: %v", err)
	}

	// Each text is 1,000 tokens at 3 bytes a token. The image counts as the most an image can cost, whatever the size
	// of its data, and the JSON around the blocks adds a little.
	least := int64(32100 + 2*1000 + maxImageTokens)
	if got < least || got > least+200 {
		t.Errorf("nextInputTokens = %d, want between %d and %d", got, least, least+200)
	}
}
