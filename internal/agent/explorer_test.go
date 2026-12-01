package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"changedetection/internal/policy"
	"changedetection/internal/spend"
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

// turn is a scripted response with one tool_use block, at 1,000 input and 100 output tokens of Opus 5.5.
func turn(t *testing.T, n int, block map[string]any) string {
	t.Helper()
	usage := map[string]any{
		"input_tokens": 1000, "output_tokens": 100, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
	}
	iteration := maps.Clone(usage)
	iteration["type"] = "message"
	iteration["model"] = "claude-opus-5-5"
	usage["iterations"] = []any{iteration}
	data, err := json.Marshal(map[string]any{
		"id": fmt.Sprintf("msg_%d", n), "type": "message", "role": "assistant", "model": "claude-opus-5-5",
		"content": []any{block}, "stop_reason": "tool_use", "stop_sequence": nil, "usage": usage,
	})
	if err != nil {
		t.Fatalf("marshal scripted response: %v", err)
	}
	return string(data)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func memberUse(n int, name string, input any) map[string]any {
	return map[string]any{
		"type": "tool_use", "id": fmt.Sprintf("toolu_%d", n), "name": name, "toolset_name": "browser", "input": input,
	}
}

// The explorer's interfaces are what the spend package provides.
var (
	_ Gate   = (*spend.Gate)(nil)
	_ Ledger = (*spend.Ledger)(nil)
)

func (f *fakeClaude) received() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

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

// threeTurns scripts an exploration that navigates, reads the page and reports.
func threeTurns(t *testing.T) *fakeClaude {
	return &fakeClaude{t: t, responses: []string{
		turn(t, 1, memberUse(1, "navigate", map[string]any{"url": "https://shop.example/"})),
		turn(t, 2, memberUse(2, "read_page", map[string]any{})),
		turn(t, 3, map[string]any{"type": "tool_use", "id": "toolu_3", "name": "report_result", "input": map[string]any{}}),
	}}
}

func fakeClient(t *testing.T, fake *fakeClaude) anthropic.Client {
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return anthropic.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key"))
}

func testRequest() ExploreRequest {
	monitorID, checkID := int64(7), int64(42)
	return ExploreRequest{
		Kind:      KindExploration,
		Question:  "Can the switch be bought?",
		StartURL:  "https://shop.example/",
		Site:      policy.Site{Domain: "shop.example"},
		MonitorID: &monitorID,
		CheckID:   &checkID,
	}
}

func TestLoopGatesEveryRequestAndRecordsEveryResponse(t *testing.T) {
	fake := threeTurns(t)
	gate, ledger := &fakeGate{claude: fake}, &fakeLedger{claude: fake}
	req := testRequest()
	var res ExploreResult

	failure, err := NewExplorer(fakeClient(t, fake), nil, gate, ledger, t.Output()).loop(t.Context(), &fakeExecutor{}, req, &res)
	if err != nil || failure != "" {
		t.Fatalf("loop = %q, %v; want the report accepted", failure, err)
	}

	if len(gate.calls) != 3 {
		t.Fatalf("the gate was consulted %d times, want 3", len(gate.calls))
	}
	for i, c := range gate.calls {
		if c.requestsBefore != i {
			t.Errorf("gate call %d came after %d requests, want %d", i+1, c.requestsBefore, i)
		}
	}
	// The first request is the prompt plus the toolset definitions.
	system, task := prompts(req)
	first := spend.WorstCase(model, int64(len(system)+len(task))/3+8000, maxTokens)
	if !near(gate.calls[0].worstCaseUSD, first) {
		t.Errorf("worst case of request 1 = $%.4f, want $%.4f", gate.calls[0].worstCaseUSD, first)
	}
	// A later request holds at least the 1,000 input tokens of the one before.
	for i, c := range gate.calls[1:] {
		if floor := spend.WorstCase(model, 1000, maxTokens); c.worstCaseUSD <= floor {
			t.Errorf("worst case of request %d = $%.4f, want more than $%.4f", i+2, c.worstCaseUSD, floor)
		}
	}

	if len(ledger.records) != 3 {
		t.Fatalf("the ledger recorded %d responses, want 3", len(ledger.records))
	}
	want := spend.Attempt{Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 100, CostUSD: 0.006}
	for i, r := range ledger.records {
		if r.requestsBefore != i+1 {
			t.Errorf("record %d came after %d requests, want %d", i+1, r.requestsBefore, i+1)
		}
		if r.monitorID != req.MonitorID || r.checkID != req.CheckID {
			t.Errorf("record %d is for monitor %v, check %v; want the request's", i+1, r.monitorID, r.checkID)
		}
		if len(r.attempts) != 1 || r.attempts[0].Model != want.Model || r.attempts[0].InputTokens != want.InputTokens ||
			r.attempts[0].OutputTokens != want.OutputTokens || !near(r.attempts[0].CostUSD, want.CostUSD) {
			t.Errorf("record %d = %+v, want [%+v]", i+1, r.attempts, want)
		}
	}
}

func TestLoopEndsWhenTheBudgetIsUsedUp(t *testing.T) {
	fake := threeTurns(t)
	gate, ledger := &fakeGate{claude: fake, refuseAt: 2}, &fakeLedger{claude: fake}
	var res ExploreResult

	_, err := NewExplorer(fakeClient(t, fake), nil, gate, ledger, t.Output()).loop(t.Context(), &fakeExecutor{}, testRequest(), &res)

	if !errors.Is(err, spend.ErrBudgetExhausted) || !strings.Contains(err.Error(), "budget is used up") {
		t.Errorf("loop error = %v, want ErrBudgetExhausted saying the budget is used up", err)
	}
	if n := fake.received(); n != 1 || res.Turns != 1 {
		t.Errorf("requests = %d, turns = %d; want 1 and 1", n, res.Turns)
	}
	if len(ledger.records) != 1 {
		t.Errorf("the ledger recorded %d responses, want the 1 that was sent", len(ledger.records))
	}
}

// cmd/skeleton runs without a store, so without a gate or a ledger.
func TestLoopRunsWithoutABudget(t *testing.T) {
	fake := threeTurns(t)
	var res ExploreResult

	failure, err := NewExplorer(fakeClient(t, fake), nil, nil, nil, t.Output()).loop(t.Context(), &fakeExecutor{}, testRequest(), &res)

	if err != nil || failure != "" || res.Turns != 3 {
		t.Errorf("loop = %q, %v after %d turns; want the report accepted after 3", failure, err, res.Turns)
	}
}

func TestNextInputTokens(t *testing.T) {
	usage := anthropic.BetaUsage{InputTokens: 100, CacheCreationInputTokens: 2000, CacheReadInputTokens: 30000}
	text := strings.Repeat("x", 3000)
	png := make([]byte, 1<<20)
	added := []anthropic.BetaMessageParam{
		anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(text)),
		toolResultsMessage([]anthropic.BetaToolResultBlockParam{
			memberSuccess("toolu_1", []anthropic.BetaToolResultBlockParamContentUnion{textContent(text), pngContent(png)},
				browserState("Shop", "https://shop.example/")),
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
