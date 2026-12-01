// Package browser drives the sandboxed Chromium over CDP.
package browser

import (
	"context"
	"fmt"
	"net"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"
)

// Browser is a connection to the browser container's CDP forwarder.
type Browser struct {
	// ctx is the chromedp context of the connection. Sessions attach their tabs under it.
	ctx context.Context
}

// Connect connects to the CDP forwarder at cdpAddr ("host:port"). The connection lasts until ctx is done.
func Connect(ctx context.Context, cdpAddr string) (*Browser, error) {
	host, port, err := net.SplitHostPort(cdpAddr)
	if err != nil {
		return nil, fmt.Errorf("browser: CDP address %q: %w", cdpAddr, err)
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("browser: resolve %q: %w", host, err)
	}
	// Chromium refuses DevTools requests whose Host header is a name rather than an IP address.
	wsURL := "ws://" + net.JoinHostPort(ips[0].String(), port) + "/"

	allocCtx, cancelAlloc := chromedp.NewRemoteAllocator(ctx, wsURL)
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	// Targets is the only chromedp call that connects without opening a tab. The list itself isn't needed.
	if _, err := chromedp.Targets(browserCtx); err != nil {
		cancelBrowser()
		cancelAlloc()
		return nil, fmt.Errorf("browser: connect to %s: %w", wsURL, err)
	}
	return &Browser{ctx: browserCtx}, nil
}

// onBrowser returns ctx with the browser connection as the executor of raw CDP commands.
func (b *Browser) onBrowser(ctx context.Context) context.Context {
	return cdp.WithExecutor(ctx, chromedp.FromContext(b.ctx).Browser)
}
