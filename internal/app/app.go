// Package app assembles the services and runs them: the scheduler, notification delivery, the browser watch and the
// web UI. Start-up problems other than the database show as banners in the UI, never as a crash.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"changedetection/internal/agent"
	"changedetection/internal/auth"
	"changedetection/internal/browser"
	"changedetection/internal/events"
	"changedetection/internal/judge"
	"changedetection/internal/monitor"
	"changedetection/internal/notify"
	"changedetection/internal/release"
	"changedetection/internal/scheduler"
	"changedetection/internal/spend"
	"changedetection/internal/store"
	"changedetection/internal/web"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"golang.org/x/sync/errgroup"
)

// How often to deliver due notifications, how the browser is watched, and where to ask for the newest release. Tests
// shorten the browser's, and ask a stand-in for GitHub.
var (
	deliverEvery = 15 * time.Second
	// browserWait is how long one try to connect may take.
	browserWait = 10 * time.Second
	// browserRetry is the pause after a failed try to connect, and browserRecheck the pause after a good one.
	browserRetry   = 5 * time.Second
	browserRecheck = 30 * time.Second
	// releaseCheckEvery is how often to ask GitHub whether a newer release exists.
	releaseCheckEvery = 24 * time.Hour
	releaseURL        = release.LatestURL
	// loginServerTimeout bounds each request to the OpenID Connect server.
	loginServerTimeout = 10 * time.Second
)

// Run runs the app until ctx is done, then shuts it down and returns nil. It returns an error if the database can't
// be opened or migrated, or if the UI's port can't be listened on. It also returns one if a service fails. Every
// service logs to logger.
func Run(ctx context.Context, cfg Config, logger *slog.Logger) error {
	screenshots := filepath.Join(cfg.DataDir, "screenshots")
	if err := os.MkdirAll(screenshots, 0o750); err != nil {
		return fmt.Errorf("app: create the data directory: %w", err)
	}
	dbPath := filepath.Join(cfg.DataDir, "monitor.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		return fmt.Errorf("app: open and migrate the database %s; fix or restore it, then start again: %w", dbPath, err)
	}
	defer func() {
		if closeErr := st.Close(); closeErr != nil {
			logger.ErrorContext(ctx, "app: close the database", "err", closeErr)
		}
	}()

	health := web.NewHealth(cfg.APIKey != "")
	bus := events.New()
	clock := scheduler.SystemClock{}
	ledger := spend.NewLedger(st, time.Now, bus, logger)
	budget := spend.NewGate(ledger, time.Now)

	// The judge and the explorer ask the gate before every call. So without a key they fail at once, with a reason,
	// instead of each sending a request that the API refuses.
	var aiGate interface {
		Allow(ctx context.Context, worstCaseUSD float64) error
	} = budget
	if cfg.APIKey == "" {
		aiGate = noKeyGate{}
		logger.ErrorContext(ctx, "app: ANTHROPIC_API_KEY isn't set, so AI features are off; routine checks still run")
	}
	client := anthropic.NewClient(option.WithAPIKey(cfg.APIKey))

	br := browser.New(ctx, cfg.BrowserCDP)
	explorer := agent.NewExplorer(agent.Config{
		Client:        client,
		Browser:       br,
		Gate:          aiGate,
		Ledger:        ledger,
		Steps:         agent.NewStepLog(st, time.Now),
		Events:        bus,
		ScreenshotDir: screenshots,
		Out:           lineLogger{log: logger},
		Now:           time.Now,
	})
	notifier := notify.New(st, bus, notify.ShoutrrrSender{}, budget, ledger, clock, appURL(cfg), cfg.Login.AdminEmails)
	sched := scheduler.New(br, st.Q(), notifier, clock, logger)
	runner := monitor.BrowserRunner{Browser: br, Logger: logger}
	svc := monitor.New(st, bus, runner, judge.New(client, aiGate, ledger), explorer, sched,
		net.DefaultResolver, clock, monitor.RandomJitter)
	if len(cfg.MonitorAllowCIDRs) > 0 {
		logger.WarnContext(ctx,
			"app: MONITOR_ALLOW_CIDRS is set, so monitors may watch private hosts; it is for tests only",
			"cidrs", cfg.MonitorAllowCIDRs)
		svc.AllowCIDRs(cfg.MonitorAllowCIDRs)
	}
	releases := release.NewChecker(releaseURL, logger)
	login := auth.New(cfg.Login, st.Q(), &http.Client{Timeout: loginServerTimeout}, time.Now, logger)
	if cfg.Login.PublicURL != nil && cfg.Login.PublicURL.Scheme == "http" {
		logger.WarnContext(
			ctx,
			"app: PUBLIC_URL isn't HTTPS, so logins and their cookies cross the network unencrypted",
		)
	}
	ui := web.New(web.Options{
		PublicPort:    cfg.PublicPort,
		UIHosts:       cfg.UIHosts,
		PublicURL:     cfg.PublicURL,
		Login:         login,
		Store:         st.Q(),
		Spend:         ledger,
		Actions:       svc,
		Bus:           bus,
		Health:        health,
		Clock:         clock,
		ScreenshotDir: screenshots,
		Notifier:      notifier,
		Release:       releases,
		Logger:        logger,
	})

	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(cfg.Port))
	if err != nil {
		return fmt.Errorf("app: listen for the UI: %w", err)
	}
	logger.InfoContext(ctx, "app: started", "version", release.Version, "port", cfg.Port, "public_port",
		cfg.PublicPort, "data_dir", cfg.DataDir, "browser", cfg.BrowserCDP, "ai", health.AIEnabled(), "login",
		cfg.Login.Mode)

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return web.Serve(ctx, web.FilterListener(l, cfg.SandboxCIDR, logger), ui.Handler(), web.DefaultTimeouts)
	})
	g.Go(func() error { return sched.Run(ctx, svc) })
	g.Go(func() error { return deliver(ctx, notifier, logger) })
	g.Go(func() error { watchBrowser(ctx, br, health, cfg.BrowserCDP, logger); return nil })
	g.Go(func() error { releases.Run(ctx, releaseCheckEvery); return nil })
	err = g.Wait()
	logger.InfoContext(ctx, "app: stopped")
	return err
}

// noKeyGate refuses every model call when the app has no API key. It isn't a used-up budget, which would send a
// notification.
type noKeyGate struct{}

var errNoAPIKey = errors.New("app: AI features are off because ANTHROPIC_API_KEY isn't set")

func (noKeyGate) Allow(context.Context, float64) error { return errNoAPIKey }

// deliver sends due notifications every 15 s. A failed pass is logged and the next one tries again.
func deliver(ctx context.Context, n *notify.Notifier, logger *slog.Logger) error {
	ticker := time.NewTicker(deliverEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := n.DeliverDue(ctx); err != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "app: deliver notifications", "err", err)
			}
		}
	}
}

// watchBrowser keeps health's browser state current. The first connection happens here too, so the app starts while
// the browser container is down and shows a banner until it is up.
func watchBrowser(ctx context.Context, br *browser.Browser, health *web.Health, addr string, logger *slog.Logger) {
	for {
		err := br.WaitHealthy(ctx, browserWait)
		if ctx.Err() != nil {
			return
		}
		was := health.Browser()
		pause := browserRecheck
		if err != nil {
			pause = browserRetry
			health.SetBrowser(web.BrowserUnreachable)
			if was != web.BrowserUnreachable {
				logger.ErrorContext(ctx, "app: the browser isn't reachable; retrying", "addr", addr, "err", err)
			}
		} else {
			health.SetBrowser(web.BrowserConnected)
			if was != web.BrowserConnected {
				logger.InfoContext(ctx, "app: connected to the browser", "addr", addr)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
	}
}

// lineLogger logs each line the explorer prints about its turns and tool calls.
type lineLogger struct {
	log *slog.Logger
}

func (l lineLogger) Write(p []byte) (int, error) {
	for line := range strings.SplitSeq(strings.TrimRight(string(p), "\n"), "\n") {
		l.log.Info("agent", "line", line)
	}
	return len(p), nil
}
