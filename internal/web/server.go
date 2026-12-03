// Package web is the UI: pages rendered with templ, live updates over Datastar SSE streams, and the person's actions,
// which call the monitor service. It also guards the listener. Connections from the sandbox network are dropped, and
// only the app's own Host and same-origin state changes are served.
package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"changedetection/internal/auth"
	"changedetection/internal/events"
	"changedetection/internal/store/db"
)

// Actions are the person's actions on monitors. *monitor.Service is the real one. Handlers call them only for the
// person's own monitors.
type Actions interface {
	Create(ctx context.Context, ownerID int64, question, rawURL string) (int64, error)
	Confirm(ctx context.Context, id int64, condition string, intervalMinutes int) error
	Discard(ctx context.Context, id int64) error
	RetryExploration(ctx context.Context, id int64) error
	CancelExploration(ctx context.Context, id int64) error
	CheckNow(ctx context.Context, id int64) error
	Pause(ctx context.Context, id int64) error
	Resume(ctx context.Context, id int64) error
	ReExplore(ctx context.Context, id int64) error
	EditCondition(ctx context.Context, id int64, condition string) error
	UpdateSettings(
		ctx context.Context,
		id int64,
		intervalMinutes int,
		notifyRule string,
		muted bool,
		overrideURLs string,
	) error
	Delete(ctx context.Context, id int64) error
}

// Store is the part of *db.Queries that pages read. Monitors are read only through the Owned queries, so each person
// sees only their own.
type Store interface {
	ListOwnedMonitors(ctx context.Context, ownerID int64) ([]db.Monitor, error)
	GetOwnedMonitor(ctx context.Context, arg db.GetOwnedMonitorParams) (db.Monitor, error)
	ListRecentChecks(ctx context.Context, arg db.ListRecentChecksParams) ([]db.Check, error)
	ListMonitorsWithFailedNotifications(ctx context.Context) ([]int64, error)
	GetSettings(ctx context.Context) (db.Setting, error)
	GetCheck(ctx context.Context, id int64) (db.Check, error)
	ListSteps(ctx context.Context, checkID int64) ([]db.Step, error)
	ListNotableChecks(ctx context.Context, arg db.ListNotableChecksParams) ([]db.Check, error)
	ListUnchangedCheckTimes(ctx context.Context, arg db.ListUnchangedCheckTimesParams) ([]string, error)
	ListMonitorNotifications(ctx context.Context, monitorID sql.NullInt64) ([]db.Notification, error)
	GetCurrentRecipe(ctx context.Context, monitorID int64) (db.Recipe, error)
	UpdateBudget(ctx context.Context, monthlyBudgetUsd float64) error
	GetUser(ctx context.Context, id int64) (db.User, error)
	UpdateUserNotifyURLs(ctx context.Context, arg db.UpdateUserNotifyURLsParams) error
}

// Notifier sends the settings page's test messages. [*notify.Notifier] is the real one; its error is redacted.
type Notifier interface {
	SendTest(ctx context.Context, url string) error
}

// Spender sums the AI spend. *spend.Ledger is the real one.
type Spender interface {
	MonthSpend(ctx context.Context, now time.Time) (float64, error)
	MonitorMonthSpend(ctx context.Context, monitorID int64, now time.Time) (float64, error)
	CheckSpend(ctx context.Context, checkID int64) (float64, error)
}

// Bus tells streams what changed. *events.Bus is the real one.
type Bus interface {
	Subscribe() (<-chan events.Event, func())
}

// Release is the build's version, and the newest release when it's newer. *release.Checker is the real one.
type Release interface {
	Version() string
	Newer() string
}

type Clock interface {
	Now() time.Time
	// NewTicker returns a channel that receives a tick every d, and a func that stops it.
	NewTicker(d time.Duration) (<-chan time.Time, func())
}

type Options struct {
	// PublicPort is the port the person's browser uses, which the Host header carries.
	PublicPort int
	// UIHosts are more names or addresses the UI answers to on PublicPort, besides localhost and 127.0.0.1.
	UIHosts []string
	// PublicURL, when set, is where people open the app through a reverse proxy. The UI answers to its host too.
	PublicURL *url.URL
	// Login says who sends each request.
	Login   *auth.Authenticator
	Store   Store
	Spend   Spender
	Actions Actions
	Bus     Bus
	Health  *Health
	Clock   Clock
	// ScreenshotDir is the only directory screenshots are served from.
	ScreenshotDir string
	Notifier      Notifier
	Release       Release
	Logger        *slog.Logger
}

type Server struct {
	publicPort    int
	uiHosts       []string
	publicURL     *url.URL
	login         *auth.Authenticator
	store         Store
	spend         Spender
	actions       Actions
	bus           Bus
	health        *Health
	clock         Clock
	screenshotDir string
	notifier      Notifier
	release       Release
	log           *slog.Logger
}

func New(o Options) *Server {
	return &Server{
		publicPort:    o.PublicPort,
		uiHosts:       o.UIHosts,
		publicURL:     o.PublicURL,
		login:         o.Login,
		store:         o.Store,
		spend:         o.Spend,
		actions:       o.Actions,
		bus:           o.Bus,
		health:        o.Health,
		clock:         o.Clock,
		screenshotDir: o.ScreenshotDir,
		notifier:      o.Notifier,
		release:       o.Release,
		log:           o.Logger,
	}
}

// maxBodyBytes is far above any form the UI sends.
const maxBodyBytes = 64 << 10

// route is a pattern of the mux and its handler.
type route struct {
	pattern string
	handler http.HandlerFunc
}

// routes are the UI's routes. A route about one monitor, with {id} in its path, runs only for the person's own
// monitor: Handler checks that for each of them.
func (s *Server) routes() []route {
	return []route{
		{"GET /static/{path...}", serveStatic},
		{"GET /{$}", s.dashboard},
		{"GET /stream/dashboard", s.dashboardStream},
		{"GET /monitors/new", s.newMonitor},
		{"GET /monitors/{id}", s.monitorPage},
		{"GET /monitors/{id}/screenshot", s.screenshot},
		{"GET /stream/monitors/{id}", s.monitorStream},
		{"GET /settings", s.settingsPage},
		{"POST /settings", s.saveSettings},
		{"POST /settings/test", s.sendTest},

		{"POST /monitors", s.requireAI(s.create)},
		{"POST /monitors/{id}/confirm", s.confirm},
		{"POST /monitors/{id}/discard", s.action(Actions.Discard)},
		{"POST /monitors/{id}/retry", s.requireAI(s.action(Actions.RetryExploration))},
		{"POST /monitors/{id}/cancel", s.action(Actions.CancelExploration)},
		{"POST /monitors/{id}/settings", s.updateMonitorSettings},
		{"POST /monitors/{id}/check", s.action(Actions.CheckNow)},
		{"POST /monitors/{id}/pause", s.action(Actions.Pause)},
		{"POST /monitors/{id}/resume", s.action(Actions.Resume)},
		{"POST /monitors/{id}/delete", s.action(Actions.Delete)},
		{"POST /monitors/{id}/reexplore", s.requireAI(s.action(Actions.ReExplore))},
		{"POST /monitors/{id}/condition", s.requireAI(s.editCondition)},

		{"GET /auth/login", s.startLogin},
		{"GET /auth/callback", s.finishLogin},
		{"POST /auth/logout", s.logout},
		{"GET /auth/logged-out", s.loggedOut},
	}
}

// Handler returns the app's routes behind the Host, cross-origin and login checks, with the security headers on every
// response.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, r := range s.routes() {
		h := r.handler
		if strings.Contains(r.pattern, "{id}") {
			h = s.owned(h)
		}
		mux.HandleFunc(r.pattern, h)
	}
	// CrossOriginProtection lets safe methods through and checks the rest.
	return securityHeaders(
		hostCheck(
			s.publicPort,
			s.uiHosts,
			s.publicURL,
			http.NewCrossOriginProtection().Handler(http.MaxBytesHandler(s.withLogin(mux), maxBodyBytes)),
		),
	)
}

// Timeouts bound how long a client may take. Streams lift the write deadline for themselves.
type Timeouts struct {
	ReadHeader, Read, Write, Idle time.Duration
}

const (
	defaultReadHeaderTimeout = 10 * time.Second
	defaultReadTimeout       = 30 * time.Second
	defaultWriteTimeout      = 30 * time.Second
	defaultIdleTimeout       = 2 * time.Minute
)

var DefaultTimeouts = Timeouts{
	ReadHeader: defaultReadHeaderTimeout,
	Read:       defaultReadTimeout,
	Write:      defaultWriteTimeout,
	Idle:       defaultIdleTimeout,
}

const shutdownTimeout = 10 * time.Second

// Serve serves h on l until ctx is done, then shuts the server down. Every request's context ends with ctx, so open
// streams return and don't hold up the shutdown.
func Serve(ctx context.Context, l net.Listener, h http.Handler, t Timeouts) error {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: t.ReadHeader,
		ReadTimeout:       t.Read,
		WriteTimeout:      t.Write,
		IdleTimeout:       t.Idle,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(l) }()
	select {
	case err := <-served:
		return fmt.Errorf("web: serve: %w", err)
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("web: shut down: %w", err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("web: serve: %w", err)
	}
	return nil
}
