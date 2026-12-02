// Package proxy is the browser container's only way out to the internet. It tunnels CONNECT and forwards plain HTTP,
// and it only ever dials an IP address that it resolved and checked itself.
package proxy

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"changedetection/internal/policy"
)

const (
	dialTimeout = 10 * time.Second

	// An IPv4-mapped address (::ffff:a.b.c.d) carries the IPv4 address in its last 32 bits.
	mappedPrefixBits = 96

	httpPort  = 80
	httpsPort = 443
)

// Resolver is satisfied by *[net.Resolver].
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Dialer is satisfied by *[net.Dialer].
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

type Options struct {
	Resolver Resolver
	Dialer   Dialer
	// AllowCIDRs and DenyCIDRs hold IPv4 ranges as plain IPv4 prefixes, as ParseCIDRs returns them.
	//
	// AllowCIDRs exempts these ranges from the public-address rule. Only integration tests set it, so the browser can
	// reach local test pages.
	AllowCIDRs []netip.Prefix
	// DenyCIDRs refuses these ranges even when they are public or in AllowCIDRs. On a host with a public IP, that
	// address counts as public. Without DenyCIDRs, the browser could reach the host's own services through the proxy.
	DenyCIDRs []netip.Prefix
	Logger    *slog.Logger
}

// ParseCIDRs reads a comma-separated list of prefixes, as PROXY_ALLOW_CIDRS and PROXY_DENY_CIDRS hold them. vet
// matches unmapped addresses, so an IPv4-mapped prefix (::ffff:a.b.c.d/n) becomes the IPv4 prefix it names.
func ParseCIDRs(list string) ([]netip.Prefix, error) {
	if list == "" {
		return nil, nil
	}
	var out []netip.Prefix
	for part := range strings.SplitSeq(list, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(part))
		if err != nil {
			return nil, err
		}
		if prefix.Addr().Is4In6() {
			if prefix.Bits() < mappedPrefixBits {
				return nil, fmt.Errorf("IPv4-mapped prefix %s is shorter than /96, so it is not an IPv4 range", prefix)
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-mappedPrefixBits)
		}
		out = append(out, prefix)
	}
	return out, nil
}

type proxy struct {
	opts Options
}

func New(opts Options) http.Handler {
	return &proxy{opts: opts}
}

// target holds what a request asks for, so every decision logs the same fields.
type target struct {
	method string
	host   string
	port   string
	ip     netip.Addr // set once an address has been chosen for dialing
}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.serveConnect(w, r)
		return
	}
	p.forward(w, r)
}

func (p *proxy) serveConnect(w http.ResponseWriter, r *http.Request) {
	t := target{method: r.Method, host: r.Host}
	host, portText, err := net.SplitHostPort(r.Host)
	if err != nil {
		p.deny(w, t, http.StatusBadRequest, "bad CONNECT authority: "+err.Error())
		return
	}
	t.host, t.port = host, portText
	port, ok := allowedPort(portText)
	if !ok {
		p.deny(w, t, http.StatusForbidden, "port not allowed")
		return
	}
	ip, ok := p.vet(r.Context(), w, t)
	if !ok {
		return
	}
	t.ip = ip

	upstream, err := p.dial(r.Context(), ip, port)
	if err != nil {
		p.deny(w, t, http.StatusBadGateway, "dial failed: "+err.Error())
		return
	}
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.closeConn(t, upstream)
		p.deny(w, t, http.StatusInternalServerError, "hijack failed: "+err.Error())
		return
	}
	// The server may have left deadlines on the connection, and a tunnel has no overall timeout.
	if err := client.SetDeadline(time.Time{}); err != nil {
		p.closeConn(t, client)
		p.closeConn(t, upstream)
		p.opts.Logger.ErrorContext(r.Context(), "clearing client deadline failed", "host", t.host, "error", err)
		return
	}
	p.allow(t)
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		p.closeConn(t, client)
		p.closeConn(t, upstream)
		p.opts.Logger.WarnContext(r.Context(), "writing CONNECT response failed", "host", t.host, "error", err)
		return
	}
	p.tunnel(t, client, buffered.Reader, upstream)
}

// tunnel copies both ways until either side stops, then closes both so the other copy ends too. The client is read
// through the server's buffer, which may already hold bytes the client sent right after its CONNECT.
func (p *proxy) tunnel(t target, client net.Conn, fromClient *bufio.Reader, upstream net.Conn) {
	// Room for both errors, so the second copy can finish although only the first error is read.
	const copies = 2
	done := make(chan error, copies)
	var wg sync.WaitGroup
	wg.Go(func() {
		_, err := io.Copy(upstream, fromClient)
		done <- err
	})
	wg.Go(func() {
		_, err := io.Copy(client, upstream)
		done <- err
	})
	err := <-done
	p.closeConn(t, client)
	p.closeConn(t, upstream)
	// The second copy now fails only because of the Close calls above, so its error says nothing new.
	wg.Wait()
	if err != nil {
		p.opts.Logger.Warn("tunnel failed", "host", t.host, "port", t.port, "ip", t.ip.String(), "error", err)
		return
	}
	p.opts.Logger.Info("tunnel closed", "host", t.host, "port", t.port, "ip", t.ip.String())
}

func (p *proxy) forward(w http.ResponseWriter, r *http.Request) {
	t := target{method: r.Method, host: r.URL.Hostname(), port: r.URL.Port()}
	// A browser sends https through CONNECT, so anything else is not a proxy request from it.
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		p.deny(w, t, http.StatusBadRequest, "not an absolute http:// request")
		return
	}
	if t.port == "" {
		t.port = "80"
	}
	port, ok := allowedPort(t.port)
	if !ok {
		p.deny(w, t, http.StatusForbidden, "port not allowed")
		return
	}
	ip, ok := p.vet(r.Context(), w, t)
	if !ok {
		return
	}
	t.ip = ip

	out := r.Clone(r.Context())
	out.RequestURI = ""
	removeHopHeaders(out.Header)
	transport := &http.Transport{
		// An environment-configured proxy would take the connection somewhere other than the vetted address.
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dial(ctx, ip, port)
		},
		// This transport serves one request, so a kept-alive connection would never be reused or closed.
		DisableKeepAlives: true,
		// Relay the body exactly as the server encoded it.
		DisableCompression: true,
	}
	// RoundTrip never follows redirects. The browser does, and each hop comes back through the proxy to be vetted.
	resp, err := transport.RoundTrip(out)
	if err != nil {
		p.deny(w, t, http.StatusBadGateway, "upstream failed: "+err.Error())
		return
	}
	defer resp.Body.Close()

	p.allow(t)
	removeHopHeaders(resp.Header)
	maps.Copy(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		p.opts.Logger.WarnContext(r.Context(), "relaying response body failed",
			"host", t.host, "ip", t.ip.String(), "error", err)
	}
}

// vet resolves t.host exactly once and returns the address to dial. Every resolved address must pass, not only the
// one dialed, so a name that mixes public and private answers is refused outright.
func (p *proxy) vet(ctx context.Context, w http.ResponseWriter, t target) (netip.Addr, bool) {
	addrs, err := p.resolve(ctx, t.host)
	if err != nil {
		p.deny(w, t, http.StatusBadGateway, "resolve failed: "+err.Error())
		return netip.Addr{}, false
	}
	var vetted []netip.Addr
	for _, a := range addrs {
		// Dial exactly what was checked: IPv4-mapped addresses as plain IPv4, and no interface zone.
		a = a.Unmap().WithZone("")
		if prefix, denied := p.denyRange(a); denied {
			p.deny(w, t, http.StatusForbidden, fmt.Sprintf("address %s is in deny range %s", a, prefix))
			return netip.Addr{}, false
		}
		if !p.allowedAddr(a) {
			p.deny(w, t, http.StatusForbidden, "non-public address "+a.String())
			return netip.Addr{}, false
		}
		vetted = append(vetted, a)
	}
	return vetted[0], true
}

func (p *proxy) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	addrs, err := p.opts.Resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	// An empty answer would otherwise pass the every-address check without checking anything.
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no addresses for %q", host)
	}
	return addrs, nil
}

func (p *proxy) denyRange(a netip.Addr) (netip.Prefix, bool) {
	for _, prefix := range p.opts.DenyCIDRs {
		if prefix.Contains(a) {
			return prefix, true
		}
	}
	return netip.Prefix{}, false
}

func (p *proxy) allowedAddr(a netip.Addr) bool {
	if policy.IsPublic(a) {
		return true
	}
	for _, prefix := range p.opts.AllowCIDRs {
		if prefix.Contains(a) {
			return true
		}
	}
	return false
}

func (p *proxy) dial(ctx context.Context, ip netip.Addr, port uint16) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	return p.opts.Dialer.DialContext(ctx, "tcp", netip.AddrPortFrom(ip, port).String())
}

func allowedPort(port string) (uint16, bool) {
	switch port {
	case "80":
		return httpPort, true
	case "443":
		return httpsPort, true
	}
	return 0, false
}

// hopHeaders describe one connection, not the message, so a proxy must not pass them on (RFC 9110, section 7.6.1).
var hopHeaders = []string{"Connection", "Keep-Alive", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func removeHopHeaders(h http.Header) {
	for _, value := range h.Values("Connection") {
		for name := range strings.SplitSeq(value, ",") {
			h.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range hopHeaders {
		h.Del(name)
	}
	for name := range h {
		if strings.HasPrefix(strings.ToLower(name), "proxy-") {
			delete(h, name)
		}
	}
}

// closeConn logs a failed Close rather than returning it: the request is over by then, and nothing could act on it.
func (p *proxy) closeConn(t target, conn net.Conn) {
	if err := conn.Close(); err != nil {
		p.opts.Logger.Warn("closing connection failed", "host", t.host, "port", t.port, "error", err)
	}
}

func (p *proxy) allow(t target) {
	p.opts.Logger.Info("request",
		"method", t.method, "host", t.host, "port", t.port, "ip", t.ip.String(),
		"decision", "allow", "reason", "every resolved address is allowed")
}

// deny logs the refusal and answers with the bare status text, keeping the reason (which can name internal
// addresses) out of the browser's reach.
func (p *proxy) deny(w http.ResponseWriter, t target, status int, reason string) {
	attrs := []any{"method", t.method, "host", t.host, "port", t.port, "decision", "deny", "reason", reason}
	if t.ip.IsValid() {
		attrs = append(attrs, "ip", t.ip.String())
	}
	p.opts.Logger.Warn("request", attrs...)
	http.Error(w, http.StatusText(status), status)
}
