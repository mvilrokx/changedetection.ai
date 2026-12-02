package web

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

// seedCheck describes a check that started ago before now. One with no outcome is still running; any other finished
// 4 s after it started.
type seedCheck struct {
	kind, outcome string
	ago           time.Duration
	answer        string
	met           *bool
	err           string
	screenshot    string
}

func nullIfEmpty(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }

func nullID(id int64) sql.NullInt64 { return sql.NullInt64{Int64: id, Valid: id != 0} }

func addCheck(t *testing.T, st *store.Store, now time.Time, monitorID int64, c seedCheck) int64 {
	t.Helper()
	ctx := context.Background()
	started := now.Add(-c.ago)
	ch, err := st.Q().InsertCheck(ctx, db.InsertCheckParams{MonitorID: monitorID, Kind: c.kind, StartedAt: ts(started)})
	if err != nil {
		t.Fatalf("InsertCheck: %v", err)
	}
	if c.outcome == "" {
		return ch.ID
	}
	met := sql.NullBool{}
	if c.met != nil {
		met = sql.NullBool{Bool: *c.met, Valid: true}
	}
	if err := st.Q().FinishCheck(ctx, db.FinishCheckParams{
		FinishedAt:     ns(ts(started.Add(4 * time.Second))),
		Outcome:        ns(c.outcome),
		Answer:         nullIfEmpty(c.answer),
		ConditionMet:   met,
		Error:          nullIfEmpty(c.err),
		ScreenshotPath: nullIfEmpty(c.screenshot),
		ID:             ch.ID,
	}); err != nil {
		t.Fatalf("FinishCheck: %v", err)
	}
	return ch.ID
}

// addUnchanged adds n unchanged routine checks, the newest newest before now and the rest every gap before it.
func addUnchanged(t *testing.T, st *store.Store, now time.Time, monitorID int64, n int, newest, gap time.Duration) {
	t.Helper()
	for i := range n {
		addCheck(
			t,
			st,
			now,
			monitorID,
			seedCheck{kind: "routine", outcome: "unchanged", ago: newest + time.Duration(i)*gap},
		)
	}
}

func addStep(t *testing.T, st *store.Store, checkID int64, at time.Time, text string) {
	t.Helper()
	if _, err := st.Q().
		InsertStep(context.Background(), db.InsertStepParams{CheckID: checkID, At: ts(at), Text: text}); err != nil {
		t.Fatalf("InsertStep: %v", err)
	}
}

func addSpend(t *testing.T, st *store.Store, monitorID, checkID int64, at time.Time, cost float64) {
	t.Helper()
	if _, err := st.Q().InsertSpend(context.Background(), db.InsertSpendParams{
		At: ts(at), MonitorID: nullID(monitorID), CheckID: nullID(checkID), Model: "claude-opus-5-5", CostUsd: cost,
	}); err != nil {
		t.Fatalf("InsertSpend: %v", err)
	}
}

func addRecipe(t *testing.T, st *store.Store, now time.Time, monitorID, checkID int64, url, js string) {
	t.Helper()
	ctx := context.Background()
	r, err := st.Q().CreateRecipe(ctx, db.CreateRecipeParams{
		MonitorID: monitorID, Url: url, ExtractJs: js, CreatedByCheckID: nullID(checkID), CreatedAt: ts(now),
	})
	if err != nil {
		t.Fatalf("CreateRecipe: %v", err)
	}
	if err := st.Q().
		SetMonitorRecipe(ctx, db.SetMonitorRecipeParams{CurrentRecipeID: nullID(r.ID), ID: monitorID}); err != nil {
		t.Fatalf("SetMonitorRecipe: %v", err)
	}
}

type seedNotification struct {
	kind, status, title, message, lastErr string
	attempts                              int64
	ago                                   time.Duration
}

func addNotification(t *testing.T, st *store.Store, now time.Time, monitorID, checkID int64, n seedNotification) {
	t.Helper()
	ctx := context.Background()
	if n.kind == "" {
		n.kind = "condition"
	}
	row, err := st.Q().InsertNotification(ctx, db.InsertNotificationParams{
		MonitorID: nullID(monitorID), CheckID: nullID(checkID), Kind: n.kind, Title: n.title, Message: n.message,
		Status: n.status, CreatedAt: ts(now.Add(-n.ago)),
	})
	if err != nil {
		t.Fatalf("InsertNotification: %v", err)
	}
	if err := st.Q().UpdateNotificationDelivery(ctx, db.UpdateNotificationDeliveryParams{
		Status: n.status, Attempts: n.attempts, LastError: nullIfEmpty(n.lastErr), ID: row.ID,
	}); err != nil {
		t.Fatalf("UpdateNotificationDelivery: %v", err)
	}
}

// The fixtures below are one monitor in each state the monitor page tells apart, timed from now.

const (
	stepOpened  = "Opened https://firewalla.com/products/gold-pro"
	stepRead    = "Read the page: 412 lines of text"
	stepScript  = "Ran a script: document.querySelector('.stock-status').innerText"
	needsLogin  = "the answer is only shown after signing in, and monitors can't sign in"
	slackErr    = `Post "https://hooks.slack.com/***": dial tcp: lookup hooks.slack.com: no such host`
	recipeJS    = "(() => {\n  const el = document.querySelector('#saturday .free');\n  return el ? el.textContent.trim() : '';\n})()"
	intervalWhy = "Spots sell out within hours at weekends, so a check every 30 minutes catches a change in time."
)

// seedExploringAt adds a monitor whose exploration is running, three steps in, and has cost $0.08 so far. It returns
// the monitor's ID and its check's.
func seedExploringAt(t *testing.T, st *store.Store, now time.Time) (int64, int64) {
	t.Helper()
	id := seedAt(t, st, now, seedMonitor{
		question: "Is the Firewalla Gold Pro in stock?", url: "https://firewalla.com/products/gold-pro",
		site: "firewalla.com", status: "exploring",
	})
	checkID := addCheck(t, st, now, id, seedCheck{kind: "exploration", ago: 40 * time.Second})
	addStep(t, st, checkID, now.Add(-38*time.Second), stepOpened)
	addStep(t, st, checkID, now.Add(-25*time.Second), stepRead)
	addStep(t, st, checkID, now.Add(-12*time.Second), stepScript)
	addSpend(t, st, id, checkID, now.Add(-30*time.Second), 0.05)
	addSpend(t, st, id, checkID, now.Add(-15*time.Second), 0.03)
	return id, checkID
}

// seedProposalAt adds a monitor whose exploration answered, with its screenshot at screenshot. It returns the
// monitor's ID and its check's.
func seedProposalAt(t *testing.T, st *store.Store, now time.Time, screenshot string) (int64, int64) {
	t.Helper()
	id := seedAt(t, st, now, seedMonitor{
		question: "Are there parking spots on Saturday?", url: "https://parking.example.org/sat", site: "example.org",
		status: "awaiting_confirmation", answer: "12 spots are free on Saturday", met: new(true), interval: 30,
		condition: "at least one spot is free on Saturday", intervalReason: intervalWhy,
	})
	checkID := addCheck(t, st, now, id, seedCheck{
		kind: "exploration", outcome: "succeeded", ago: 2 * time.Minute, answer: "12 spots are free on Saturday",
		met: new(true), screenshot: screenshot,
	})
	addRecipe(t, st, now, id, checkID, "https://parking.example.org/sat", recipeJS)
	addSpend(t, st, id, checkID, now.Add(-2*time.Minute), 0.14)
	return id, checkID
}

// seedFailedAt adds a monitor whose exploration found that the page needs a login.
func seedFailedAt(t *testing.T, st *store.Store, now time.Time) int64 {
	t.Helper()
	id := seedAt(t, st, now, seedMonitor{
		question: "How many tickets are left for the gala?", url: "https://tickets.example.net/gala",
		site: "example.net", status: "exploration_failed",
	})
	addCheck(t, st, now, id, seedCheck{kind: "exploration", outcome: "failed", ago: 5 * time.Minute, err: needsLogin})
	return id
}

// seedActiveAt adds an active monitor with three days of history. The history holds its exploration, unchanged checks,
// errors, recipe failures and a repair. It also holds two changes with their notifications, a cross-check, and $0.42 of
// spend this month.
func seedActiveAt(t *testing.T, st *store.Store, now time.Time) int64 {
	t.Helper()
	id := seedAt(t, st, now, seedMonitor{
		question:    "Is the Gold Pro in stock?",
		url:         "https://firewalla.com/products/gold-pro",
		site:        "firewalla.com",
		status:      "active",
		answer:      "In stock, ships in 2 days",
		met:         new(true),
		interval:    30,
		condition:   "it is in stock",
		nextCheckIn: 12 * time.Minute,
	})
	explored := addCheck(t, st, now, id, seedCheck{
		kind: "exploration", outcome: "succeeded", ago: 72 * time.Hour, answer: "Sold out", met: new(false),
	})
	addRecipe(t, st, now.Add(-72*time.Hour), id, explored, "https://firewalla.com/products/gold-pro",
		"document.querySelector('.stock-status').innerText")
	addUnchanged(t, st, now, id, 20, 60*time.Hour+30*time.Minute, 30*time.Minute)
	for _, ago := range []time.Duration{60 * time.Hour, 59*time.Hour + 30*time.Minute} {
		addCheck(t, st, now, id, seedCheck{
			kind: "routine", outcome: "transient_error", ago: ago,
			err: "net::ERR_CONNECTION_TIMED_OUT loading https://firewalla.com/products/gold-pro",
		})
	}
	for _, ago := range []time.Duration{59 * time.Hour, 58*time.Hour + 30*time.Minute} {
		addCheck(t, st, now, id, seedCheck{
			kind: "routine", outcome: "recipe_failure", ago: ago,
			err: "the extract was empty after 15 s",
		})
	}
	addCheck(t, st, now, id, seedCheck{
		kind: "repair", outcome: "succeeded", ago: 58 * time.Hour, answer: "Sold out",
		met: new(false),
	})
	addUnchanged(t, st, now, id, 40, 26*time.Hour+30*time.Minute, 30*time.Minute)
	first := addCheck(t, st, now, id, seedCheck{
		kind: "routine", outcome: "changed", ago: 26 * time.Hour,
		answer: "In stock", met: new(true),
	})
	addNotification(t, st, now, id, first, seedNotification{
		status: "failed", title: "✓ Is the Gold Pro in stock?",
		message: "In stock — https://firewalla.com/products/gold-pro", lastErr: slackErr, attempts: 5,
		ago: 26*time.Hour - 10*time.Second,
	})
	addUnchanged(t, st, now, id, 40, 5*time.Hour+30*time.Minute, 30*time.Minute)
	second := addCheck(t, st, now, id, seedCheck{
		kind: "routine", outcome: "changed", ago: 5 * time.Hour,
		answer: "In stock, ships in 2 days", met: new(true),
	})
	addNotification(t, st, now, id, second, seedNotification{
		status: "sent", title: "✓ Is the Gold Pro in stock?",
		message: "In stock, ships in 2 days — https://firewalla.com/products/gold-pro", attempts: 1,
		ago: 5*time.Hour - 10*time.Second,
	})
	cross := addCheck(t, st, now, id, seedCheck{
		kind: "crosscheck", outcome: "succeeded", ago: 2 * time.Hour,
		answer: "In stock", met: new(true), err: "cross-check OK",
	})
	addNotification(t, st, now, id, 0, seedNotification{
		kind: "stale", status: "muted", title: "⚠ Is the Gold Pro in stock?",
		message: "No check has succeeded for a day.", ago: 90 * time.Minute,
	})
	addUnchanged(t, st, now, id, 3, 3*time.Minute, 30*time.Minute)
	recordSuccess(t, st, id, now.Add(-3*time.Minute))
	addSpend(t, st, id, cross, now.Add(-time.Hour), 0.40)
	addSpend(t, st, id, second, now.Add(-30*time.Minute), 0.02)
	return id
}

// recordSuccess records at as the monitor's last successful check, as a routine check does. That clears the stale
// flag, as it does in the app.
func recordSuccess(t *testing.T, st *store.Store, monitorID int64, at time.Time) {
	t.Helper()
	if err := st.Q().RecordCheckSuccess(context.Background(), db.RecordCheckSuccessParams{
		LastSuccessAt: ns(ts(at)), ID: monitorID,
	}); err != nil {
		t.Fatalf("RecordCheckSuccess: %v", err)
	}
}

// seedBrokenAt adds a broken, stale monitor whose recipe failed and whose two repairs failed.
func seedBrokenAt(t *testing.T, st *store.Store, now time.Time) int64 {
	t.Helper()
	id := seedAt(t, st, now, seedMonitor{
		question: "What does the Switch X cost?", url: "https://store.example.com/switch-x", site: "example.com",
		status: "broken", answer: "$199", met: new(false), interval: 60, stale: true, condition: "it costs under $150",
	})
	explored := addCheck(t, st, now, id, seedCheck{
		kind: "exploration", outcome: "succeeded", ago: 80 * time.Hour,
		answer: "$199", met: new(false),
	})
	addRecipe(t, st, now.Add(-80*time.Hour), id, explored, "https://store.example.com/switch-x",
		"document.querySelector('.price').textContent")
	addUnchanged(t, st, now, id, 30, 28*time.Hour, time.Hour)
	recordSuccess(t, st, id, now.Add(-28*time.Hour))
	if err := st.Q().MarkStale(context.Background(), id); err != nil {
		t.Fatalf("MarkStale: %v", err)
	}
	addCheck(t, st, now, id, seedCheck{
		kind: "routine", outcome: "recipe_failure", ago: 27 * time.Hour,
		err: "HTTP 404 on the recipe URL",
	})
	addCheck(t, st, now, id, seedCheck{
		kind: "routine", outcome: "recipe_failure", ago: 26 * time.Hour,
		err: "HTTP 404 on the recipe URL",
	})
	addCheck(t, st, now, id, seedCheck{
		kind: "repair", outcome: "failed", ago: 26*time.Hour - time.Minute,
		err: "the page doesn't contain what the question asks about",
	})
	addCheck(t, st, now, id, seedCheck{
		kind: "routine", outcome: "recipe_failure", ago: 25 * time.Hour,
		err: "HTTP 404 on the recipe URL",
	})
	repair := addCheck(t, st, now, id, seedCheck{
		kind: "repair", outcome: "failed", ago: 25*time.Hour - time.Minute,
		err: "the page doesn't contain what the question asks about",
	})
	addNotification(t, st, now, id, repair, seedNotification{
		kind: "broken", status: "sent",
		title: "✗ What does the Switch X cost?", attempts: 1, ago: 25*time.Hour - 2*time.Minute,
		message: "Its recipe stopped working and 2 repairs in a row failed. Re-explore it or delete it in the app.",
	})
	return id
}

func screenshotURL(id, checkID int64) string {
	return fmt.Sprintf("/monitors/%d/screenshot?check=%d", id, checkID)
}
