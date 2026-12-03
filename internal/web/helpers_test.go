package web

import (
	"context"
	"database/sql"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"changedetection/internal/auth"
	"changedetection/internal/events"
	"changedetection/internal/notify"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/store/db"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

const testHost = "localhost:9999"

// fakeClock stands still at t. Its tickers tick only when a test calls tick.
type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	tickers []chan time.Time
	// started receives each new ticker's period, so a test can wait until a handler is listening for ticks.
	started chan time.Duration
	stopped int
}

func newFakeClock() *fakeClock { return &fakeClock{t: t0, started: make(chan time.Duration, 16)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) NewTicker(d time.Duration) (<-chan time.Time, func()) {
	ch := make(chan time.Time)
	c.mu.Lock()
	c.tickers = append(c.tickers, ch)
	c.mu.Unlock()
	c.started <- d
	return ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.stopped++
	}
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// tick sends one tick to the newest ticker and waits until it is taken.
func (c *fakeClock) tick(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	ch := c.tickers[len(c.tickers)-1]
	now := c.t
	c.mu.Unlock()
	select {
	case ch <- now:
	case <-time.After(5 * time.Second):
		t.Fatal("nobody took the tick")
	}
}

func (c *fakeClock) stops() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopped
}

// fakeActions records the person's actions and answers them with err.
type fakeActions struct {
	mu    sync.Mutex
	calls []string
	err   error
	newID int64
}

func (f *fakeActions) record(format string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, args...))
	return f.err
}

func (f *fakeActions) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeActions) CheckNow(_ context.Context, id int64) error { return f.record("CheckNow %d", id) }

func (f *fakeActions) Pause(_ context.Context, id int64) error { return f.record("Pause %d", id) }

func (f *fakeActions) Resume(_ context.Context, id int64) error { return f.record("Resume %d", id) }

func (f *fakeActions) Delete(_ context.Context, id int64) error { return f.record("Delete %d", id) }

func (f *fakeActions) ReExplore(_ context.Context, id int64) error {
	return f.record("ReExplore %d", id)
}

func (f *fakeActions) EditCondition(_ context.Context, id int64, condition string) error {
	return f.record("EditCondition %d %q", id, condition)
}

func (f *fakeActions) Create(_ context.Context, ownerID int64, question, rawURL string) (int64, error) {
	return f.newID, f.record("Create %d %q %q", ownerID, question, rawURL)
}

func (f *fakeActions) Confirm(_ context.Context, id int64, condition string, intervalMinutes int) error {
	return f.record("Confirm %d %q %d", id, condition, intervalMinutes)
}

func (f *fakeActions) Discard(_ context.Context, id int64) error { return f.record("Discard %d", id) }

func (f *fakeActions) RetryExploration(_ context.Context, id int64) error {
	return f.record("RetryExploration %d", id)
}

func (f *fakeActions) CancelExploration(_ context.Context, id int64) error {
	return f.record("CancelExploration %d", id)
}

func (f *fakeActions) UpdateSettings(_ context.Context, id int64, intervalMinutes int, notifyRule string, muted bool,
	overrideURLs string,
) error {
	return f.record("UpdateSettings %d %d %q %t %q", id, intervalMinutes, notifyRule, muted, overrideURLs)
}

// recordingBus is the real bus, counting the subscriptions still open.
type recordingBus struct {
	*events.Bus
	mu   sync.Mutex
	open int
}

func (b *recordingBus) Subscribe() (<-chan events.Event, func()) {
	ch, unsubscribe := b.Bus.Subscribe()
	b.mu.Lock()
	b.open++
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			b.open--
			b.mu.Unlock()
		})
		unsubscribe()
	}
}

func (b *recordingBus) subscriptions() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.open
}

// fakeSender records what it sends and answers every send with err.
type fakeSender struct {
	mu   sync.Mutex
	err  error
	urls []string
}

func (f *fakeSender) Send(url string, _ notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.urls = append(f.urls, url)
	return f.err
}

// fakeRelease is the build's version and the newer release, if any.
type fakeRelease struct{ version, newer string }

func (f *fakeRelease) Version() string { return f.version }

func (f *fakeRelease) Newer() string { return f.newer }

func (f *fakeSender) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.urls...)
}

type testEnv struct {
	server *Server
	login  *auth.Authenticator
	// email, when set, is sent in the Remote-Email header, as a login proxy does.
	email       string
	handler     http.Handler
	store       *store.Store
	actions     *fakeActions
	clock       *fakeClock
	bus         *recordingBus
	health      *Health
	ledger      *spend.Ledger
	screenshots string
	// sender is behind the real notifier that sends the settings page's tests.
	sender  *fakeSender
	release *fakeRelease
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	return newEnvWith(t, auth.Config{Mode: auth.ModeOff})
}

// The login settings of the tests with login on. httptest's requests come from 192.0.2.1, the trusted proxy.
const (
	adminEmail = "admin@example.com"
	annEmail   = "ann@example.com"
	publicHost = "monitor.example.com"
)

func headerLogin(t *testing.T) auth.Config {
	t.Helper()
	return auth.Config{
		Mode: auth.ModeHeader, PublicURL: &url.URL{Scheme: "https", Host: publicHost},
		AdminEmails: []string{adminEmail}, EmailHeader: "Remote-Email",
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32")},
	}
}

func oidcLogin(t *testing.T) auth.Config {
	t.Helper()
	return auth.Config{
		Mode: auth.ModeOIDC, PublicURL: &url.URL{Scheme: "https", Host: publicHost},
		AdminEmails: []string{adminEmail}, Issuer: "http://127.0.0.1:1", ClientID: "monitor", ClientSecret: "secret",
	}
}

func newEnvWith(t *testing.T, login auth.Config) *testEnv {
	t.Helper()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	clock := newFakeClock()
	bus := &recordingBus{Bus: events.New()}
	health := NewHealth(true)
	health.SetBrowser(BrowserConnected)
	ledger := spend.NewLedger(st, clock.Now, bus, testLogger(t))
	actions := &fakeActions{}
	screenshots := filepath.Join(t.TempDir(), "screenshots")
	if err := os.Mkdir(screenshots, 0o750); err != nil {
		t.Fatal(err)
	}
	sender := &fakeSender{}
	release := &fakeRelease{version: "v0.2.2"}
	notifier := notify.New(st, bus.Bus, sender, spend.NewGate(ledger, clock.Now), ledger, clock, "", nil)
	authn := auth.New(login, st.Q(), http.DefaultClient, clock.Now, testLogger(t))
	s := New(Options{
		PublicPort: 9999, PublicURL: login.PublicURL, Store: st.Q(), Spend: ledger, Actions: actions, Bus: bus,
		Health: health, Clock: clock, ScreenshotDir: screenshots, Notifier: notifier, Logger: testLogger(t),
		Release: release, Login: authn,
	})
	return &testEnv{
		server: s, login: authn, handler: s.Handler(), store: st, actions: actions, clock: clock, bus: bus,
		health: health, ledger: ledger, screenshots: screenshots, sender: sender, release: release,
	}
}

// doJSON POSTs body as JSON, as Datastar's @post sends its signals.
func (e *testEnv) doJSON(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	e.identify(req)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// do sends a request with the allowed Host and, for a POST, a same-origin fetch header, as Datastar's fetch has.
func (e *testEnv) do(t *testing.T, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Host = testHost
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if method == http.MethodPost {
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	e.identify(req)
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// identify names e.email in the login proxy's header.
func (e *testEnv) identify(req *http.Request) {
	if e.email != "" {
		req.Header.Set("Remote-Email", e.email)
	}
}

// seedMonitor describes a monitor to add to the store.
type seedMonitor struct {
	question, url, site string
	status              string // active, paused, broken, exploring, awaiting_confirmation, exploration_failed
	answer              string
	met                 *bool
	interval            int64
	// condition and intervalReason default to "the condition holds" and "a reason".
	condition, intervalReason string
	stale                     bool
	// checkedAgo is how long before the seed time the last check finished; 0 means no check.
	checkedAgo time.Duration
	// nextCheckIn is how long after the seed time the next check is due; 0 leaves it unset.
	nextCheckIn         time.Duration
	failedNotifications bool
	// owner is the user the monitor belongs to; 0 means the local user.
	owner int64
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

// seed adds m to the store through the same queries the app uses, with times relative to t0, and returns its ID.
func seed(t *testing.T, st *store.Store, m seedMonitor) int64 {
	t.Helper()
	return seedAt(t, st, t0, m)
}

// seedAt is seed with times relative to now.
func seedAt(t *testing.T, st *store.Store, now time.Time, m seedMonitor) int64 {
	t.Helper()
	ctx := context.Background()
	q := st.Q()
	if m.url == "" {
		m.url, m.site = "https://shop.example.com/item", "example.com"
	}
	if m.owner == 0 {
		m.owner = store.LocalUserID
	}
	mon, err := q.CreateMonitor(ctx, db.CreateMonitorParams{
		OwnerID:  m.owner,
		Question: m.question, StartUrl: m.url, Site: m.site, CreatedAt: ts(now.Add(-48 * time.Hour)),
	})
	if err != nil {
		t.Fatalf("CreateMonitor: %v", err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("seed %q: %v", m.question, err)
		}
	}
	if m.condition == "" {
		m.condition = "the condition holds"
	}
	if m.intervalReason == "" {
		m.intervalReason = "a reason"
	}
	if m.status != "exploring" && m.status != "exploration_failed" {
		met := sql.NullBool{}
		if m.met != nil {
			met = sql.NullBool{Bool: *m.met, Valid: true}
		}
		must(q.RecordProposal(ctx, db.RecordProposalParams{
			Condition:        ns(m.condition),
			IntervalMinutes:  sql.NullInt64{Int64: m.interval, Valid: true},
			IntervalReason:   ns(m.intervalReason),
			LastExtract:      ns("an extract"),
			LastAnswer:       sql.NullString{String: m.answer, Valid: m.answer != ""},
			LastConditionMet: met,
			ID:               mon.ID,
		}))
	}
	if m.status != "exploring" && m.status != "exploration_failed" && m.status != "awaiting_confirmation" {
		next := sql.NullString{}
		if m.nextCheckIn != 0 {
			next = ns(ts(now.Add(m.nextCheckIn)))
		}
		must(q.StartMonitoring(ctx, db.StartMonitoringParams{
			Condition:       ns(m.condition),
			IntervalMinutes: sql.NullInt64{Int64: m.interval, Valid: true},
			ActiveSince:     ns(ts(now.Add(-24 * time.Hour))),
			NextCheckAt:     next,
			ID:              mon.ID,
		}))
	}
	switch m.status {
	case "paused":
		must(q.PauseMonitor(ctx, mon.ID))
	case "broken", "exploration_failed":
		must(q.UpdateMonitorStatus(ctx, db.UpdateMonitorStatusParams{Status: m.status, ID: mon.ID}))
	}
	if m.stale {
		must(q.MarkStale(ctx, mon.ID))
	}
	if m.checkedAgo != 0 {
		at := now.Add(-m.checkedAgo)
		c, err := q.InsertCheck(
			ctx,
			db.InsertCheckParams{MonitorID: mon.ID, Kind: "routine", StartedAt: ts(at.Add(-5 * time.Second))},
		)
		must(err)
		must(q.FinishCheckOutcome(ctx, db.FinishCheckOutcomeParams{
			FinishedAt: ns(ts(at)), Outcome: ns("unchanged"), ID: c.ID,
		}))
	}
	if m.failedNotifications {
		_, err := q.InsertNotification(ctx, db.InsertNotificationParams{
			MonitorID: sql.NullInt64{Int64: mon.ID, Valid: true}, Kind: "condition", Title: "t", Message: "m",
			Status: "failed", CreatedAt: ts(now),
		})
		must(err)
	}
	return mon.ID
}

func newRequest(method, path string, body io.Reader) *http.Request {
	return httptest.NewRequest(method, path, body)
}

func record(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

func contextWithCancel(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithCancel(t.Context())
}

// testLogger writes to the test's output, which go test shows only for a failed test or with -v.
func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(t.Output(), nil))
}

// pageText GETs path and returns its HTML with entities decoded, for checking what the person reads.
func pageText(t *testing.T, e *testEnv, path string) string {
	t.Helper()
	rec := e.do(t, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d", path, rec.Code)
	}
	return html.UnescapeString(rec.Body.String())
}
