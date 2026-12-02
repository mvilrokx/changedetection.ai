// Package browser drives the sandboxed Chromium over CDP.
package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/chromedp/cdproto"
	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
)

const (
	healthTimeout   = 5 * time.Second
	healthPollEvery = 500 * time.Millisecond
	// recycleTimeout covers Chromium closing and the container's restart policy starting a new one.
	recycleTimeout = 60 * time.Second
)

// Browser is a connection to the browser container's CDP forwarder. WaitHealthy connects again after Chromium has
// restarted.
type Browser struct {
	cdpAddr string
	// parent bounds every connection: the browser stays connected until it is done.
	parent context.Context

	mu sync.Mutex
	// conn is the chromedp context of the current connection. Sessions attach their tabs under it. chromedp ends it
	// when the connection is lost, as it is when Chromium exits.
	conn       context.Context
	cancelConn context.CancelFunc
	// sessions counts the sessions not yet closed, which a recycle would break.
	sessions  int
	recycling bool
}

// Connect connects to the CDP forwarder at cdpAddr ("host:port"). The browser stays connected until ctx is done.
func Connect(ctx context.Context, cdpAddr string) (*Browser, error) {
	b := &Browser{cdpAddr: cdpAddr, parent: ctx}
	conn, cancel, err := b.dial(ctx)
	if err != nil {
		return nil, err
	}
	b.conn, b.cancelConn = conn, cancel
	return b, nil
}

// New returns a browser that isn't connected yet, for an app that must start while the browser container is down.
// WaitHealthy connects it; until then sessions fail. It stays usable until ctx is done.
func New(ctx context.Context, cdpAddr string) *Browser {
	// A connection that is already lost is what WaitHealthy knows how to replace.
	lost, cancel := context.WithCancel(ctx)
	cancel()
	return &Browser{cdpAddr: cdpAddr, parent: ctx, conn: lost, cancelConn: cancel}
}

// resolve returns the forwarder's address with its host resolved now, because a restarted browser container can have
// a new address. Chromium refuses DevTools requests whose Host header is a name rather than an IP address.
func (b *Browser) resolve(ctx context.Context) (string, error) {
	host, port, err := net.SplitHostPort(b.cdpAddr)
	if err != nil {
		return "", fmt.Errorf("browser: CDP address %q: %w", b.cdpAddr, err)
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return "", fmt.Errorf("browser: resolve %q: %w", host, err)
	}
	return net.JoinHostPort(ips[0].String(), port), nil
}

// dial opens a connection that lasts until b.parent is done or the returned cancel func is called. ctx bounds only
// the dialling.
func (b *Browser) dial(ctx context.Context) (context.Context, context.CancelFunc, error) {
	addr, err := b.resolve(ctx)
	if err != nil {
		return nil, nil, err
	}
	wsURL := "ws://" + addr + "/"
	allocCtx, cancelAlloc := remote.NewAllocator(b.parent, wsURL)
	conn, cancelBrowser := chromedp.NewContext(allocCtx)
	cancel := func() {
		cancelBrowser()
		cancelAlloc()
	}
	stop := context.AfterFunc(ctx, cancel)
	// Targets is the only chromedp call that connects without opening a tab. The list itself isn't needed.
	_, err = chromedp.Targets(conn)
	if !stop() {
		return nil, nil, fmt.Errorf("browser: connect to %s: %w", wsURL, ctx.Err())
	}
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("browser: connect to %s: %w", wsURL, err)
	}
	return conn, cancel, nil
}

// reconnect replaces a lost connection with a new one.
func (b *Browser) reconnect(ctx context.Context) error {
	conn, cancel, err := b.dial(ctx)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.conn.Err() == nil {
		// Another caller reconnected first, and sessions may already be using its connection.
		cancel()
		return nil
	}
	b.cancelConn()
	b.conn, b.cancelConn = conn, cancel
	return nil
}

func (b *Browser) current() context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conn
}

// Healthy reports whether the browser answers a cheap CDP command within a few seconds.
func (b *Browser) Healthy(ctx context.Context) bool {
	conn := b.current()
	// A lost connection would only time out.
	if conn.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	_, err := cdp.Call(ctx, cdpBrowser(conn), cdpbrowser.GetVersion, cdp.Empty{})
	return err == nil
}

// WaitHealthy waits up to limit for the browser to be healthy. A lost connection, as after Chromium exited and the
// container's restart policy started a new one, is replaced.
func (b *Browser) WaitHealthy(ctx context.Context, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var lastErr error
	for {
		if b.Healthy(ctx) {
			return nil
		}
		if b.current().Err() != nil {
			if lastErr = b.reconnect(ctx); lastErr == nil {
				continue
			}
		}
		select {
		case <-ctx.Done():
			if lastErr == nil {
				lastErr = ctx.Err()
			}
			return fmt.Errorf("browser: not healthy within %s: %w", limit, lastErr)
		case <-time.After(healthPollEvery):
		}
	}
}

// Recycle closes Chromium with CDP Browser.close, so that the container's restart policy starts a fresh one. It waits
// up to 60 seconds for the fresh one. It refuses while a session is open rather than close the session's tab.
func (b *Browser) Recycle(ctx context.Context) error {
	b.mu.Lock()
	var err error
	switch {
	case b.recycling:
		err = errors.New("browser: already recycling")
	case b.sessions > 0:
		err = fmt.Errorf("browser: can't recycle while %d sessions are open", b.sessions)
	}
	if err != nil {
		b.mu.Unlock()
		return err
	}
	b.recycling = true
	old := b.conn
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.recycling = false
		b.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(ctx, recycleTimeout)
	defer cancel()
	if err := b.closeChromium(ctx, old); err != nil {
		return err
	}
	return b.WaitHealthy(ctx, recycleTimeout)
}

// closeChromium sends Browser.close on a connection of its own, because chromedp sends it only to a browser it
// started. It returns once old, the current connection, is lost, which means Chromium has exited.
func (b *Browser) closeChromium(ctx context.Context, old context.Context) (err error) {
	addr, err := b.resolve(ctx)
	if err != nil {
		return err
	}
	wsURL, err := browserWebSocketURL(ctx, addr)
	if err != nil {
		return err
	}
	c, err := remote.DialContext(ctx, wsURL)
	if err != nil {
		return fmt.Errorf("browser: connect to %s: %w", wsURL, err)
	}
	// Open until Chromium has exited, so that closing it can't race Chromium reading the command.
	defer func() {
		if closeErr := c.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("browser: close the connection to %s: %w", wsURL, closeErr))
		}
	}()
	if err := c.Write(ctx, &cdproto.Message{ID: 1, Method: cdpbrowser.CommandClose}); err != nil {
		return fmt.Errorf("browser: send Browser.close: %w", err)
	}
	select {
	case <-old.Done():
		return nil
	case <-ctx.Done():
		return fmt.Errorf("browser: Chromium did not exit after Browser.close: %w", ctx.Err())
	}
}

// browserWebSocketURL asks the forwarder at addr for the browser target's WebSocket URL.
func browserWebSocketURL(ctx context.Context, addr string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/json/version", nil)
	if err != nil {
		return "", fmt.Errorf("browser: read the browser's version: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("browser: read the browser's version: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("browser: read the browser's version: %s", resp.Status)
	}
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err = json.NewDecoder(resp.Body).Decode(&version); err != nil {
		return "", fmt.Errorf("browser: decode the browser's version: %w", err)
	}
	u, err := url.Parse(version.WebSocketDebuggerURL)
	if err != nil {
		return "", fmt.Errorf("browser: the browser's WebSocket URL: %w", err)
	}
	// Chromium gives its own loopback address, which only the forwarder can reach.
	u.Host = addr
	return u.String(), nil
}

// addSession counts a new session and returns the connection to open it on.
func (b *Browser) addSession() (context.Context, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.recycling {
		return nil, errors.New("browser: the browser is being recycled")
	}
	// A lost connection can't open a tab, and one from New that never connected has no chromedp browser at all.
	if b.conn.Err() != nil {
		return nil, errors.New("browser: not connected")
	}
	b.sessions++
	return b.conn, nil
}

func (b *Browser) removeSession() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sessions--
}

// cdpBrowser returns the browser's CDP session on the current connection, for raw CDP commands.
func (b *Browser) cdpBrowser() *chromedp.Browser {
	return cdpBrowser(b.current())
}

// cdpBrowser returns the browser's CDP session on the connection conn, for raw CDP commands.
func cdpBrowser(conn context.Context) *chromedp.Browser {
	return chromedp.FromContext(conn).Browser
}
