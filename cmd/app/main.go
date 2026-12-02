// Command app is the website monitor. It contains the web UI on PORT (default 9999), the scheduler, the exploration
// agent, the judge and notifications, with SQLite in DATA_DIR. See internal/app for the environment it reads.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"changedetection/internal/app"
)

// An invalid configuration exits with 2, so it can be told apart from a failure while running.
const exitBadConfig = 2

func main() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	// Libraries that log through the log package or slog's default, such as the UI server's error log, write through
	// the same handler.
	slog.SetDefault(logger)
	os.Exit(run(logger))
}

func run(logger *slog.Logger) int {
	cfg, err := app.ConfigFromEnv(os.Getenv)
	if err != nil {
		logger.Error("app: invalid configuration", "err", err)
		return exitBadConfig
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg, logger); err != nil {
		logger.ErrorContext(ctx, "app: exiting", "err", err)
		return 1
	}
	return 0
}
