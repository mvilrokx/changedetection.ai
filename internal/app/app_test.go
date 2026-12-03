package app

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"changedetection/internal/auth"
	"changedetection/internal/spend"
)

func TestConfigFromEnvDefaults(t *testing.T) {
	cfg, err := ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Port: 9999, PublicPort: 9999, DataDir: "/data", BrowserCDP: "browser:9223",
		SandboxCIDR: netip.MustParsePrefix("172.30.0.0/24"), Login: auth.Config{Mode: auth.ModeOff},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("ConfigFromEnv with nothing set = %+v, want %+v", cfg, want)
	}
}

func TestConfigFromEnvReadsEverySetting(t *testing.T) {
	env := map[string]string{
		"PORT":                "8080",
		"PUBLIC_PORT":         "18080",
		"DATA_DIR":            "/tmp/x",
		"BROWSER_CDP":         "10.0.0.2:9223",
		"SANDBOX_CIDR":        "10.9.0.0/16",
		"ANTHROPIC_API_KEY":   "sk-test",
		"MONITOR_ALLOW_CIDRS": "172.30.0.0/24, 10.1.0.0/16",
		"UI_HOSTS":            "192.168.1.50, Website-Monitor,,",
	}
	cfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Port: 8080, PublicPort: 18080, DataDir: "/tmp/x", BrowserCDP: "10.0.0.2:9223",
		SandboxCIDR: netip.MustParsePrefix("10.9.0.0/16"), APIKey: "sk-test",
		MonitorAllowCIDRs: []netip.Prefix{netip.MustParsePrefix("172.30.0.0/24"), netip.MustParsePrefix("10.1.0.0/16")},
		UIHosts:           []string{"192.168.1.50", "website-monitor"},
		Login:             auth.Config{Mode: auth.ModeOff},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("ConfigFromEnv = %+v, want %+v", cfg, want)
	}

	// PUBLIC_PORT follows PORT unless it is set.
	cfg, err = ConfigFromEnv(func(k string) string { return map[string]string{"PORT": "8080"}[k] })
	if err != nil || cfg.PublicPort != 8080 {
		t.Errorf("PORT=8080 alone: PublicPort %d, err %v; want 8080", cfg.PublicPort, err)
	}
}

func TestConfigFromEnvRejectsBadValues(t *testing.T) {
	for key, value := range map[string]string{
		"PORT": "http", "PUBLIC_PORT": "70000", "SANDBOX_CIDR": "172.30.0.1", "BROWSER_CDP": "browser",
		"MONITOR_ALLOW_CIDRS": "172.30.0.0/24,172.30.0.1",
		"UI_HOSTS":            "192.168.1.50:9999",
	} {
		_, err := ConfigFromEnv(func(k string) string { return map[string]string{key: value}[k] })
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%q: err %v, want one naming %s", key, value, err, key)
		}
	}
}

// The UI builds host:port from each entry and PUBLIC_PORT, so an entry must be a bare name or address.
func TestConfigFromEnvRejectsAUIHostThatIsntABareNameOrAddress(t *testing.T) {
	for _, value := range []string{"192.168.1.50:9999", "http://monitor", "monitor/", "my monitor", "[::1]"} {
		_, err := ConfigFromEnv(func(k string) string { return map[string]string{"UI_HOSTS": value}[k] })
		if err == nil || !strings.Contains(err.Error(), "UI_HOSTS") {
			t.Errorf("UI_HOSTS=%q: err %v, want one naming UI_HOSTS", value, err)
		}
	}
	cfg, err := ConfigFromEnv(func(k string) string { return map[string]string{"UI_HOSTS": "fd00::5"}[k] })
	if err != nil || !reflect.DeepEqual(cfg.UIHosts, []string{"fd00::5"}) {
		t.Errorf("UI_HOSTS=fd00::5: UIHosts %q, err %v; want the IPv6 address", cfg.UIHosts, err)
	}
}

func TestWithoutAKeyEveryModelCallIsRefused(t *testing.T) {
	err := noKeyGate{}.Allow(t.Context(), 0.01)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Errorf("Allow without a key = %v, want an error naming ANTHROPIC_API_KEY", err)
	}
	if errors.Is(err, spend.ErrBudgetExhausted) {
		t.Error("a missing key is reported as a used-up budget, which would send budget notifications")
	}
}

// TestMain points the app's release check at a stand-in for GitHub, so that no test reaches the internet.
func TestMain(m *testing.M) {
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://github.com/owner/repo/releases/tag/v0.0.1")
		w.WriteHeader(http.StatusFound)
	}))
	releaseURL = github.URL
	code := m.Run()
	github.Close()
	os.Exit(code)
}

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(t.Output(), nil))
}

// freeAddr returns a local port that nothing listens on now.
func freeAddr(t *testing.T) *net.TCPAddr {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr)
}

// startApp runs the app in the background and returns its base URL and a function that stops it.
func startApp(t *testing.T, cfg Config) (string, func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, cfg, testLogger(t)) }()
	stop := func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Second):
			return errors.New("Run didn't return within 20 s of its context ending")
		}
	}
	return fmt.Sprintf("http://127.0.0.1:%d", cfg.Port), stop
}

// get fetches path with the app's own Host and returns its text with entities decoded.
func get(t *testing.T, baseURL, host, path string) (int, string, error) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, html.UnescapeString(string(body)), err
}

func TestRunStartsWithoutAKeyOrABrowserAndShowsBothBanners(t *testing.T) {
	browserRetry = 50 * time.Millisecond
	browserWait = 100 * time.Millisecond
	port := freeAddr(t).Port
	cfg := Config{
		Port: port, PublicPort: port, DataDir: t.TempDir(), BrowserCDP: freeAddr(t).String(),
		SandboxCIDR: netip.MustParsePrefix("172.30.0.0/24"),
	}
	baseURL, stop := startApp(t, cfg)
	host := fmt.Sprintf("127.0.0.1:%d", port)

	deadline := time.Now().Add(10 * time.Second)
	for {
		status, body, err := get(t, baseURL, host, "/")
		if err == nil && status == http.StatusOK &&
			strings.Contains(body, "AI features are off") && strings.Contains(body, "The browser isn't reachable") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 10 s: status %d, err %v; want 200 with both banners. Body:\n%s", status, err, body)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "monitor.db")); err != nil {
		t.Errorf("the database wasn't created in DATA_DIR: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "screenshots")); err != nil {
		t.Errorf("the screenshot directory wasn't created in DATA_DIR: %v", err)
	}

	if err := stop(); err != nil {
		t.Errorf("Run after SIGTERM = %v, want nil", err)
	}
}

func TestRunFailsOnADatabaseItCantMigrate(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(dir, "monitor.db"),
		[]byte(strings.Repeat("not a database ", 100)),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	port := freeAddr(t).Port
	err := Run(t.Context(), Config{
		Port: port, PublicPort: port, DataDir: dir, BrowserCDP: freeAddr(t).String(),
		SandboxCIDR: netip.MustParsePrefix("172.30.0.0/24"),
	}, testLogger(t))
	if err == nil || !strings.Contains(err.Error(), "migrat") {
		t.Errorf("Run on a file that isn't a database = %v, want an error about the migration", err)
	}
}

func TestAlertsLinkToTheFirstUIHost(t *testing.T) {
	for _, c := range []struct {
		hosts []string
		want  string
	}{
		{[]string{"192.168.1.50", "website-monitor"}, "http://192.168.1.50:8080"},
		{[]string{"fd00::5"}, "http://[fd00::5]:8080"},
		// Without UI_HOSTS, the UI answers only on this machine.
		{nil, "http://localhost:8080"},
	} {
		if got := appURL(Config{PublicPort: 8080, UIHosts: c.hosts}); got != c.want {
			t.Errorf("appURL with UI_HOSTS %v = %q, want %q", c.hosts, got, c.want)
		}
	}
}
