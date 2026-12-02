package web

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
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
// name that it rebinds to 127.0.0.1.
func hostCheck(publicPort int, next http.Handler) http.Handler {
	allowed := map[string]bool{
		fmt.Sprintf("localhost:%d", publicPort): true,
		fmt.Sprintf("127.0.0.1:%d", publicPort): true,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[strings.ToLower(r.Host)] {
			http.Error(w, "This app answers only to localhost and 127.0.0.1 on its own port.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
