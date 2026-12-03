package notify

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

var t0 = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

const (
	// appURL is where the app's UI answers, which alerts link to.
	appURL      = "http://192.168.1.50:9999"
	goldProPage = "https://firewalla.com/products/gold-pro"
	// adminEmail is the one email in ADMIN_EMAILS.
	adminEmail = "admin@example.com"
)

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }

type sendCall struct {
	url string
	msg Message
}

// fakeSender records every send and fails the URLs in failing.
type fakeSender struct {
	calls   []sendCall
	failing map[string]error
}

func (f *fakeSender) Send(url string, msg Message) error {
	f.calls = append(f.calls, sendCall{url, msg})
	return f.failing[url]
}

type harness struct {
	t      *testing.T
	path   string
	store  *store.Store
	bus    *events.Bus
	events <-chan events.Event
	sender *fakeSender
	clock  *fakeClock
	ledger *spend.Ledger
	n      *Notifier
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, path: filepath.Join(t.TempDir(), "monitor.db"), sender: &fakeSender{}, clock: &fakeClock{t0}}
	h.open()
	t.Cleanup(func() {
		if err := h.store.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return h
}

// open opens the store at h.path and builds everything on it afresh, as the app does at start-up.
func (h *harness) open() {
	h.t.Helper()
	st, err := store.Open(context.Background(), h.path)
	if err != nil {
		h.t.Fatalf("store.Open: %v", err)
	}
	h.store = st
	h.bus = events.New()
	ch, unsubscribe := h.bus.Subscribe()
	h.t.Cleanup(unsubscribe)
	h.events = ch
	h.ledger = spend.NewLedger(st, h.clock.Now, h.bus, slog.New(slog.NewTextHandler(h.t.Output(), nil)))
	h.n = New(st, h.bus, h.sender, spend.NewGate(h.ledger, h.clock.Now), h.ledger, h.clock, appURL,
		[]string{adminEmail})
}

func (h *harness) restart() {
	h.t.Helper()
	if err := h.store.Close(); err != nil {
		h.t.Fatalf("Close: %v", err)
	}
	h.open()
}

// setDefaults sets the local user's default URLs. The local user owns createMonitor's monitors.
func (h *harness) setDefaults(urls string) {
	h.t.Helper()
	h.setUserDefaults(store.LocalUserID, urls)
}

func (h *harness) setUserDefaults(userID int64, urls string) {
	h.t.Helper()
	if err := h.store.Q().UpdateUserNotifyURLs(context.Background(), db.UpdateUserNotifyURLsParams{
		DefaultNotifyUrls: urls, ID: userID,
	}); err != nil {
		h.t.Fatalf("UpdateUserNotifyURLs: %v", err)
	}
}

// addUser adds a user with email and default URLs, and returns its ID.
func (h *harness) addUser(email, urls string) int64 {
	h.t.Helper()
	u, err := h.store.Q().CreateUser(context.Background(), sql.NullString{String: email, Valid: true})
	if err != nil {
		h.t.Fatalf("CreateUser: %v", err)
	}
	h.setUserDefaults(u.ID, urls)
	return u.ID
}

// createMonitor adds a monitor of the local user whose override URLs are override, or none when it's empty.
func (h *harness) createMonitor(override string) int64 {
	h.t.Helper()
	return h.createOwnedMonitor(store.LocalUserID, override)
}

func (h *harness) createOwnedMonitor(ownerID int64, override string) int64 {
	h.t.Helper()
	ctx := context.Background()
	q := h.store.Q()
	m, err := q.CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  ownerID,
		Question: "Is the Gold Pro in stock?", StartUrl: goldProPage,
		Site: "firewalla.com", CreatedAt: ts(t0.Add(-time.Hour)),
	})
	if err != nil {
		h.t.Fatalf("CreateMonitor: %v", err)
	}
	if err := q.UpdateMonitorPreferences(ctx, db.UpdateMonitorPreferencesParams{
		IntervalMinutes:    sql.NullInt64{Int64: 60, Valid: true},
		NotifyRule:         "becomes_true",
		NotifyOverrideUrls: sql.NullString{String: override, Valid: override != ""},
		ID:                 m.ID,
	}); err != nil {
		h.t.Fatalf("UpdateMonitorPreferences: %v", err)
	}
	return m.ID
}

// insert adds a notification for monitorID, or a budget one when monitorID is 0.
func (h *harness) insert(monitorID int64, status string, nextAttempt sql.NullString) int64 {
	h.t.Helper()
	kind := "condition"
	if monitorID == 0 {
		kind = "budget"
	}
	n, err := h.store.Q().InsertNotification(context.Background(), db.InsertNotificationParams{
		MonitorID:     sql.NullInt64{Int64: monitorID, Valid: monitorID != 0},
		Kind:          kind,
		Title:         "Gold Pro: in stock",
		Message:       "The Gold Pro is in stock.",
		Status:        status,
		NextAttemptAt: nextAttempt,
		CreatedAt:     ts(h.clock.t),
	})
	if err != nil {
		h.t.Fatalf("InsertNotification: %v", err)
	}
	return n.ID
}

func (h *harness) insertPending(monitorID int64) int64 {
	return h.insert(monitorID, "pending", sql.NullString{String: ts(h.clock.t), Valid: true})
}

func (h *harness) get(id int64) db.Notification {
	h.t.Helper()
	n, err := h.store.Q().GetNotification(context.Background(), id)
	if err != nil {
		h.t.Fatalf("GetNotification(%d): %v", id, err)
	}
	return n
}

func (h *harness) deliverDue() {
	h.t.Helper()
	if err := h.n.DeliverDue(context.Background()); err != nil {
		h.t.Fatalf("DeliverDue: %v", err)
	}
}

// notificationEvents drains the bus and returns the monitor IDs of the notification events on it.
func (h *harness) notificationEvents() []int64 {
	var ids []int64
	for {
		select {
		case e := <-h.events:
			if e.Kind == events.KindNotificationChanged {
				ids = append(ids, e.MonitorID)
			}
		default:
			return ids
		}
	}
}

func (h *harness) sentURLs() []string {
	var urls []string
	for _, c := range h.sender.calls {
		urls = append(urls, c.url)
	}
	return urls
}

func assertDelivery(
	t *testing.T,
	n db.Notification,
	status string,
	attempts int64,
	nextAttempt string,
	lastError string,
) {
	t.Helper()
	if n.Status != status || n.Attempts != attempts || n.NextAttemptAt.String != nextAttempt ||
		n.LastError.String != lastError {
		t.Errorf("notification = status %q, attempts %d, next attempt %q, last error %q; want %q, %d, %q, %q",
			n.Status, n.Attempts, n.NextAttemptAt.String, n.LastError.String, status, attempts, nextAttempt, lastError)
	}
}

func TestDeliverDueSendsToEveryDefaultURL(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a\n\n  generic+https://example.com/hook  \r\n")
	m := h.createMonitor("")
	id := h.insertPending(m)

	h.deliverDue()

	msg := Message{
		Title: "Gold Pro: in stock",
		Body:  "The Gold Pro is in stock.",
		Page:  goldProPage,
		App:   appURL + "/monitors/" + itoa(m),
	}
	want := []sendCall{{"ntfy://ntfy.sh/a", msg}, {"generic+https://example.com/hook", msg}}
	if !slices.Equal(h.sender.calls, want) {
		t.Errorf("sent %v, want %v", h.sender.calls, want)
	}
	assertDelivery(t, h.get(id), "sent", 1, "", "")
	if got := h.notificationEvents(); !slices.Equal(got, []int64{m}) {
		t.Errorf("notification events for monitors %v, want [%d]", got, m)
	}
}

func TestDeliverDueOverrideReplacesTheDefaults(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/default")
	m := h.createMonitor("ntfy://ntfy.sh/override-1\nntfy://ntfy.sh/override-2")
	h.insertPending(m)

	h.deliverDue()

	if got, want := h.sentURLs(), []string{
		"ntfy://ntfy.sh/override-1",
		"ntfy://ntfy.sh/override-2",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Errorf("sent to %v, want %v", got, want)
	}
}

func TestDeliverDueBudgetNotificationUsesTheDefaults(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/default")
	h.createMonitor("ntfy://ntfy.sh/override")
	id := h.insertPending(0)

	h.deliverDue()

	if got, want := h.sentURLs(), []string{"ntfy://ntfy.sh/default"}; !slices.Equal(got, want) {
		t.Errorf("sent to %v, want %v", got, want)
	}
	// It isn't about one monitor, so it links to no page.
	if msg := h.sender.calls[0].msg; msg.Page != "" || msg.App != "" {
		t.Errorf("budget alert links to page %q and app %q, want neither", msg.Page, msg.App)
	}
	assertDelivery(t, h.get(id), "sent", 1, "", "")
	if got := h.notificationEvents(); !slices.Equal(got, []int64{0}) {
		t.Errorf("notification events for monitors %v, want [0]", got)
	}
}

func TestDeliverDueSendsToTheOwnersDefaults(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/local")
	ann := h.addUser("ann@example.com", "ntfy://ntfy.sh/ann")
	id := h.insertPending(h.createOwnedMonitor(ann, ""))

	h.deliverDue()

	if got, want := h.sentURLs(), []string{"ntfy://ntfy.sh/ann"}; !slices.Equal(got, want) {
		t.Errorf("sent to %v, want only the owner's %v", got, want)
	}
	assertDelivery(t, h.get(id), "sent", 1, "", "")
}

// The local user stands for whoever set the app up, so it gets the budget notifications too, once each URL.
func TestDeliverDueSendsBudgetNotificationsToTheAdminsAndTheLocalUser(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/local\nntfy://ntfy.sh/shared")
	h.addUser(adminEmail, "ntfy://ntfy.sh/admin\nntfy://ntfy.sh/shared")
	h.addUser("bob@example.com", "ntfy://ntfy.sh/bob")
	h.insertPending(0)

	h.deliverDue()

	got := h.sentURLs()
	slices.Sort(got)
	if want := []string{"ntfy://ntfy.sh/admin", "ntfy://ntfy.sh/local", "ntfy://ntfy.sh/shared"}; !slices.Equal(
		got, want) {
		t.Errorf("sent to %v, want %v", got, want)
	}
}

func TestDeliverDueWithoutURLsFails(t *testing.T) {
	h := newHarness(t)
	m := h.createMonitor("")
	id := h.insertPending(m)

	h.deliverDue()

	if len(h.sender.calls) != 0 {
		t.Errorf("sent %v, want nothing", h.sender.calls)
	}
	assertDelivery(t, h.get(id), "failed", 0, "", "no notification URL is configured")
	if got := h.notificationEvents(); !slices.Equal(got, []int64{m}) {
		t.Errorf("notification events for monitors %v, want [%d]", got, m)
	}
}

func TestDeliverDueNeverSendsMutedRows(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a")
	m := h.createMonitor("")
	id := h.insert(m, "muted", sql.NullString{})

	h.deliverDue()
	h.clock.t = t0.Add(24 * time.Hour)
	h.deliverDue()

	if len(h.sender.calls) != 0 {
		t.Errorf("sent %v, want nothing", h.sender.calls)
	}
	assertDelivery(t, h.get(id), "muted", 0, "", "")
}

func TestDeliverDueTreatsNoNextAttemptAsDue(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a")
	id := h.insert(h.createMonitor(""), "pending", sql.NullString{})

	h.deliverDue()

	assertDelivery(t, h.get(id), "sent", 1, "", "")
}

func TestDeliverDueRetriesAfter1m5m30m2hThenFails(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a")
	h.sender.failing = map[string]error{"ntfy://ntfy.sh/a": errors.New("boom")}
	id := h.insertPending(h.createMonitor(""))

	h.deliverDue()
	for i, delay := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour} {
		next := h.clock.t.Add(delay)
		assertDelivery(t, h.get(id), "pending", int64(i+1), ts(next), "ntfy://ntfy.sh/***: boom")

		h.clock.t = next.Add(-time.Second)
		h.deliverDue()
		if len(h.sender.calls) != i+1 {
			t.Fatalf("after attempt %d, a second before the retry: %d sends, want %d", i+1, len(h.sender.calls), i+1)
		}

		h.clock.t = next
		h.deliverDue()
	}

	assertDelivery(t, h.get(id), "failed", 5, "", "ntfy://ntfy.sh/***: boom")
	h.clock.t = h.clock.t.Add(24 * time.Hour)
	h.deliverDue()
	if len(h.sender.calls) != 5 {
		t.Errorf("%d sends, want 5: the first and four retries", len(h.sender.calls))
	}
}

func TestDeliverDueRetrySucceeds(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a")
	h.sender.failing = map[string]error{"ntfy://ntfy.sh/a": errors.New("boom")}
	id := h.insertPending(h.createMonitor(""))
	h.deliverDue()

	h.sender.failing = nil
	h.clock.t = t0.Add(time.Minute)
	h.deliverDue()

	assertDelivery(t, h.get(id), "sent", 2, "", "")
}

func TestDeliverDueRetriesWhenAnyTargetFails(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/good\nntfy://ntfy.sh/bad")
	h.sender.failing = map[string]error{"ntfy://ntfy.sh/bad": errors.New("boom")}
	id := h.insertPending(h.createMonitor(""))

	h.deliverDue()

	if got, want := h.sentURLs(), []string{"ntfy://ntfy.sh/good", "ntfy://ntfy.sh/bad"}; !slices.Equal(got, want) {
		t.Errorf("sent to %v, want %v", got, want)
	}
	assertDelivery(t, h.get(id), "pending", 1, ts(t0.Add(time.Minute)), "ntfy://ntfy.sh/***: boom")
}

func TestDeliverDueStoresTheErrorRedacted(t *testing.T) {
	h := newHarness(t)
	url := "slack://hook:T0-B0-SECRET@webhook"
	h.setDefaults(url)
	h.sender.failing = map[string]error{
		url: errors.New(`failed to send slack notification: failed to invoke webhook: ` +
			`Post "https://hooks.slack.com/services/T0/B0/SECRET": dial tcp: lookup hooks.slack.com: no such host`),
	}
	id := h.insertPending(h.createMonitor(""))

	h.deliverDue()

	want := `slack://***@webhook/***: failed to send slack notification: failed to invoke webhook: ` +
		`Post "https://hooks.slack.com/***": dial tcp: lookup hooks.slack.com: no such host`
	if got := h.get(id).LastError.String; got != want {
		t.Errorf("last error =\n%s\nwant\n%s", got, want)
	}
}

func TestDeliverDueResumesAfterRestart(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a")
	h.sender.failing = map[string]error{"ntfy://ntfy.sh/a": errors.New("boom")}
	id := h.insertPending(h.createMonitor(""))
	h.deliverDue()

	h.restart()
	h.sender.failing = nil
	h.clock.t = t0.Add(time.Minute)
	h.deliverDue()

	if len(h.sender.calls) != 2 {
		t.Errorf("%d sends, want 2: one before the restart and the retry after it", len(h.sender.calls))
	}
	assertDelivery(t, h.get(id), "sent", 2, "", "")
}

func TestDeliverDueDeliversRowsCreatedBeforeStart(t *testing.T) {
	h := newHarness(t)
	h.setDefaults("ntfy://ntfy.sh/a")
	id := h.insertPending(h.createMonitor(""))

	h.restart()
	h.deliverDue()

	assertDelivery(t, h.get(id), "sent", 1, "", "")
}

func TestSendTestDeliversOnceWithoutARow(t *testing.T) {
	h := newHarness(t)

	if err := h.n.SendTest(context.Background(), "ntfy://ntfy.sh/a"); err != nil {
		t.Fatalf("SendTest: %v", err)
	}

	if len(h.sender.calls) != 1 || h.sender.calls[0].url != "ntfy://ntfy.sh/a" ||
		!strings.Contains(h.sender.calls[0].msg.Body, "Test from your website monitor") {
		t.Errorf("sent %v, want one test message to ntfy://ntfy.sh/a", h.sender.calls)
	}
	// A fresh store numbers its first row 1, so no row 1 means no row at all.
	if _, err := h.store.Q().GetNotification(context.Background(), 1); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("GetNotification(1) after SendTest: %v, want sql.ErrNoRows", err)
	}
	if got := h.notificationEvents(); len(got) != 0 {
		t.Errorf("notification events %v, want none", got)
	}
}

func TestSendTestReturnsTheErrorRedacted(t *testing.T) {
	h := newHarness(t)
	url := "slack://hook:T0-B0-SECRET@webhook"
	h.sender.failing = map[string]error{url: errors.New(`Post "https://hooks.slack.com/services/T0/B0/SECRET": EOF`)}

	err := h.n.SendTest(context.Background(), url)

	if err == nil || err.Error() != `Post "https://hooks.slack.com/***": EOF` {
		t.Errorf("SendTest = %v, want the redacted error", err)
	}
	h.clock.t = t0.Add(3 * time.Hour)
	h.setDefaults(url)
	h.deliverDue()
	if len(h.sender.calls) != 1 {
		t.Errorf("%d sends, want 1: a test is never retried", len(h.sender.calls))
	}
}

func TestCheckBudgetInsertsOneNotificationPerCrossing(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if _, err := h.ledger.Record(ctx, nil, nil, []spend.Attempt{{Model: "claude-opus-5-5", CostUSD: 8.5}}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	if err := h.n.CheckBudget(ctx); err != nil {
		t.Fatalf("CheckBudget: %v", err)
	}
	if err := h.n.CheckBudget(ctx); err != nil {
		t.Fatalf("CheckBudget again: %v", err)
	}

	due, err := h.store.Q().ListDueNotifications(ctx, ts(t0))
	if err != nil {
		t.Fatalf("ListDueNotifications: %v", err)
	}
	if len(due) != 1 {
		t.Fatalf("%d notifications, want 1: %v", len(due), due)
	}
	n := due[0]
	if n.Kind != "budget" || n.MonitorID.Valid || n.Status != "pending" || n.Title != "AI budget 80% used" ||
		!strings.Contains(n.Message, "$8.50 of $10.00") {
		t.Errorf(
			"notification = %+v, want a pending budget one titled \"AI budget 80%% used\" with \"$8.50 of $10.00\"",
			n,
		)
	}
	if got := h.notificationEvents(); !slices.Equal(got, []int64{0}) {
		t.Errorf("notification events for monitors %v, want [0]", got)
	}
}
