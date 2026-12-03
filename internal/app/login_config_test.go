package app

import (
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"changedetection/internal/auth"
)

// loginEnv is a complete login setting for mode; tests remove or change one key.
func loginEnv(mode string) map[string]string {
	env := map[string]string{
		"LOGIN":        mode,
		"PUBLIC_URL":   "https://Monitor.Example.com:443/",
		"ADMIN_EMAILS": " Admin@Example.com, b@example.com ",
	}
	switch mode {
	case "header":
		env["LOGIN_EMAIL_HEADER"] = "Remote-Email"
		env["TRUSTED_PROXIES"] = "192.168.1.10, 10.0.0.0/24"
	case "oidc":
		env["OIDC_ISSUER"] = "https://auth.example.com"
		env["OIDC_CLIENT_ID"] = "monitor"
		env["OIDC_CLIENT_SECRET"] = "s3cret"
	}
	return env
}

func configFrom(env map[string]string) (Config, error) {
	return ConfigFromEnv(func(k string) string { return env[k] })
}

var wantPublicURL = &url.URL{Scheme: "https", Host: "monitor.example.com"}

func TestConfigReadsHeaderLogin(t *testing.T) {
	cfg, err := configFrom(loginEnv("header"))
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Config{
		Mode: auth.ModeHeader, PublicURL: wantPublicURL, AdminEmails: []string{"admin@example.com", "b@example.com"},
		EmailHeader: "Remote-Email",
		TrustedProxies: []netip.Prefix{
			netip.MustParsePrefix("192.168.1.10/32"), netip.MustParsePrefix("10.0.0.0/24"),
		},
	}
	if !reflect.DeepEqual(cfg.Login, want) || !reflect.DeepEqual(cfg.PublicURL, wantPublicURL) {
		t.Errorf("login = %+v, public URL %v; want %+v and %v", cfg.Login, cfg.PublicURL, want, wantPublicURL)
	}
}

func TestConfigReadsOIDCLogin(t *testing.T) {
	cfg, err := configFrom(loginEnv("oidc"))
	if err != nil {
		t.Fatal(err)
	}
	want := auth.Config{
		Mode: auth.ModeOIDC, PublicURL: wantPublicURL, AdminEmails: []string{"admin@example.com", "b@example.com"},
		Issuer: "https://auth.example.com", ClientID: "monitor", ClientSecret: "s3cret",
	}
	if !reflect.DeepEqual(cfg.Login, want) {
		t.Errorf("login = %+v, want %+v", cfg.Login, want)
	}
}

// A login that is half set up must stop the app, not leave the UI open to everyone.
func TestConfigRejectsAnIncompleteLogin(t *testing.T) {
	for _, tt := range []struct {
		mode, key, value, want string
	}{
		{"oidc", "LOGIN", "sso", "LOGIN"},
		{"oidc", "PUBLIC_URL", "", "PUBLIC_URL"},
		{"header", "PUBLIC_URL", "", "PUBLIC_URL"},
		{"oidc", "ADMIN_EMAILS", "", "ADMIN_EMAILS"},
		{"oidc", "ADMIN_EMAILS", "admin", "ADMIN_EMAILS"},
		{"oidc", "OIDC_ISSUER", "", "OIDC_ISSUER"},
		{"oidc", "OIDC_ISSUER", "auth.example.com", "OIDC_ISSUER"},
		{"oidc", "OIDC_CLIENT_ID", "", "OIDC_CLIENT_ID"},
		{"oidc", "OIDC_CLIENT_SECRET", "", "OIDC_CLIENT_SECRET"},
		{"header", "LOGIN_EMAIL_HEADER", "", "LOGIN_EMAIL_HEADER"},
		{"header", "TRUSTED_PROXIES", "", "TRUSTED_PROXIES"},
		{"header", "TRUSTED_PROXIES", "proxy.lan", "TRUSTED_PROXIES"},
	} {
		env := loginEnv(tt.mode)
		env[tt.key] = tt.value
		if _, err := configFrom(env); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("LOGIN=%s with %s=%q: err %v, want one naming %s", tt.mode, tt.key, tt.value, err, tt.want)
		}
	}
}

func TestConfigRejectsAPublicURLThatIsntAnOrigin(t *testing.T) {
	for _, value := range []string{
		"monitor.example.com", "ftp://monitor.example.com", "https://monitor.example.com/app",
		"https://user@monitor.example.com", "https://monitor.example.com/?x=1", "https://",
	} {
		_, err := configFrom(map[string]string{"PUBLIC_URL": value})
		if err == nil || !strings.Contains(err.Error(), "PUBLIC_URL") {
			t.Errorf("PUBLIC_URL=%q: err %v, want one naming PUBLIC_URL", value, err)
		}
	}
	// Browsers leave out a scheme's default port in the Host header, so the app does too.
	for value, want := range map[string]string{
		"http://monitor.lan:80":        "http://monitor.lan",
		"https://monitor.lan:8443/":    "https://monitor.lan:8443",
		"https://[fd00::5]:443":        "https://[fd00::5]",
		"HTTPS://Monitor.Example.com/": "https://monitor.example.com",
	} {
		cfg, err := configFrom(map[string]string{"PUBLIC_URL": value})
		if err != nil || cfg.PublicURL.String() != want {
			t.Errorf("PUBLIC_URL=%q: %v, %v; want %s", value, cfg.PublicURL, err, want)
		}
	}
}

func TestAlertsLinkToThePublicURLWhenItIsSet(t *testing.T) {
	cfg := Config{PublicPort: 9999, UIHosts: []string{"192.168.1.50"}, PublicURL: wantPublicURL}
	if got := appURL(cfg); got != "https://monitor.example.com" {
		t.Errorf("appURL = %q, want the public URL", got)
	}
}
