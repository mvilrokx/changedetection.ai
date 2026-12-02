package app

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"

	"changedetection/internal/proxy"
)

// Config is the app's environment.
type Config struct {
	// Port is the port the app listens on inside its container.
	Port int
	// PublicPort is the port the person's browser uses, which the allowed Host values carry.
	PublicPort int
	// DataDir holds monitor.db and screenshots/.
	DataDir string
	// BrowserCDP is the browser container's CDP forwarder, as host:port.
	BrowserCDP string
	// SandboxCIDR is the sandbox network, whose connections the UI drops.
	SandboxCIDR netip.Prefix
	// APIKey is empty when AI features are off.
	APIKey string
	// MonitorAllowCIDRs (MONITOR_ALLOW_CIDRS) lets new monitors watch hosts in these private ranges. Only the
	// end-to-end test sets it, like the proxy's PROXY_ALLOW_CIDRS, so a monitor can watch its test page.
	MonitorAllowCIDRs []netip.Prefix
}

// ConfigFromEnv reads the Config from environment variables through getenv, such as [os.Getenv].
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{DataDir: "/data", BrowserCDP: "browser:9223", APIKey: getenv("ANTHROPIC_API_KEY")}
	var err error
	if cfg.Port, err = port(getenv, "PORT", "9999"); err != nil {
		return Config{}, err
	}
	if cfg.PublicPort, err = port(getenv, "PUBLIC_PORT", strconv.Itoa(cfg.Port)); err != nil {
		return Config{}, err
	}
	if v := getenv("DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := getenv("BROWSER_CDP"); v != "" {
		cfg.BrowserCDP = v
	}
	if _, _, err = net.SplitHostPort(cfg.BrowserCDP); err != nil {
		return Config{}, fmt.Errorf("BROWSER_CDP %q: want host:port: %w", cfg.BrowserCDP, err)
	}
	cidr := getenv("SANDBOX_CIDR")
	if cidr == "" {
		cidr = "172.30.0.0/24"
	}
	if cfg.SandboxCIDR, err = netip.ParsePrefix(cidr); err != nil {
		return Config{}, fmt.Errorf("SANDBOX_CIDR %q: %w", cidr, err)
	}
	allow := getenv("MONITOR_ALLOW_CIDRS")
	if cfg.MonitorAllowCIDRs, err = proxy.ParseCIDRs(allow); err != nil {
		return Config{}, fmt.Errorf("MONITOR_ALLOW_CIDRS %q: %w", allow, err)
	}
	return cfg, nil
}

func port(getenv func(string) string, key, fallback string) (int, error) {
	v := getenv(key)
	if v == "" {
		v = fallback
	}
	p, err := strconv.Atoi(v)
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("%s %q: want a port number from 1 to 65535", key, v)
	}
	return p, nil
}
