// Command app is the website monitor: the web UI on PORT (default 9999), the scheduler, the exploration agent, the
// judge and notifications, with SQLite in DATA_DIR. See internal/app for the environment it reads.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"changedetection/internal/app"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, nil)))
	os.Exit(run())
}

func run() int {
	cfg, err := app.ConfigFromEnv(os.Getenv)
	if err != nil {
		slog.Error("app: invalid configuration", "err", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, cfg); err != nil {
		slog.Error("app: exiting", "err", err)
		return 1
	}
	return 0
}
