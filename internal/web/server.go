// Package web is the UI: pages rendered with templ, live updates over Datastar SSE streams, and the person's actions,
// which call the monitor service. It also guards the listener: connections from the sandbox network are dropped, and
// only the app's own Host and same-origin state changes are served.
package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"changedetection/internal/events"
	"changedetection/internal/store/db"
)

// Actions are the person's actions on monitors. *monitor.Service is the real one.
type Actions interface {
	Create(ctx context.Context, question, rawURL string) (int64, error)
	CheckNow(ctx context.Context, id int64) error
	Pause(ctx context.Context, id int64) error
	Resume(ctx context.Context, id int64) error
	ReExplore(ctx context.Context, id int64) error
	EditCondition(ctx context.Context, id int64, condition string) error
	Delete(ctx context.Context, id int64) error
}

// Store is the part of *db.Queries that pages read.
type Store interface {
	ListMonitors(ctx context.Context) ([]db.Monitor, error)
	GetMonitor(ctx context.Context, id int64) (db.Monitor, error)
	ListRecentChecks(ctx context.Context, arg db.ListRecentChecksParams) ([]db.Check, error)
	ListMonitorsWithFailedNotifications(ctx context.Context) ([]int64, error)
	GetSettings(ctx context.Context) (db.Setting, error)
}

// MonthSpender sums the AI spend of a calendar month. *spend.Ledger is the real one.
type MonthSpender interface {
	MonthSpend(ctx context.Context, now time.Time) (float64, error)
}

// Bus tells streams what changed. *events.Bus is the real one.
type Bus interface {
	Subscribe() (<-chan events.Event, func())
}

type Clock interface {
	Now() time.Time
	// NewTicker returns a channel that receives a tick every d, and a func that stops it.
	NewTicker(d time.Duration) (<-chan time.Time, func())
}

type Options struct {
	// PublicPort is the port the person's browser uses, which the Host header carries.
	PublicPort int
	Store      Store
	Spend      MonthSpender
	Actions    Actions
	Bus        Bus
	Health     *Health
	Clock      Clock
}

type Server struct {
	publicPort int
	store      Store
	spend      MonthSpender
	actions    Actions
	bus        Bus
	health     *Health
	clock      Clock
}

func New(o Options) *Server {
	return &Server{
		publicPort: o.PublicPort, store: o.Store, spend: o.Spend, actions: o.Actions, bus: o.Bus, health: o.Health,
		clock: o.Clock,
	}
}

// maxBodyBytes is far above any form the UI sends.
const maxBodyBytes = 64 << 10

// Handler returns the app's routes behind the Host and cross-origin checks.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /static/{file}", serveStatic)
	mux.HandleFunc("GET /{$}", s.dashboard)
	mux.HandleFunc("GET /stream/dashboard", s.dashboardStream)

	mux.HandleFunc("POST /monitors", s.requireAI(s.create))
	mux.HandleFunc("POST /monitors/{id}/check", s.action(Actions.CheckNow))
	mux.HandleFunc("POST /monitors/{id}/pause", s.action(Actions.Pause))
	mux.HandleFunc("POST /monitors/{id}/resume", s.action(Actions.Resume))
	mux.HandleFunc("POST /monitors/{id}/delete", s.action(Actions.Delete))
	mux.HandleFunc("POST /monitors/{id}/reexplore", s.requireAI(s.action(Actions.ReExplore)))
	mux.HandleFunc("POST /monitors/{id}/condition", s.requireAI(s.editCondition))

	// CrossOriginProtection lets safe methods through and checks the rest.
	return hostCheck(s.publicPort, http.NewCrossOriginProtection().Handler(http.MaxBytesHandler(mux, maxBodyBytes)))
}

// Timeouts bound how long a client may take. Streams lift the write deadline for themselves.
type Timeouts struct {
	ReadHeader, Read, Write, Idle time.Duration
}

var DefaultTimeouts = Timeouts{
	ReadHeader: 10 * time.Second,
	Read:       30 * time.Second,
	Write:      30 * time.Second,
	Idle:       2 * time.Minute,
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
