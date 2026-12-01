package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const testTimeout = 5 * time.Second

// fakeResolver answers lookup n with answers[n], so successive lookups of one host can disagree.
type fakeResolver struct {
	answers [][]netip.Addr
	err     error

	mu      sync.Mutex
	lookups []string
}

func resolveTo(addrs ...string) *fakeResolver {
	return &fakeResolver{answers: [][]netip.Addr{parseAddrs(addrs...)}}
}

func parseAddrs(addrs ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

func (r *fakeResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lookups = append(r.lookups, network+" "+host)
	if r.err != nil {
		return nil, r.err
	}
	n := len(r.lookups) - 1
	if n >= len(r.answers) {
		return nil, fmt.Errorf("fake resolver: unexpected lookup %d of %q", n+1, host)
	}
	return r.answers[n], nil
}

func (r *fakeResolver) calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lookups)
}

// fakeDialer records every address it is asked to dial. By default it returns one end of a pipe and hands the other
// end to the test on upstream. With backend set it connects there instead; with err set it fails.
type fakeDialer struct {
	backend  string
	err      error
	upstream chan net.Conn

	mu     sync.Mutex
	dialed []string
}

func newFakeDialer() *fakeDialer {
	return &fakeDialer{upstream: make(chan net.Conn, 8)}
}

func (d *fakeDialer) DialContext(_ context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, network+" "+address)
	d.mu.Unlock()
	switch {
	case d.err != nil:
		return nil, d.err
	case d.backend != "":
		return net.Dial("tcp", d.backend)
	default:
		proxySide, testSide := net.Pipe()
		d.upstream <- testSide
		return proxySide, nil
	}
}

func (d *fakeDialer) calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.dialed)
}

func takeUpstream(t *testing.T, d *fakeDialer) net.Conn {
	t.Helper()
	select {
	case c := <-d.upstream:
		t.Cleanup(func() { c.Close() })
		if err := c.SetDeadline(time.Now().Add(testTimeout)); err != nil {
			t.Fatal(err)
		}
		return c
	case <-time.After(testTimeout):
		t.Fatal("the proxy never dialed upstream")
		return nil
	}
}

// syncBuffer lets the test read logs that the proxy's handler goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func startProxy(t *testing.T, opts Options) (string, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	opts.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	srv := httptest.NewServer(New(opts))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String(), logs
}

// startBackend runs the "public" web server that a fake dialer with backend set connects to.
func startBackend(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

func dialProxy(t *testing.T, proxyAddr string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(testTimeout)); err != nil {
		t.Fatal(err)
	}
	return conn
}

// connect asks the proxy for a tunnel. The returned reader continues with the tunnel's first byte.
func connect(t *testing.T, proxyAddr, target string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	conn := dialProxy(t, proxyAddr)
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return resp, conn, br
}

// send writes a raw request to the proxy and returns its response and body.
func send(t *testing.T, proxyAddr, request string) (*http.Response, string) {
	t.Helper()
	conn := dialProxy(t, proxyAddr)
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

func get(t *testing.T, proxyAddr, rawURL string) (*http.Response, string) {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return send(t, proxyAddr, "GET "+rawURL+" HTTP/1.1\r\nHost: "+u.Host+"\r\n\r\n")
}

func wantStatus(t *testing.T, resp *http.Response, want int) {
	t.Helper()
	if resp.StatusCode != want {
		t.Fatalf("status = %d, want %d", resp.StatusCode, want)
	}
}

func wantDialed(t *testing.T, d *fakeDialer, want ...string) {
	t.Helper()
	if got := d.calls(); !slices.Equal(got, want) {
		t.Errorf("dialed %q, want %q", got, want)
	}
}

func wantLookups(t *testing.T, r *fakeResolver, want ...string) {
	t.Helper()
	if got := r.calls(); !slices.Equal(got, want) {
		t.Errorf("lookups %q, want %q", got, want)
	}
}

// decisions returns the proxy's per-request decision records, in order.
func decisions(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(logs.String()) {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		if _, ok := rec["decision"]; ok {
			out = append(out, rec)
		}
	}
	return out
}

func onlyDecision(t *testing.T, logs *syncBuffer) map[string]any {
	t.Helper()
	ds := decisions(t, logs)
	if len(ds) != 1 {
		t.Fatalf("got %d decisions, want 1; logs:\n%s", len(ds), logs.String())
	}
	return ds[0]
}

func wantFields(t *testing.T, rec map[string]any, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("log %s = %v, want %q (record %v)", k, rec[k], v, rec)
		}
	}
}

func TestConnectTunnelsToTheVettedIP(t *testing.T) {
	resolver := resolveTo("1.1.1.1")
	dialer := newFakeDialer()
	addr, logs := startProxy(t, Options{Resolver: resolver, Dialer: dialer})

	resp, conn, br := connect(t, addr, "example.com:443")
	wantStatus(t, resp, http.StatusOK)
	wantLookups(t, resolver, "ip example.com")
	wantDialed(t, dialer, "tcp 1.1.1.1:443")

	upstream := takeUpstream(t, dialer)
	buf := make([]byte, 4)
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(upstream, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("upstream read %q, %v; want ping", buf, err)
	}
	if _, err := io.WriteString(upstream, "pong"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "pong" {
		t.Fatalf("client read %q, %v; want pong", buf, err)
	}

	wantFields(t, onlyDecision(t, logs), map[string]string{
		"method": "CONNECT", "host": "example.com", "port": "443", "ip": "1.1.1.1", "decision": "allow",
	})
}

func TestRefusesAHostWithAnyNonPublicAddress(t *testing.T) {
	answers := [][]string{
		{"1.1.1.1", "10.0.0.1"},
		{"127.0.0.1"},
		{"::ffff:192.168.1.1"},
	}
	for _, answer := range answers {
		t.Run(strings.Join(answer, ","), func(t *testing.T) {
			for _, method := range []string{http.MethodConnect, http.MethodGet} {
				t.Run(method, func(t *testing.T) {
					dialer := newFakeDialer()
					addr, logs := startProxy(t, Options{Resolver: resolveTo(answer...), Dialer: dialer})

					var resp *http.Response
					if method == http.MethodConnect {
						resp, _, _ = connect(t, addr, "example.com:443")
					} else {
						resp, _ = get(t, addr, "http://example.com/")
					}
					wantStatus(t, resp, http.StatusForbidden)
					wantDialed(t, dialer)
					wantFields(t, onlyDecision(t, logs), map[string]string{"host": "example.com", "decision": "deny"})
				})
			}
		})
	}
}

func TestIPLiteralHostsAreCheckedWithoutALookup(t *testing.T) {
	tests := []struct {
		target string
		status int
		dialed []string
	}{
		{"1.1.1.1:443", http.StatusOK, []string{"tcp 1.1.1.1:443"}},
		{"[::ffff:1.1.1.1]:443", http.StatusOK, []string{"tcp 1.1.1.1:443"}},
		{"[2606:4700::1111]:443", http.StatusOK, []string{"tcp [2606:4700::1111]:443"}},
		{"127.0.0.1:443", http.StatusForbidden, nil},
		{"[::1]:443", http.StatusForbidden, nil},
		{"[::ffff:10.0.0.1]:443", http.StatusForbidden, nil},
		{"169.254.169.254:80", http.StatusForbidden, nil},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			resolver := &fakeResolver{}
			dialer := newFakeDialer()
			addr, logs := startProxy(t, Options{Resolver: resolver, Dialer: dialer})

			resp, _, _ := connect(t, addr, tt.target)
			wantStatus(t, resp, tt.status)
			wantLookups(t, resolver)
			wantDialed(t, dialer, tt.dialed...)
			onlyDecision(t, logs)
		})
	}
}

func TestResolvesOncePerRequestSoRebindingFails(t *testing.T) {
	rebinding := func() *fakeResolver {
		return &fakeResolver{answers: [][]netip.Addr{parseAddrs("1.1.1.1"), parseAddrs("10.0.0.1")}}
	}

	t.Run("CONNECT", func(t *testing.T) {
		resolver := rebinding()
		dialer := newFakeDialer()
		addr, _ := startProxy(t, Options{Resolver: resolver, Dialer: dialer})

		resp, _, _ := connect(t, addr, "rebind.example:443")
		wantStatus(t, resp, http.StatusOK)
		wantLookups(t, resolver, "ip rebind.example")
		wantDialed(t, dialer, "tcp 1.1.1.1:443")

		resp, _, _ = connect(t, addr, "rebind.example:443")
		wantStatus(t, resp, http.StatusForbidden)
		wantLookups(t, resolver, "ip rebind.example", "ip rebind.example")
		wantDialed(t, dialer, "tcp 1.1.1.1:443")
	})

	t.Run("GET", func(t *testing.T) {
		resolver := rebinding()
		dialer := newFakeDialer()
		dialer.backend = startBackend(t, func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "public page")
		})
		addr, _ := startProxy(t, Options{Resolver: resolver, Dialer: dialer})

		resp, body := get(t, addr, "http://rebind.example/")
		wantStatus(t, resp, http.StatusOK)
		if body != "public page" {
			t.Errorf("body = %q, want the backend's page", body)
		}
		wantLookups(t, resolver, "ip rebind.example")
		wantDialed(t, dialer, "tcp 1.1.1.1:80")

		resp, _ = get(t, addr, "http://rebind.example/")
		wantStatus(t, resp, http.StatusForbidden)
		wantLookups(t, resolver, "ip rebind.example", "ip rebind.example")
		wantDialed(t, dialer, "tcp 1.1.1.1:80")
	})
}

func TestRefusesPortsOtherThan80And443(t *testing.T) {
	resolver := resolveTo("1.1.1.1")
	dialer := newFakeDialer()
	addr, logs := startProxy(t, Options{Resolver: resolver, Dialer: dialer})

	resp, _, _ := connect(t, addr, "example.com:22")
	wantStatus(t, resp, http.StatusForbidden)
	resp, _ = get(t, addr, "http://example.com:8080/")
	wantStatus(t, resp, http.StatusForbidden)

	wantLookups(t, resolver)
	wantDialed(t, dialer)
	ds := decisions(t, logs)
	if len(ds) != 2 {
		t.Fatalf("got %d decisions, want 2; logs:\n%s", len(ds), logs.String())
	}
	wantFields(t, ds[0], map[string]string{"method": "CONNECT", "port": "22", "decision": "deny"})
	wantFields(t, ds[1], map[string]string{"method": "GET", "port": "8080", "decision": "deny"})
}

func TestForwardsPlainHTTP(t *testing.T) {
	t.Run("relays the response and drops hop-by-hop and proxy headers", func(t *testing.T) {
		var (
			mu   sync.Mutex
			seen *http.Request
		)
		dialer := newFakeDialer()
		dialer.backend = startBackend(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = r.Clone(context.Background())
			mu.Unlock()
			w.Header().Set("X-Backend", "yes")
			w.WriteHeader(http.StatusTeapot)
			io.WriteString(w, "hello")
		})
		addr, logs := startProxy(t, Options{Resolver: resolveTo("1.1.1.1"), Dialer: dialer})

		resp, body := send(t, addr, "GET http://example.com/page?q=1 HTTP/1.1\r\n"+
			"Host: example.com\r\n"+
			"Proxy-Authorization: Basic dXNlcjpwYXNz\r\n"+
			"Proxy-Connection: keep-alive\r\n"+
			"Connection: keep-alive, X-Hop\r\n"+
			"X-Hop: secret\r\n"+
			"X-End-To-End: kept\r\n"+
			"\r\n")

		wantStatus(t, resp, http.StatusTeapot)
		if body != "hello" || resp.Header.Get("X-Backend") != "yes" {
			t.Errorf("relayed body %q and X-Backend %q, want hello and yes", body, resp.Header.Get("X-Backend"))
		}
		wantDialed(t, dialer, "tcp 1.1.1.1:80")

		mu.Lock()
		defer mu.Unlock()
		if seen.Host != "example.com" || seen.RequestURI != "/page?q=1" {
			t.Errorf("backend got Host %q and URI %q, want example.com and /page?q=1", seen.Host, seen.RequestURI)
		}
		if seen.Header.Get("X-End-To-End") != "kept" {
			t.Errorf("an end-to-end header was dropped: %v", seen.Header)
		}
		for _, name := range []string{"Proxy-Authorization", "Proxy-Connection", "X-Hop"} {
			if v := seen.Header.Values(name); v != nil {
				t.Errorf("backend got %s: %q", name, v)
			}
		}
		// The proxy's own single-use upstream connection says "close"; the client's Connection header stays behind.
		if v := seen.Header.Values("Connection"); !slices.Equal(v, []string{"close"}) {
			t.Errorf("backend got Connection %q, want only the proxy's own [close]", v)
		}

		wantFields(t, onlyDecision(t, logs), map[string]string{
			"method": "GET", "host": "example.com", "port": "80", "ip": "1.1.1.1", "decision": "allow",
		})
	})

	t.Run("relays a redirect instead of following it", func(t *testing.T) {
		var (
			mu       sync.Mutex
			requests []string
		)
		dialer := newFakeDialer()
		dialer.backend = startBackend(t, func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			requests = append(requests, r.URL.Path)
			mu.Unlock()
			http.Redirect(w, r, "/new", http.StatusFound)
		})
		addr, _ := startProxy(t, Options{Resolver: resolveTo("1.1.1.1"), Dialer: dialer})

		resp, _ := get(t, addr, "http://example.com/old")
		wantStatus(t, resp, http.StatusFound)
		if loc := resp.Header.Get("Location"); loc != "/new" {
			t.Errorf("Location = %q, want /new", loc)
		}
		mu.Lock()
		defer mu.Unlock()
		if !slices.Equal(requests, []string{"/old"}) {
			t.Errorf("backend saw %q, want only /old", requests)
		}
	})
}

func TestAllowCIDRsAddOnlyThoseRanges(t *testing.T) {
	allow := []netip.Prefix{netip.MustParsePrefix("172.30.0.0/24")}
	tests := []struct {
		addr   string
		status int
	}{
		{"172.30.0.10", http.StatusOK},
		{"1.1.1.1", http.StatusOK},
		{"172.30.1.10", http.StatusForbidden},
		{"10.0.0.1", http.StatusForbidden},
		{"127.0.0.1", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			dialer := newFakeDialer()
			addr, _ := startProxy(t, Options{Resolver: resolveTo(tt.addr), Dialer: dialer, AllowCIDRs: allow})

			resp, _, _ := connect(t, addr, "testpages.internal:443")
			wantStatus(t, resp, tt.status)
			if tt.status == http.StatusOK {
				wantDialed(t, dialer, "tcp "+tt.addr+":443")
			} else {
				wantDialed(t, dialer)
			}
		})
	}
}

func TestDenyCIDRsWinOverPublicAndAllowCIDRs(t *testing.T) {
	allow := []netip.Prefix{netip.MustParsePrefix("172.30.0.0/24")}
	deny := []netip.Prefix{netip.MustParsePrefix("1.1.1.0/24"), netip.MustParsePrefix("172.30.0.10/32")}
	tests := []struct {
		name   string
		addrs  []string
		denied string // the address the deny reason must name; empty when the request passes the checks
	}{
		{"public address in a deny range", []string{"1.1.1.1"}, "1.1.1.1"},
		{"address in both allow and deny ranges", []string{"172.30.0.10"}, "172.30.0.10"},
		{"one of several answers in a deny range", []string{"8.8.8.8", "1.1.1.1"}, "1.1.1.1"},
		{"public address outside the deny ranges", []string{"8.8.8.8"}, ""},
		{"allowed address outside the deny ranges", []string{"172.30.0.11"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, method := range []string{http.MethodConnect, http.MethodGet} {
				t.Run(method, func(t *testing.T) {
					// A failing dialer makes "passed the checks" a dial and a 502, the same for both methods.
					dialer := newFakeDialer()
					dialer.err = errors.New("connection refused")
					addr, logs := startProxy(t, Options{
						Resolver: resolveTo(tt.addrs...), Dialer: dialer, AllowCIDRs: allow, DenyCIDRs: deny,
					})

					resp := requestPort443(t, addr, method)
					if tt.denied == "" {
						wantStatus(t, resp, http.StatusBadGateway)
						wantDialed(t, dialer, "tcp "+tt.addrs[0]+":443")
						return
					}
					wantStatus(t, resp, http.StatusForbidden)
					wantDialed(t, dialer)
					rec := onlyDecision(t, logs)
					wantFields(t, rec, map[string]string{"host": "example.com", "decision": "deny"})
					reason, _ := rec["reason"].(string)
					if !strings.Contains(reason, tt.denied) || !strings.Contains(reason, "deny range") {
						t.Errorf("deny reason %q does not say that %s is in a deny range", reason, tt.denied)
					}
				})
			}
		})
	}
}

// requestPort443 asks the proxy for example.com:443 with CONNECT or as a plain GET.
func requestPort443(t *testing.T, addr, method string) *http.Response {
	t.Helper()
	if method == http.MethodConnect {
		resp, _, _ := connect(t, addr, "example.com:443")
		return resp
	}
	resp, _ := get(t, addr, "http://example.com:443/")
	return resp
}

func TestParseCIDRs(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"172.30.0.0/24", []string{"172.30.0.0/24"}},
		{" 107.173.255.47/32 , 2001:db8::/32 ", []string{"107.173.255.47/32", "2001:db8::/32"}},
		// vet compares unmapped addresses, so a mapped entry must become the IPv4 prefix it names.
		{"::ffff:107.173.255.47/128", []string{"107.173.255.47/32"}},
		{"::ffff:172.30.0.0/120", []string{"172.30.0.0/24"}},
		{"::ffff:0:0/96", []string{"0.0.0.0/0"}},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseCIDRs(tt.in)
			if err != nil {
				t.Fatal(err)
			}
			var gotText []string
			for _, p := range got {
				gotText = append(gotText, p.String())
			}
			if !slices.Equal(gotText, tt.want) {
				t.Errorf("ParseCIDRs(%q) = %q, want %q", tt.in, gotText, tt.want)
			}
		})
	}
}

func TestParseCIDRsRejectsBadEntries(t *testing.T) {
	tests := []struct {
		in, wantErr string
	}{
		{"bogus", "bogus"},
		{"172.30.0.0/24,", `""`},
		// Shorter than /96, a mapped prefix also covers IPv6 addresses outside ::ffff:0:0/96, so it has no IPv4 equivalent.
		{"::ffff:0:0/80", "IPv4-mapped prefix ::ffff:0.0.0.0/80 is shorter than /96"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseCIDRs(tt.in)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ParseCIDRs(%q) = %v, %v; want an error containing %q", tt.in, got, err, tt.wantErr)
			}
		})
	}
}

func TestMappedCIDRsMatchPlainIPv4(t *testing.T) {
	deny, err := ParseCIDRs("::ffff:107.173.255.47/128")
	if err != nil {
		t.Fatal(err)
	}
	allow, err := ParseCIDRs("::ffff:172.30.0.0/120")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		addr   string
		status int
	}{
		{"mapped deny entry refuses the plain IPv4 address", "107.173.255.47", http.StatusForbidden},
		{"mapped allow entry admits the plain IPv4 address", "172.30.0.10", http.StatusBadGateway},
		{"mapped allow entry admits nothing else", "172.30.1.10", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A failing dialer makes "passed the checks" a dial and a 502.
			dialer := newFakeDialer()
			dialer.err = errors.New("connection refused")
			addr, _ := startProxy(t, Options{
				Resolver: resolveTo(tt.addr), Dialer: dialer, AllowCIDRs: allow, DenyCIDRs: deny,
			})

			resp, _, _ := connect(t, addr, "example.com:443")
			wantStatus(t, resp, tt.status)
			if tt.status == http.StatusBadGateway {
				wantDialed(t, dialer, "tcp "+tt.addr+":443")
			} else {
				wantDialed(t, dialer)
			}
		})
	}
}

func TestResolverErrorIsBadGateway(t *testing.T) {
	dialer := newFakeDialer()
	addr, logs := startProxy(t, Options{Resolver: &fakeResolver{err: errors.New("dns exploded")}, Dialer: dialer})

	resp, _, _ := connect(t, addr, "example.com:443")
	wantStatus(t, resp, http.StatusBadGateway)
	wantDialed(t, dialer)

	rec := onlyDecision(t, logs)
	wantFields(t, rec, map[string]string{"host": "example.com", "port": "443", "decision": "deny"})
	if reason, _ := rec["reason"].(string); !strings.Contains(reason, "dns exploded") {
		t.Errorf("reason %q does not carry the resolver error", reason)
	}
}

func TestDialFailureIsBadGateway(t *testing.T) {
	for _, method := range []string{http.MethodConnect, http.MethodGet} {
		t.Run(method, func(t *testing.T) {
			dialer := newFakeDialer()
			dialer.err = errors.New("connection refused")
			addr, logs := startProxy(t, Options{Resolver: resolveTo("1.1.1.1"), Dialer: dialer})

			var resp *http.Response
			if method == http.MethodConnect {
				resp, _, _ = connect(t, addr, "example.com:443")
			} else {
				resp, _ = get(t, addr, "http://example.com/")
			}
			wantStatus(t, resp, http.StatusBadGateway)

			rec := onlyDecision(t, logs)
			wantFields(t, rec, map[string]string{"ip": "1.1.1.1", "decision": "deny"})
			if reason, _ := rec["reason"].(string); !strings.Contains(reason, "connection refused") {
				t.Errorf("reason %q does not carry the dial error", reason)
			}
		})
	}
}

func TestTunnelClosesBothSides(t *testing.T) {
	t.Run("when the server closes", func(t *testing.T) {
		dialer := newFakeDialer()
		addr, _ := startProxy(t, Options{Resolver: resolveTo("1.1.1.1"), Dialer: dialer})
		resp, _, br := connect(t, addr, "example.com:443")
		wantStatus(t, resp, http.StatusOK)

		if err := takeUpstream(t, dialer).Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := br.ReadByte(); err != io.EOF {
			t.Errorf("client read after the server closed: %v, want EOF", err)
		}
	})

	t.Run("when the client closes", func(t *testing.T) {
		dialer := newFakeDialer()
		addr, _ := startProxy(t, Options{Resolver: resolveTo("1.1.1.1"), Dialer: dialer})
		resp, conn, _ := connect(t, addr, "example.com:443")
		wantStatus(t, resp, http.StatusOK)

		upstream := takeUpstream(t, dialer)
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := upstream.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("server read after the client closed: %v, want EOF", err)
		}
	})
}

func TestRefusesRequestsThatAreNotForAProxy(t *testing.T) {
	resolver := resolveTo("1.1.1.1")
	dialer := newFakeDialer()
	addr, logs := startProxy(t, Options{Resolver: resolver, Dialer: dialer})

	resp, _ := send(t, addr, "GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")
	wantStatus(t, resp, http.StatusBadRequest)
	resp, _ = send(t, addr, "GET https://example.com/ HTTP/1.1\r\nHost: example.com\r\n\r\n")
	wantStatus(t, resp, http.StatusBadRequest)

	wantLookups(t, resolver)
	wantDialed(t, dialer)
	if n := len(decisions(t, logs)); n != 2 {
		t.Errorf("got %d decisions, want 2", n)
	}
}

func TestLogsEveryDecision(t *testing.T) {
	resolver := &fakeResolver{answers: [][]netip.Addr{parseAddrs("1.1.1.1"), parseAddrs("10.0.0.1")}}
	addr, logs := startProxy(t, Options{Resolver: resolver, Dialer: newFakeDialer()})

	resp, _, _ := connect(t, addr, "allowed.example:443")
	wantStatus(t, resp, http.StatusOK)
	resp, _, _ = connect(t, addr, "denied.example:443")
	wantStatus(t, resp, http.StatusForbidden)

	ds := decisions(t, logs)
	if len(ds) != 2 {
		t.Fatalf("got %d decisions, want 2; logs:\n%s", len(ds), logs.String())
	}
	wantFields(t, ds[0], map[string]string{
		"method": "CONNECT", "host": "allowed.example", "port": "443", "ip": "1.1.1.1", "decision": "allow",
	})
	wantFields(t, ds[1], map[string]string{
		"method": "CONNECT", "host": "denied.example", "port": "443", "decision": "deny",
	})
	for _, rec := range ds {
		if reason, _ := rec["reason"].(string); reason == "" {
			t.Errorf("decision without a reason: %v", rec)
		}
	}
	if _, ok := ds[1]["ip"]; ok {
		t.Errorf("a refused request logged an ip it never dialed: %v", ds[1])
	}
	if reason, _ := ds[1]["reason"].(string); !strings.Contains(reason, "10.0.0.1") {
		t.Errorf("deny reason %q does not name the refused address", reason)
	}
}
