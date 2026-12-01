// Command proxy is the egress filter between the browser container and the internet.
package main

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"changedetection/internal/proxy"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(logger); err != nil {
		logger.Error("proxy stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	listen := os.Getenv("PROXY_LISTEN")
	if listen == "" {
		listen = ":3128"
	}
	allow, err := parseCIDRs(os.Getenv("PROXY_ALLOW_CIDRS"))
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr: listen,
		Handler: proxy.New(proxy.Options{
			Resolver:   net.DefaultResolver,
			Dialer:     &net.Dialer{},
			AllowCIDRs: allow,
			Logger:     logger,
		}),
		// Bounds only the request headers, so a client can't hold a connection open by sending them slowly. Tunnels
		// and responses stay unbounded.
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	logger.Info("proxy listening", "addr", listen, "allow_cidrs", allow)
	return srv.ListenAndServe()
}

// parseCIDRs reads PROXY_ALLOW_CIDRS, a comma-separated list that only integration tests set.
func parseCIDRs(s string) ([]netip.Prefix, error) {
	if s == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return nil, fmt.Errorf("PROXY_ALLOW_CIDRS: %w", err)
		}
		out = append(out, prefix)
	}
	return out, nil
}
