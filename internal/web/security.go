package web

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// FilterListener closes every connection whose source address is in deny, the sandbox network, before any of it is
// read. Host and cross-origin checks can't stop a compromised browser there: a raw client forges any header.
func FilterListener(l net.Listener, deny netip.Prefix, logger *slog.Logger) net.Listener {
	return &filterListener{Listener: l, deny: deny, log: logger}
}

type filterListener struct {
	net.Listener
	deny netip.Prefix
	log  *slog.Logger
}

func (l *filterListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		tcp, ok := c.RemoteAddr().(*net.TCPAddr)
		if ok && !l.deny.Contains(tcp.AddrPort().Addr().Unmap()) {
			return c, nil
		}
		l.log.Warn("web: dropped a connection from the sandbox network", "remote", c.RemoteAddr().String())
		if err := c.Close(); err != nil {
			l.log.Warn("web: close a dropped connection", "err", err)
		}
	}
}

// hostCheck refuses requests for any Host but the app's own. That way, a web page can't reach the app through a DNS
// name that it rebinds to 127.0.0.1. Behind a reverse proxy, the Host is the public URL's. Browsers leave the port
// out of it when the port is the scheme's default.
func hostCheck(publicPort int, uiHosts []string, publicURL *url.URL, next http.Handler) http.Handler {
	port := strconv.Itoa(publicPort)
	var names []string
	allowed := map[string]bool{}
	for _, h := range append([]string{"localhost", "127.0.0.1"}, uiHosts...) {
		name := net.JoinHostPort(h, port)
		names = append(names, name)
		allowed[name] = true
	}
	if publicURL != nil {
		name := strings.ToLower(publicURL.Host)
		names = append(names, name)
		allowed[name] = true
	}
	refusal := "This app answers only to " + strings.Join(names, ", ") +
		". To open it at another address, add that address to UI_HOSTS and restart the app."
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[strings.ToLower(r.Host)] {
			http.Error(w, refusal, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
