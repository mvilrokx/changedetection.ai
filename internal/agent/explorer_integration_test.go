//go:build integration

package agent

import (
	"context"
	"errors"
	"fmt"
	"image/png"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/policy"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// The test stack's services, as seen from a container on the sandbox network.
const (
	cdpAddr     = "browser:9223"
	productPage = "http://testpages/product.html"
	// Reads the page's product data, as a recipe for a real shop reads its product JSON.
	recipeJS = `JSON.parse(document.getElementById("product-data").textContent).available ? "in stock" : "sold out"`
)

func connectBrowser(t *testing.T) *browser.Browser {
	t.Helper()
	// Not t.Context(): it ends before cleanups run, and sessions must be closed while the connection is still up.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b, err := browser.Connect(ctx, cdpAddr)
	if err != nil {
		t.Fatalf("Connect(%q): %v", cdpAddr, err)
	}
	return b
}

// liveStore is a store with one monitor and one check of it, as the monitor service creates them before exploring.
type liveStore struct {
	store              *store.Store
	monitorID, checkID int64
}

func openLiveStore(t *testing.T) liveStore {
	t.Helper()
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Now().UTC().Format(time.RFC3339)
	m, err := s.Q().CreateMonitor(t.Context(), db.CreateMonitorParams{
		OwnerID:  store.LocalUserID,
		Question: "Can the Test Switch be bought right now?", StartUrl: productPage, Site: "testpages", CreatedAt: now,
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	c, err := s.Q().InsertCheck(t.Context(), db.InsertCheckParams{MonitorID: m.ID, Kind: "exploration", StartedAt: now})
	if err != nil {
		t.Fatalf("InsertCheck: %v", err)
	}
	return liveStore{store: s, monitorID: m.ID, checkID: c.ID}
}

// liveExplorer is an Explorer on the test stack's browser, with every dependency real but Claude.
func liveExplorer(t *testing.T, fake *fakeClaude, ls liveStore, bus *events.Bus, screenshotDir string) *Explorer {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	ledger := spend.NewLedger(ls.store, time.Now, events.New(), slog.New(slog.NewTextHandler(t.Output(), nil)))
	return NewExplorer(Config{
		Client:        anthropic.NewClient(option.WithBaseURL(server.URL), option.WithAPIKey("test-key")),
		Browser:       connectBrowser(t),
		Gate:          spend.NewGate(ledger, time.Now),
		Ledger:        ledger,
		Steps:         NewStepLog(ls.store, time.Now),
		Events:        bus,
		ScreenshotDir: screenshotDir,
		Out:           t.Output(),
		Now:           time.Now,
	})
}

func liveRequest(ls liveStore) ExploreRequest {
	return ExploreRequest{
		Kind:      KindExploration,
		Question:  "Can the Test Switch be bought right now?",
		StartURL:  productPage,
		Site:      policy.Site{Domain: "testpages"},
		MonitorID: ls.monitorID,
		CheckID:   ls.checkID,
	}
}

func TestExploreAgainstAFakeClaude(t *testing.T) {
	report := map[string]any{
		"answer":           "No. The Test Switch is sold out.",
		"condition":        "The Test Switch can be bought",
		"condition_met":    false,
		"recipe":           map[string]any{"url": productPage, "extract_js": recipeJS},
		"interval_minutes": 60,
		"interval_reason":  "Stock changes a few times a day at most.",
		"outcome":          "answered",
	}
	fake := &fakeClaude{t: t, responses: []string{
		turn(t, 1, memberUse(1, "navigate", map[string]any{"url": productPage})),
		turn(t, 2, memberUse(2, "read_page", map[string]any{})),
		turn(t, 3, memberUse(3, "javascript_exec", map[string]any{"text": recipeJS})),
		turn(t, 4, reportUse(4, report)),
	}}
	ls := openLiveStore(t)
	bus := events.New()
	published, unsubscribe := bus.Subscribe()
	defer unsubscribe()
	// A directory that doesn't exist yet, as on a fresh volume.
	dir := filepath.Join(t.TempDir(), "screenshots")

	res, err := liveExplorer(t, fake, ls, bus, dir).Explore(t.Context(), liveRequest(ls))
	if err != nil {
		t.Fatalf("Explore: %v", err)
	}

	checkLiveResult(t, res)
	checkLiveSpend(t, ls)
	checkLiveSteps(t, ls, published)
	checkLiveScreenshot(t, res.ScreenshotPath, dir, ls.checkID)

	if len(fake.requests) != 4 {
		t.Fatalf("the fake received %d requests, want 4", len(fake.requests))
	}

	t.Run("request", func(t *testing.T) { checkRequest(t, fake.requests[0]) })

	t.Run("navigate result", func(t *testing.T) { checkNavigateResult(t, fake.requests[1].body) })

	t.Run("read_page result", func(t *testing.T) {
		text := firstText(t, lastToolResult(t, fake.requests[2].body))
		if !strings.Contains(text, `button "Sold out" [ref_`) {
			t.Errorf("read_page text does not list the Sold out button with a ref:\n%s", text)
		}
	})

	t.Run("javascript_exec result", func(t *testing.T) {
		if text := firstText(t, lastToolResult(t, fake.requests[3].body)); text != "sold out" {
			t.Errorf("javascript_exec text = %q, want %q", text, "sold out")
		}
	})
}

// checkLiveResult checks the result of the scripted exploration.
func checkLiveResult(t *testing.T, res ExploreResult) {
	t.Helper()
	if res.Outcome != OutcomeAnswered || res.Failure != "" {
		t.Fatalf("result = %+v, want an answer", res)
	}
	if res.Extract != "sold out" {
		t.Errorf("extract from the app-run recipe = %q, want %q", res.Extract, "sold out")
	}
	if want := (browser.Recipe{URL: productPage, ExtractJS: recipeJS}); res.Recipe == nil || *res.Recipe != want ||
		res.IntervalMinutes != 60 || res.ConditionMet {
		t.Errorf("result = %+v, want the scripted report's recipe, interval and condition", res)
	}
	if res.Turns != 4 {
		t.Errorf("turns = %d, want 4", res.Turns)
	}

	// Each turn: 1,000 input tokens at $4 and 100 output tokens at $20 per million.
	if !near(res.CostUSD, 4*0.006) {
		t.Errorf("cost = $%.4f, want $%.4f", res.CostUSD, 4*0.006)
	}
}

// checkLiveSpend checks that the store recorded the cost of each of the scripted exploration's four turns.
func checkLiveSpend(t *testing.T, ls liveStore) {
	t.Helper()
	rows, err := ls.store.Q().ListSpend(t.Context())
	if err != nil {
		t.Fatalf("ListSpend: %v", err)
	}
	if len(rows) != 4 {
		t.Errorf("spend has %d rows, want one per attempt (4)", len(rows))
	}
	for _, r := range rows {
		if r.MonitorID.Int64 != ls.monitorID || r.CheckID.Int64 != ls.checkID || !near(r.CostUsd, 0.006) {
			t.Errorf("spend row = %+v, want $0.006 for monitor %d and check %d", r, ls.monitorID, ls.checkID)
		}
	}
}

// checkLiveSteps checks that the store recorded the scripted exploration's steps, and that each was published.
func checkLiveSteps(t *testing.T, ls liveStore, published <-chan events.Event) {
	t.Helper()
	steps, err := ls.store.Q().ListSteps(t.Context(), ls.checkID)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}
	var texts []string
	for _, st := range steps {
		texts = append(texts, st.Text)
	}
	if want := []string{
		"Opened " + productPage,
		"Read the page",
		"Ran a script",
		"Testing the recipe",
	}; !slices.Equal(
		texts,
		want,
	) {
		t.Errorf("steps = %q, want %q", texts, want)
	}
	if n := len(published); n != len(steps) {
		t.Errorf("%d events published, want one per step (%d)", n, len(steps))
	}
	for range len(published) {
		if e := <-published; e.Kind != events.KindExplorationStep || e.MonitorID != ls.monitorID {
			t.Errorf("event = %+v, want an exploration step of monitor %d", e, ls.monitorID)
		}
	}
}

// checkLiveScreenshot checks that the screenshot of check checkID is a 1280x720 PNG in dir.
func checkLiveScreenshot(t *testing.T, path, dir string, checkID int64) {
	t.Helper()
	if filepath.Dir(path) != dir || !strings.HasPrefix(filepath.Base(path), fmt.Sprintf("%d-", checkID)) {
		t.Errorf("screenshot path = %q, want %s/%d-<unix>.png", path, dir, checkID)
	}
	if f, err := os.Open(path); err != nil {
		t.Errorf("open the screenshot: %v", err)
	} else {
		cfg, err := png.DecodeConfig(f)
		f.Close()
		if err != nil || cfg.Width != 1280 || cfg.Height != 720 {
			t.Errorf("screenshot = %dx%d, %v; want a 1280x720 PNG", cfg.Width, cfg.Height, err)
		}
	}
}

// checkNavigateResult checks the request that carried the navigate call's result back to Claude.
func checkNavigateResult(t *testing.T, req map[string]any) {
	t.Helper()
	messages := req["messages"].([]any)
	// The member's tool_use goes back as it came, toolset_name included.
	use := messages[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if use["toolset_name"] != "browser" {
		t.Errorf("echoed tool_use = %v, want toolset_name browser", use)
	}
	result := lastToolResult(t, req)
	if result["toolset_name"] != "browser" || result["is_error"] != nil {
		t.Errorf("tool_result = %v, want toolset_name browser and no is_error", result)
	}
	content := result["content"].([]any)
	state := content[len(content)-1].(map[string]any)
	tab := state["tabs"].([]any)[0].(map[string]any)
	if state["type"] != "browser_state" || tab["url"] != productPage || tab["title"] != "Test Switch - Shop" ||
		tab["active"] != true {
		t.Errorf("last content block = %v, want browser_state for the product page", state)
	}
}

func TestExploreTellsClaudeWhyARecipeReturnedNothing(t *testing.T) {
	report := func(js string) map[string]any {
		return map[string]any{
			"answer":           "No. The Test Switch is sold out.",
			"condition":        "The Test Switch can be bought",
			"condition_met":    false,
			"recipe":           map[string]any{"url": productPage, "extract_js": js},
			"interval_minutes": 60,
			"interval_reason":  "Stock changes a few times a day at most.",
			"outcome":          "answered",
		}
	}
	// An element the page doesn't have: the expression returns an empty string every time.
	empty := `document.querySelector(".stock")?.textContent ?? ""`
	fake := &fakeClaude{t: t, responses: []string{
		turn(t, 1, reportUse(1, report(empty))),
		turn(t, 2, reportUse(2, report(recipeJS))),
	}}
	ls := openLiveStore(t)

	res, err := liveExplorer(t, fake, ls, events.New(), t.TempDir()).Explore(t.Context(), liveRequest(ls))
	if err != nil || res.Extract != "sold out" {
		t.Fatalf("Explore = %+v, %v; want the second report accepted", res, err)
	}

	result := lastToolResult(t, fake.requests[1].body)
	want := "The app ran the recipe and it failed: extract_js returned nothing for 15s. " +
		"Test the recipe with javascript_exec on its URL, fix it and call report_result again."
	if _, ok := result["toolset_name"]; ok || result["is_error"] != true || firstText(t, result) != want {
		t.Errorf("tool_result = %v, want an error without toolset_name saying %q", result, want)
	}
	if res.Recipe == nil || res.Recipe.ExtractJS != recipeJS {
		t.Errorf("recipe = %+v, want the second report's", res.Recipe)
	}
}

func TestExploreStopsWhenCancelledDuringAWait(t *testing.T) {
	fake := &fakeClaude{t: t, responses: []string{
		turn(t, 1, memberUse(1, "navigate", map[string]any{"url": productPage})),
		turn(t, 2, memberUse(2, "wait", map[string]any{"duration": 20})),
	}}
	ls := openLiveStore(t)
	bus := events.New()
	published, unsubscribe := bus.Subscribe()
	defer unsubscribe()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The wait's step is recorded just before it starts.
	go func() {
		<-published
		<-published
		cancel()
	}()

	start := time.Now()
	res, err := liveExplorer(t, fake, ls, bus, t.TempDir()).Explore(ctx, liveRequest(ls))
	elapsed := time.Since(start)

	if !errors.Is(err, ErrExplorationFailed) || !errors.Is(err, context.Canceled) || res.Failure != "cancelled" {
		t.Errorf("Explore = failure %q, error %v; want a cancelled failure", res.Failure, err)
	}
	if elapsed > 10*time.Second {
		t.Errorf("Explore took %s after a cancellation during a 20 s wait, want it to stop at once", elapsed)
	}
	if n := fake.received(); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}
