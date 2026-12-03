package app

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"changedetection/internal/auth"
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
	// UIHosts (UI_HOSTS) are more names or addresses that the UI answers to on PublicPort. An LXC install sets the
	// container's own. localhost and 127.0.0.1 always work.
	UIHosts []string
	// PublicURL (PUBLIC_URL) is where people open the app through a reverse proxy, such as
	// https://monitor.example.com. The UI answers to it, and alerts link to it. Login needs it.
	PublicURL *url.URL
	// Login is how people log in: LOGIN and the settings for its mode.
	Login auth.Config
}

// hostName is a DNS name: dot-separated labels of letters, digits and inner hyphens.
var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*$`)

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
	if cfg.UIHosts, err = uiHosts(getenv("UI_HOSTS")); err != nil {
		return Config{}, err
	}
	if v := getenv("PUBLIC_URL"); v != "" {
		if cfg.PublicURL, err = publicURL(v); err != nil {
			return Config{}, err
		}
	}
	if cfg.Login, err = loginConfig(getenv, cfg.PublicURL); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// defaultPorts are the ports browsers leave out of the Host header, by scheme. They are also the schemes PUBLIC_URL and
// OIDC_ISSUER may have.
var defaultPorts = map[string]string{"http": "80", "https": "443"}

// publicURL reads PUBLIC_URL: a scheme and a host, with nothing after them. It drops the scheme's default port, as
// browsers do in the Host header.
func publicURL(v string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(v))
	bad := func(why string) error {
		return fmt.Errorf("PUBLIC_URL %q: %s; want an address such as https://monitor.example.com", v, why)
	}
	if err != nil {
		return nil, bad(err.Error())
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch {
	case defaultPorts[u.Scheme] == "":
		return nil, bad("it must start with https:// or http://")
	case u.Hostname() == "":
		return nil, bad("it has no host")
	case u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "":
		return nil, bad("the app must be at the root of its address, with nothing after the host")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" && p != defaultPorts[u.Scheme] {
		host += ":" + p
	}
	return &url.URL{Scheme: u.Scheme, Host: host}, nil
}

// loginConfig reads LOGIN and the settings its mode needs. Any of them missing stops the app, since a login that is
// half set up would leave the UI open.
func loginConfig(getenv func(string) string, public *url.URL) (auth.Config, error) {
	mode := auth.Mode(strings.ToLower(strings.TrimSpace(getenv("LOGIN"))))
	switch mode {
	case "", auth.ModeOff:
		return auth.Config{Mode: auth.ModeOff}, nil
	case auth.ModeHeader, auth.ModeOIDC:
	default:
		return auth.Config{}, fmt.Errorf("LOGIN %q: want off, header or oidc", mode)
	}
	if public == nil {
		return auth.Config{}, fmt.Errorf("LOGIN=%s needs PUBLIC_URL, the address people open the app at", mode)
	}
	admins, err := adminEmails(getenv("ADMIN_EMAILS"))
	if err != nil {
		return auth.Config{}, err
	}
	if len(admins) == 0 {
		return auth.Config{}, fmt.Errorf("LOGIN=%s needs ADMIN_EMAILS, the people who may change the budget", mode)
	}
	cfg := auth.Config{Mode: mode, PublicURL: public, AdminEmails: admins}
	// values reads the settings keys name, which must all be set, in order.
	values := func(keys ...string) ([]string, error) {
		vs := make([]string, len(keys))
		for i, key := range keys {
			if vs[i] = strings.TrimSpace(getenv(key)); vs[i] == "" {
				return nil, fmt.Errorf("LOGIN=%s needs %s", mode, key)
			}
		}
		return vs, nil
	}
	var vs []string
	if mode == auth.ModeHeader {
		if vs, err = values("LOGIN_EMAIL_HEADER", "TRUSTED_PROXIES"); err != nil {
			return auth.Config{}, err
		}
		cfg.EmailHeader = vs[0]
		cfg.TrustedProxies, err = trustedProxies(vs[1])
		return cfg, err
	}
	if vs, err = values("OIDC_ISSUER", "OIDC_CLIENT_ID", "OIDC_CLIENT_SECRET"); err != nil {
		return auth.Config{}, err
	}
	cfg.Issuer, cfg.ClientID, cfg.ClientSecret = vs[0], vs[1], vs[2]
	if u, err := url.Parse(cfg.Issuer); err != nil || defaultPorts[u.Scheme] == "" || u.Host == "" {
		return auth.Config{}, fmt.Errorf("OIDC_ISSUER %q: want the login server's address, such as "+
			"https://auth.example.com", cfg.Issuer)
	}
	return cfg, nil
}

// adminEmails reads ADMIN_EMAILS: email addresses, separated by commas.
func adminEmails(list string) ([]string, error) {
	var out []string
	for e := range strings.SplitSeq(list, ",") {
		if strings.TrimSpace(e) == "" {
			continue
		}
		email, ok := auth.NormalEmail(e)
		if !ok {
			return nil, fmt.Errorf("ADMIN_EMAILS %q: want email addresses, separated by commas", e)
		}
		out = append(out, email)
	}
	return out, nil
}

// trustedProxies reads TRUSTED_PROXIES: addresses or ranges, separated by commas.
func trustedProxies(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(list, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if addr, err := netip.ParseAddr(part); err == nil {
			addr = addr.Unmap()
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(part)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXIES %q: want IP addresses or ranges, such as 192.168.1.10 or "+
				"10.0.0.0/24, separated by commas", part)
		}
		out = append(out, prefix.Masked())
	}
	return out, nil
}

// appURL is where alerts link to the app: PUBLIC_URL when it is set. Otherwise it is the first of UI_HOSTS, which
// other devices such as a phone can reach, or localhost without them.
func appURL(cfg Config) string {
	if cfg.PublicURL != nil {
		return cfg.PublicURL.String()
	}
	host := "localhost"
	if len(cfg.UIHosts) > 0 {
		host = cfg.UIHosts[0]
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.PublicPort))
}

func uiHosts(list string) ([]string, error) {
	var hosts []string
	for h := range strings.SplitSeq(list, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if _, err := netip.ParseAddr(h); err != nil && !hostName.MatchString(h) {
			return nil, fmt.Errorf("UI_HOSTS %q: want a host name or an IP address, without a port or brackets", h)
		}
		hosts = append(hosts, h)
	}
	return hosts, nil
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
