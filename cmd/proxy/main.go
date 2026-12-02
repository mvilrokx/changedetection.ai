// Command proxy is the egress filter between the browser container and the internet.
package main

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"time"

	"changedetection/internal/proxy"
)

// Bounds only the request headers, so a client can't hold a connection open by sending them slowly. Tunnels and
// responses stay unbounded.
const readHeaderTimeout = 10 * time.Second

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
	allow, err := parseCIDRs("PROXY_ALLOW_CIDRS")
	if err != nil {
		return err
	}
	deny, err := parseCIDRs("PROXY_DENY_CIDRS")
	if err != nil {
		return err
	}
	// Not fatal: behind NAT, as on a laptop, the host has no public address to deny.
	if len(deny) == 0 {
		logger.Warn(
			"PROXY_DENY_CIDRS is empty: if this host has a public IP, set it, or the browser can reach this host's services through the proxy",
		)
	}

	srv := &http.Server{
		Addr: listen,
		Handler: proxy.New(proxy.Options{
			Resolver:   net.DefaultResolver,
			Dialer:     &net.Dialer{},
			AllowCIDRs: allow,
			DenyCIDRs:  deny,
			Logger:     logger,
		}),
		ReadHeaderTimeout: readHeaderTimeout,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	logger.Info("proxy listening", "addr", listen, "allow_cidrs", allow, "deny_cidrs", deny)
	return srv.ListenAndServe()
}

func parseCIDRs(name string) ([]netip.Prefix, error) {
	prefixes, err := proxy.ParseCIDRs(os.Getenv(name))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return prefixes, nil
}
