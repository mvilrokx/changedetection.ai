package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"changedetection/internal/store/db"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func createMonitor(t *testing.T, s *Store, question string) db.Monitor {
	t.Helper()
	m, err := s.Q().CreateMonitor(context.Background(), db.CreateMonitorParams{
		OwnerID:   LocalUserID,
		Question:  question,
		StartUrl:  "https://www.example.com/item",
		Site:      "example.com",
		CreatedAt: ts(time.Now()),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	return m
}

func TestOpenMigratesEmptyFileAndReopenIsNoOp(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "monitor.db")

	s, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	var versions int
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM goose_db_version").Scan(&versions); err != nil {
		t.Fatalf("count goose versions: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	defer s.Close()
	var again int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM goose_db_version").Scan(&again); err != nil {
		t.Fatalf("count goose versions: %v", err)
	}
	if again != versions {
		t.Fatalf("second Open changed goose_db_version rows: %d, then %d", versions, again)
	}

	for pragma, want := range map[string]string{"journal_mode": "wal", "foreign_keys": "1"} {
		var got string
		if err := s.db.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", pragma, err)
		}
		if got != want {
			t.Errorf("PRAGMA %s = %q, want %q", pragma, got, want)
		}
	}
}

func TestMonitorRoundTripsEveryField(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	created := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	m, err := q.CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:   LocalUserID,
		Question:  "Is the Firewalla Purple in stock?",
		StartUrl:  "https://firewalla.com/products/purple",
		Site:      "firewalla.com",
		CreatedAt: ts(created),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	if err = q.UpdateMonitorSettings(ctx, db.UpdateMonitorSettingsParams{
		ID:                 m.ID,
		Condition:          sql.NullString{String: "it is in stock", Valid: true},
		IntervalMinutes:    sql.NullInt64{Int64: 30, Valid: true},
		NotifyRule:         "any_change",
		Muted:              true,
		NotifyOverrideUrls: sql.NullString{String: "ntfy://ntfy.sh/topic", Valid: true},
	}); err != nil {
		t.Fatalf("UpdateMonitorSettings: %v", err)
	}
	r, err := q.CreateRecipe(ctx, db.CreateRecipeParams{
		MonitorID: m.ID,
		Url:       "https://firewalla.com/products/purple.js",
		ExtractJs: "return 1",
		CreatedAt: ts(created),
	})
	if err != nil {
		t.Fatalf("CreateRecipe: %v", err)
	}
	if err = q.SetMonitorRecipe(ctx, db.SetMonitorRecipeParams{
		ID:              m.ID,
		CurrentRecipeID: sql.NullInt64{Int64: r.ID, Valid: true},
	}); err != nil {
		t.Fatalf("SetMonitorRecipe: %v", err)
	}
	if err = q.UpdateMonitorStatus(ctx, db.UpdateMonitorStatusParams{ID: m.ID, Status: "active"}); err != nil {
		t.Fatalf("UpdateMonitorStatus: %v", err)
	}
	after := db.UpdateMonitorAfterCheckParams{
		ID:                      m.ID,
		LastExtract:             sql.NullString{String: "true", Valid: true},
		LastAnswer:              sql.NullString{String: "Yes, in stock", Valid: true},
		LastConditionMet:        sql.NullBool{Bool: true, Valid: true},
		ConsecutiveFailures:     1,
		Stale:                   true,
		LastSuccessAt:           sql.NullString{String: ts(created.Add(time.Hour)), Valid: true},
		NextCheckAt:             sql.NullString{String: ts(created.Add(90 * time.Minute)), Valid: true},
		LastCrosscheckAt:        sql.NullString{String: ts(created.Add(2 * time.Hour)), Valid: true},
		LastUnjudgedExtractHash: sql.NullString{String: "abc123", Valid: true},
	}
	if err = q.UpdateMonitorAfterCheck(ctx, after); err != nil {
		t.Fatalf("UpdateMonitorAfterCheck: %v", err)
	}
	activeSince := sql.NullString{String: ts(created.Add(30 * time.Minute)), Valid: true}
	if err = q.SetActiveSince(ctx, db.SetActiveSinceParams{ActiveSince: activeSince, ID: m.ID}); err != nil {
		t.Fatalf("SetActiveSince: %v", err)
	}
	failures, err := q.CountRepairFailure(ctx, m.ID)
	if err != nil || failures != 1 {
		t.Fatalf("CountRepairFailure = %d, %v, want 1, nil", failures, err)
	}

	got, err := q.GetMonitor(ctx, m.ID)
	if err != nil {
		t.Fatalf("GetMonitor: %v", err)
	}
	want := db.Monitor{
		ID:                        m.ID,
		Question:                  "Is the Firewalla Purple in stock?",
		StartUrl:                  "https://firewalla.com/products/purple",
		Site:                      "firewalla.com",
		Condition:                 sql.NullString{String: "it is in stock", Valid: true},
		IntervalMinutes:           sql.NullInt64{Int64: 30, Valid: true},
		NotifyRule:                "any_change",
		Status:                    "active",
		Stale:                     true,
		Muted:                     true,
		NotifyOverrideUrls:        sql.NullString{String: "ntfy://ntfy.sh/topic", Valid: true},
		CurrentRecipeID:           sql.NullInt64{Int64: r.ID, Valid: true},
		LastExtract:               after.LastExtract,
		LastAnswer:                after.LastAnswer,
		LastConditionMet:          after.LastConditionMet,
		ConsecutiveFailures:       1,
		LastSuccessAt:             after.LastSuccessAt,
		NextCheckAt:               after.NextCheckAt,
		LastCrosscheckAt:          after.LastCrosscheckAt,
		LastUnjudgedExtractHash:   after.LastUnjudgedExtractHash,
		CreatedAt:                 ts(created),
		OwnerID:                   LocalUserID,
		ConsecutiveRepairFailures: 1,
		ActiveSince:               activeSince,
	}
	if got != want {
		t.Fatalf("GetMonitor:\n got %+v\nwant %+v", got, want)
	}

	// A new monitor starts exploring, with the defaults the spec names.
	if m.Status != "exploring" || m.NotifyRule != "becomes_true" || m.Stale || m.Muted || m.ConsecutiveFailures != 0 ||
		m.ConsecutiveRepairFailures != 0 || m.ActiveSince.Valid {
		t.Errorf("CreateMonitor defaults: %+v", m)
	}

	cur, err := q.GetCurrentRecipe(ctx, m.ID)
	if err != nil {
		t.Fatalf("GetCurrentRecipe: %v", err)
	}
	if cur != r {
		t.Errorf("GetCurrentRecipe = %+v, want %+v", cur, r)
	}
}

func TestCheckConstraintRejectsInvalidStatus(t *testing.T) {
	s := openTemp(t)
	m := createMonitor(t, s, "q")
	err := s.Q().UpdateMonitorStatus(context.Background(), db.UpdateMonitorStatusParams{ID: m.ID, Status: "running"})
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("UpdateMonitorStatus(running) error = %v, want a CHECK constraint failure", err)
	}
}

func TestCheckConstraintRejectsNonCanonicalTime(t *testing.T) {
	s := openTemp(t)
	_, err := s.Q().CreateMonitor(context.Background(), db.CreateMonitorParams{
		OwnerID:   LocalUserID,
		Question:  "q",
		StartUrl:  "https://www.example.com/",
		Site:      "example.com",
		CreatedAt: time.Date(2026, 12, 1, 9, 0, 0, 500_000_000, time.UTC).Format(time.RFC3339Nano),
	})
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("CreateMonitor with a sub-second time: error = %v, want a CHECK constraint failure", err)
	}
}

func TestDeleteMonitorCascadesAndKeepsSpend(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	now := ts(time.Now())
	m := createMonitor(t, s, "q")
	other := createMonitor(t, s, "other")

	c, err := q.InsertCheck(ctx, db.InsertCheckParams{MonitorID: m.ID, Kind: "exploration", StartedAt: now})
	if err != nil {
		t.Fatalf("InsertCheck: %v", err)
	}
	r, err := q.CreateRecipe(ctx, db.CreateRecipeParams{
		MonitorID:        m.ID,
		Url:              "https://www.example.com/item.js",
		ExtractJs:        "return 1",
		CreatedByCheckID: sql.NullInt64{Int64: c.ID, Valid: true},
		CreatedAt:        now,
	})
	if err != nil {
		t.Fatalf("CreateRecipe: %v", err)
	}
	if err = q.SetMonitorRecipe(ctx, db.SetMonitorRecipeParams{
		ID: m.ID, CurrentRecipeID: sql.NullInt64{Int64: r.ID, Valid: true},
	}); err != nil {
		t.Fatalf("SetMonitorRecipe: %v", err)
	}
	if _, err = q.InsertNotification(ctx, db.InsertNotificationParams{
		MonitorID:     sql.NullInt64{Int64: m.ID, Valid: true},
		CheckID:       sql.NullInt64{Int64: c.ID, Valid: true},
		Kind:          "condition",
		Title:         "t",
		Message:       "m",
		Status:        "pending",
		NextAttemptAt: sql.NullString{String: now, Valid: true},
		CreatedAt:     now,
	}); err != nil {
		t.Fatalf("InsertNotification: %v", err)
	}
	sp, err := q.InsertSpend(ctx, db.InsertSpendParams{
		At:        now,
		MonitorID: sql.NullInt64{Int64: m.ID, Valid: true},
		CheckID:   sql.NullInt64{Int64: c.ID, Valid: true},
		Model:     "claude-opus-5-5",
		CostUsd:   0.12,
	})
	if err != nil {
		t.Fatalf("InsertSpend: %v", err)
	}
	if _, err := q.InsertCheck(
		ctx,
		db.InsertCheckParams{MonitorID: other.ID, Kind: "routine", StartedAt: now},
	); err != nil {
		t.Fatalf("InsertCheck(other): %v", err)
	}

	if err := q.DeleteMonitor(ctx, m.ID); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}

	for table, want := range map[string]int{"monitors": 1, "recipes": 0, "checks": 1, "notifications": 0, "spend": 1} {
		var n int
		if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != want {
			t.Errorf("%s has %d rows after delete, want %d", table, n, want)
		}
	}
	var monitorID, checkID sql.NullInt64
	var cost float64
	if err := s.db.QueryRowContext(ctx, "SELECT monitor_id, check_id, cost_usd FROM spend WHERE id = ?", sp.ID).
		Scan(&monitorID, &checkID, &cost); err != nil {
		t.Fatalf("read spend row: %v", err)
	}
	if monitorID.Valid || checkID.Valid || cost != 0.12 {
		t.Errorf(
			"spend row after delete: monitor_id=%v check_id=%v cost=%v, want NULL, NULL, 0.12",
			monitorID,
			checkID,
			cost,
		)
	}
}

// The spend ledger is append-only, so no query may update or delete it.
func TestNoQueryUpdatesOrDeletesSpend(t *testing.T) {
	files, err := filepath.Glob("queries/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no query files found in queries/")
	}
	comment := regexp.MustCompile(`--[^\n]*`)
	changesSpend := regexp.MustCompile(`(?is)\b(update(\s+or\s+\w+)?\s+spend\b|delete\s+from\s+spend\b|` +
		`replace\s+into\s+spend\b|insert\s+or\s+\w+\s+into\s+spend\b|into\s+spend\b.*\bon\s+conflict\b)`)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for stmt := range strings.SplitSeq(comment.ReplaceAllString(string(data), ""), ";") {
			if m := changesSpend.FindString(stmt); m != "" {
				t.Errorf("%s changes spend rows: %q", f, m)
			}
		}
	}
}

func TestSettingsRowExistsWithDefaultBudget(t *testing.T) {
	s := openTemp(t)
	got, err := s.Q().GetSettings(context.Background())
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if got.MonthlyBudgetUsd != 10 {
		t.Errorf("settings = %+v, want budget 10", got)
	}
}

func TestListDueMonitors(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	setup := func(name, status string, next *time.Time) int64 {
		m := createMonitor(t, s, name)
		if err := q.UpdateMonitorStatus(ctx, db.UpdateMonitorStatusParams{ID: m.ID, Status: status}); err != nil {
			t.Fatalf("UpdateMonitorStatus: %v", err)
		}
		p := db.UpdateMonitorAfterCheckParams{ID: m.ID}
		if next != nil {
			p.NextCheckAt = sql.NullString{String: ts(*next), Valid: true}
		}
		if err := q.UpdateMonitorAfterCheck(ctx, p); err != nil {
			t.Fatalf("UpdateMonitorAfterCheck: %v", err)
		}
		return m.ID
	}
	requested := func(id int64) int64 {
		if err := q.RequestCheck(ctx, id); err != nil {
			t.Fatalf("RequestCheck: %v", err)
		}
		return id
	}
	past, future := now.Add(-time.Minute), now.Add(time.Second)
	overdue := setup("active, overdue", "active", &past)
	exactlyNow := setup("active, due now", "active", &now)
	setup("active, not yet due", "active", &future)
	setup("active, never scheduled", "active", nil)
	for _, status := range []string{"paused", "repairing", "broken", "awaiting_confirmation", "exploring", "exploration_failed"} {
		setup(status, status, &past)
	}
	// Check now: due whatever the status and next check time.
	requestedActive := requested(setup("active, not yet due, check requested", "active", &future))
	requestedPaused := requested(setup("paused, check requested", "paused", &future))

	due, err := q.ListDueMonitors(ctx, ts(now))
	if err != nil {
		t.Fatalf("ListDueMonitors: %v", err)
	}
	var ids []int64
	for _, m := range due {
		ids = append(ids, m.ID)
	}
	if want := []int64{overdue, exactlyNow, requestedActive, requestedPaused}; !slices.Equal(ids, want) {
		t.Fatalf("ListDueMonitors = %v, want %v", ids, want)
	}

	for _, id := range []int64{requestedActive, requestedPaused} {
		if err = q.ScheduleAfterRoutineCheck(ctx, db.ScheduleAfterRoutineCheckParams{
			NextCheckAt: sql.NullString{String: ts(future), Valid: true}, ID: id,
		}); err != nil {
			t.Fatalf("ScheduleAfterRoutineCheck: %v", err)
		}
	}
	due, err = q.ListDueMonitors(ctx, ts(now))
	if err != nil {
		t.Fatalf("ListDueMonitors: %v", err)
	}
	if len(due) != 2 {
		t.Errorf(
			"ListDueMonitors after the requested checks ran returned %d monitors, want the 2 scheduled ones",
			len(due),
		)
	}
}

func TestStepsAreNumberedPerCheckAndGoWithTheirCheck(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	now := ts(time.Now())
	m := createMonitor(t, s, "q")
	check := func() int64 {
		c, err := q.InsertCheck(ctx, db.InsertCheckParams{MonitorID: m.ID, Kind: "exploration", StartedAt: now})
		if err != nil {
			t.Fatalf("InsertCheck: %v", err)
		}
		return c.ID
	}
	first, second := check(), check()
	step := func(checkID int64, text string) db.Step {
		st, err := q.InsertStep(ctx, db.InsertStepParams{CheckID: checkID, At: now, Text: text})
		if err != nil {
			t.Fatalf("InsertStep(%d, %q): %v", checkID, text, err)
		}
		return st
	}

	step(first, "Opened https://www.example.com/item")
	step(second, "Read the page")
	if got := step(first, "Ran a script"); got.Seq != 2 {
		t.Errorf("the second step of a check has seq %d, want 2", got.Seq)
	}

	steps, err := q.ListSteps(ctx, first)
	if err != nil {
		t.Fatalf("ListSteps: %v", err)
	}
	var got []string
	for _, st := range steps {
		got = append(got, fmt.Sprintf("%d %s", st.Seq, st.Text))
	}
	if want := []string{"1 Opened https://www.example.com/item", "2 Ran a script"}; !slices.Equal(got, want) {
		t.Errorf("ListSteps(first) = %q, want %q", got, want)
	}

	_, err = q.InsertStep(ctx, db.InsertStepParams{CheckID: first, At: "2026-12-01 09:00:00", Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Errorf("InsertStep with a non-RFC 3339 time: error = %v, want a CHECK constraint failure", err)
	}

	if err := q.DeleteMonitor(ctx, m.ID); err != nil {
		t.Fatalf("DeleteMonitor: %v", err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM steps").Scan(&n); err != nil {
		t.Fatalf("count steps: %v", err)
	}
	if n != 0 {
		t.Errorf("steps has %d rows after its checks were deleted, want 0", n)
	}
}

func TestListMonitorsWithFailedNotifications(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	insert := func(monitorID int64, status string) {
		t.Helper()
		if _, err := q.InsertNotification(ctx, db.InsertNotificationParams{
			MonitorID: sql.NullInt64{Int64: monitorID, Valid: monitorID != 0},
			Kind:      "condition", Title: "t", Message: "m", Status: status, CreatedAt: ts(time.Now()),
		}); err != nil {
			t.Fatalf("InsertNotification: %v", err)
		}
	}
	failedTwice := createMonitor(t, s, "failed twice")
	sent := createMonitor(t, s, "sent")
	failedOnce := createMonitor(t, s, "failed once and pending")
	insert(failedTwice.ID, "failed")
	insert(failedTwice.ID, "failed")
	insert(sent.ID, "sent")
	insert(failedOnce.ID, "pending")
	insert(failedOnce.ID, "failed")
	insert(0, "failed") // a budget notification belongs to no monitor

	ids, err := q.ListMonitorsWithFailedNotifications(ctx)
	if err != nil {
		t.Fatalf("ListMonitorsWithFailedNotifications: %v", err)
	}
	if want := []int64{failedTwice.ID, failedOnce.ID}; !slices.Equal(ids, want) {
		t.Errorf("ListMonitorsWithFailedNotifications = %v, want %v", ids, want)
	}
}

func TestTimelineQueriesSplitUnchangedRoutineChecksFromTheRest(t *testing.T) {
	ctx := context.Background()
	s := openTemp(t)
	q := s.Q()
	m := createMonitor(t, s, "q")
	other := createMonitor(t, s, "other")
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	add := func(monitorID int64, kind, outcome string, minute int) int64 {
		t.Helper()
		c, err := q.InsertCheck(
			ctx,
			db.InsertCheckParams{
				MonitorID: monitorID,
				Kind:      kind,
				StartedAt: ts(t0.Add(time.Duration(minute) * time.Minute)),
			},
		)
		if err != nil {
			t.Fatalf("InsertCheck: %v", err)
		}
		if outcome != "" {
			if err := q.FinishCheckOutcome(ctx, db.FinishCheckOutcomeParams{
				FinishedAt: sql.NullString{String: c.StartedAt, Valid: true},
				Outcome:    sql.NullString{String: outcome, Valid: true},
				ID:         c.ID,
			}); err != nil {
				t.Fatalf("FinishCheckOutcome: %v", err)
			}
		}
		return c.ID
	}
	explored := add(m.ID, "exploration", "succeeded", 0)
	add(m.ID, "routine", "unchanged", 1)
	changed := add(m.ID, "routine", "changed", 2)
	add(m.ID, "routine", "unchanged", 3)
	add(m.ID, "routine", "unchanged", 4)
	failed := add(m.ID, "routine", "transient_error", 5)
	running := add(m.ID, "routine", "", 6)
	add(other.ID, "routine", "changed", 7)

	notable, err := q.ListNotableChecks(ctx, db.ListNotableChecksParams{MonitorID: m.ID, Limit: 3})
	if err != nil {
		t.Fatalf("ListNotableChecks: %v", err)
	}
	var ids []int64
	for _, c := range notable {
		ids = append(ids, c.ID)
	}
	if want := []int64{running, failed, changed}; !slices.Equal(ids, want) {
		t.Errorf(
			"ListNotableChecks(limit 3) = %v, want %v (newest first, explored %d is past the limit)",
			ids,
			want,
			explored,
		)
	}

	times, err := q.ListUnchangedCheckTimes(
		ctx,
		db.ListUnchangedCheckTimesParams{MonitorID: m.ID, Since: ts(t0.Add(2 * time.Minute))},
	)
	if err != nil {
		t.Fatalf("ListUnchangedCheckTimes: %v", err)
	}
	if want := []string{ts(t0.Add(4 * time.Minute)), ts(t0.Add(3 * time.Minute))}; !slices.Equal(times, want) {
		t.Errorf("ListUnchangedCheckTimes since minute 2 = %q, want %q", times, want)
	}

	got, err := q.GetCheck(ctx, changed)
	if err != nil || got.MonitorID != m.ID || got.Outcome.String != "changed" {
		t.Errorf("GetCheck(%d) = %+v, %v; want the changed check", changed, got, err)
	}
}
