package web

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	assets "changedetection/web"
)

var sandbox = netip.MustParsePrefix("172.30.0.0/24")

// pipeListener hands out the server ends of in-memory connections, each with the remote address a test chose.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(172, 30, 0, 3), Port: 9999} }

type remoteConn struct {
	net.Conn
	remote net.Addr
}

func (c remoteConn) RemoteAddr() net.Addr { return c.remote }

// dial connects a client from ip and returns the client's end.
func (l *pipeListener) dial(t *testing.T, ip string) net.Conn {
	t.Helper()
	server, client := net.Pipe()
	l.conns <- remoteConn{Conn: server, remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000}}
	t.Cleanup(func() { client.Close() })
	return client
}

func serveOn(t *testing.T, l net.Listener, h http.Handler) {
	t.Helper()
	ctx, cancel := contextWithCancel(t)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, l, h, DefaultTimeouts) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}

func TestListenerDropsTheSandboxSubnetBeforeHTTP(t *testing.T) {
	e := newEnv(t)
	l := newPipeListener()
	serveOn(t, FilterListener(l, sandbox, testLogger(t)), e.handler)

	fromSandbox := l.dial(t, "172.30.0.5")
	fromSandbox.SetDeadline(time.Now().Add(5 * time.Second))
	// Nothing was sent, so a conn that the server reads from would block here until the deadline.
	n, err := fromSandbox.Read(make([]byte, 1))
	if n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("read from a sandbox connection = %d bytes, %v; want it closed (EOF) before any HTTP", n, err)
	}

	fromApp := l.dial(t, "172.31.0.5")
	fromApp.SetDeadline(time.Now().Add(5 * time.Second))
	go io.WriteString(fromApp, "GET /static/app.css HTTP/1.1\r\nHost: "+testHost+"\r\nConnection: close\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(fromApp), nil)
	if err != nil {
		t.Fatalf("a connection from outside the sandbox got no response: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d from outside the sandbox, want 200", resp.StatusCode)
	}
}

func TestListenerDropsAnIPv4MappedSandboxAddress(t *testing.T) {
	l := newPipeListener()
	fl := FilterListener(l, sandbox, testLogger(t))
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := fl.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	mapped := l.dial(t, "::ffff:172.30.0.9")
	mapped.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := mapped.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read from ::ffff:172.30.0.9 = %v, want EOF", err)
	}
	l.dial(t, "10.0.0.1")
	select {
	case c := <-accepted:
		if got := c.RemoteAddr().String(); !strings.HasPrefix(got, "10.0.0.1:") {
			t.Errorf("accepted %s, want the connection from 10.0.0.1", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept never returned the allowed connection")
	}
}

func TestHostCheck(t *testing.T) {
	e := newEnv(t)
	for host, want := range map[string]int{
		"evil.com":         http.StatusForbidden,
		"localhost":        http.StatusForbidden,
		"localhost:8080":   http.StatusForbidden,
		"localhost:9999":   http.StatusOK,
		"127.0.0.1:9999":   http.StatusOK,
		"LOCALHOST:9999":   http.StatusOK,
		"172.30.0.3:9999":  http.StatusForbidden,
		"127.0.0.1.:9999":  http.StatusForbidden,
		"localhost:99999":  http.StatusForbidden,
		"[::1]:9999":       http.StatusForbidden,
		"evil.com:9999":    http.StatusForbidden,
		"127.0.0.1:9999.x": http.StatusForbidden,
	} {
		req := newRequest(http.MethodGet, "/", nil)
		req.Host = host
		rec := record(e.handler, req)
		if rec.Code != want {
			t.Errorf("Host %q: status %d, want %d", host, rec.Code, want)
		}
	}
}

// In an LXC the person opens the UI at the container's address, which UI_HOSTS names. A page still can't rebind a DNS
// name of its own to that address, because only the listed names pass.
func TestHostCheckAlsoAllowsTheConfiguredHosts(t *testing.T) {
	s := New(Options{PublicPort: 9999, UIHosts: []string{"192.168.1.50", "website-monitor", "fd00::5"}})
	h := s.Handler()
	for host, want := range map[string]int{
		"192.168.1.50:9999":    http.StatusOK,
		"WEBSITE-MONITOR:9999": http.StatusOK,
		"[fd00::5]:9999":       http.StatusOK,
		"localhost:9999":       http.StatusOK,
		"192.168.1.50:8080":    http.StatusForbidden,
		"192.168.1.51:9999":    http.StatusForbidden,
		"evil.com:9999":        http.StatusForbidden,
	} {
		req := newRequest(http.MethodGet, "/static/app.css", nil)
		req.Host = host
		if rec := record(h, req); rec.Code != want {
			t.Errorf("Host %q: status %d, want %d", host, rec.Code, want)
		}
	}

	req := newRequest(http.MethodGet, "/static/app.css", nil)
	req.Host = "monitor.lan:9999"
	body := record(h, req).Body.String()
	for _, want := range []string{"192.168.1.50:9999", "UI_HOSTS"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal %q doesn't mention %s, so the person can't tell how to fix it", body, want)
		}
	}
}

func TestCrossOriginPostIsRejected(t *testing.T) {
	e := newEnv(t)
	id := seed(t, e.store, seedMonitor{question: "q", status: "active", interval: 30})
	path := "/monitors/" + itoa(id) + "/pause"

	req := newRequest(http.MethodPost, path, nil)
	req.Host = testHost
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := record(e.handler, req); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site POST: status %d, want 403", rec.Code)
	}
	req = newRequest(http.MethodPost, path, nil)
	req.Host = testHost
	req.Header.Set("Origin", "https://evil.com")
	if rec := record(e.handler, req); rec.Code != http.StatusForbidden {
		t.Errorf("POST from Origin https://evil.com with no Sec-Fetch-Site: status %d, want 403", rec.Code)
	}
	if calls := e.actions.called(); len(calls) != 0 {
		t.Fatalf("a cross-origin POST reached the service: %v", calls)
	}

	req = newRequest(http.MethodPost, path, nil)
	req.Host = testHost
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if rec := record(e.handler, req); rec.Code != http.StatusNoContent {
		t.Errorf("same-origin POST: status %d, want 204", rec.Code)
	}
	req = newRequest(http.MethodPost, path, nil)
	req.Host = testHost
	req.Header.Set("Origin", "http://"+testHost)
	if rec := record(e.handler, req); rec.Code != http.StatusNoContent {
		t.Errorf("POST with a same-origin Origin and no Sec-Fetch-Site: status %d, want 204", rec.Code)
	}
}

func TestStaticFilesAreServedFromTheEmbed(t *testing.T) {
	e := newEnv(t)
	for path, want := range map[string]struct{ contentType, start string }{
		"/static/datastar.js":                         {"text/javascript", "// Datastar v1.0.5"},
		"/static/app.css":                             {"text/css", ""},
		"/static/fonts/inter-latin-wght-normal.woff2": {"font/woff2", "wOF2"},
	} {
		rec := e.do(t, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s: status %d, want 200", path, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, want.contentType) {
			t.Errorf("GET %s: Content-Type %q, want %s", path, ct, want.contentType)
		}
		if !strings.HasPrefix(rec.Body.String(), want.start) || rec.Body.Len() < 100 {
			t.Errorf(
				"GET %s: body starts %.40q (%d bytes), want the embedded file",
				path,
				rec.Body.String(),
				rec.Body.Len(),
			)
		}
	}
	for _, path := range []string{"/static/DATASTAR_VERSION", "/static/fonts/OFL.txt"} {
		if rec := e.do(t, http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404: only the page's assets are served", path, rec.Code)
		}
	}
}

func TestAVersionedStaticURLIsCachedForGood(t *testing.T) {
	e := newEnv(t)
	rec := e.do(t, http.MethodGet, assets.URL("app.css"), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d, want 200", assets.URL("app.css"), rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control %q, want the file kept for a year", cc)
	}
}

func TestAnUnversionedStaticURLIsCheckedEachTime(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/static/app.css", "/static/app.css?v=000000000000"} {
		rec := e.do(t, http.MethodGet, path, nil)
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Errorf("GET %s: Cache-Control %q, want no-cache", path, cc)
		}
		etag := rec.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("GET %s: no ETag, so the browser can't check its copy cheaply", path)
		}
		req := newRequest(http.MethodGet, path, nil)
		req.Host = testHost
		req.Header.Set("If-None-Match", etag)
		if rec := record(e.handler, req); rec.Code != http.StatusNotModified {
			t.Errorf("GET %s with its own ETag: status %d, want 304", path, rec.Code)
		}
	}
}

// The font is preloaded with the stylesheet, not found only after it, so the text rarely paints in a fallback font.
func TestPagesPreloadTheFont(t *testing.T) {
	e := newEnv(t)
	body := e.do(t, http.MethodGet, "/", nil).Body.String()
	want := `<link rel="preload" href="` + assets.URL("fonts/inter-latin-wght-normal.woff2") +
		`" as="font" type="font/woff2" crossorigin>`
	if !strings.Contains(body, want) {
		t.Errorf("the page doesn't contain %s", want)
	}
}

func TestPagesLoadTheEmbeddedDatastarOnly(t *testing.T) {
	e := newEnv(t)
	body := e.do(t, http.MethodGet, "/", nil).Body.String()
	if want := `<script type="module" src="` + assets.URL("datastar.js") + `">`; !strings.Contains(body, want) {
		t.Errorf("the page doesn't contain %s", want)
	}
	if strings.Contains(body, "cdn.") || strings.Contains(body, "https://") {
		t.Error("the page refers to an outside URL; every asset must come from the app")
	}
}
