package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"changedetection/internal/policy"
)

const (
	viewportWidth   = 1280
	viewportHeight  = 720
	navigateTimeout = 30 * time.Second
	disposeTimeout  = 10 * time.Second
)

// Session is one tab in a browser context of its own, so it starts with no cookies or storage.
type Session struct {
	browser   *Browser
	site      policy.Site
	contextID cdp.BrowserContextID
	targetID  target.ID
	// tabCtx is the chromedp context attached to the tab.
	tabCtx    context.Context
	cancelTab context.CancelFunc

	// read_page's element refs, valid for the document loaded by refsLoader.
	refs       map[string]cdp.BackendNodeID
	refOf      map[cdp.BackendNodeID]string
	refsLoader cdp.LoaderID

	closeOnce sync.Once
	closeErr  error
}

// NewSession opens a tab in a new browser context, with a 1280×720 viewport. ctx bounds the opening only; the
// session lasts until Close.
func (b *Browser) NewSession(ctx context.Context, site policy.Site) (*Session, error) {
	// Raw CDP, because chromedp's WithNewBrowserContext fails against this browser.
	contextID, err := target.CreateBrowserContext().Do(b.onBrowser(ctx))
	if err != nil {
		return nil, fmt.Errorf("browser: create browser context: %w", err)
	}
	s := &Session{browser: b, site: site, contextID: contextID}
	if err := s.openTab(ctx); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

func (s *Session) openTab(ctx context.Context) error {
	var err error
	s.targetID, err = target.CreateTarget("about:blank").
		WithBrowserContextID(s.contextID).
		WithNewWindow(true).
		Do(s.browser.onBrowser(ctx))
	if err != nil {
		return fmt.Errorf("browser: create tab: %w", err)
	}
	s.tabCtx, s.cancelTab = chromedp.NewContext(s.browser.ctx, chromedp.WithTargetID(s.targetID))

	// The first Run attaches to the tab, and the tab's event loop lasts as long as that Run's context, so it runs on
	// the tab's own context. ctx can still cut the attach short.
	stop := context.AfterFunc(ctx, s.cancelTab)
	// The window size alone leaves a smaller viewport, because the window's frame takes part of it.
	err = chromedp.Run(s.tabCtx, emulation.SetDeviceMetricsOverride(viewportWidth, viewportHeight, 1, false))
	if !stop() {
		return fmt.Errorf("browser: open tab: %w", ctx.Err())
	}
	if err != nil {
		return fmt.Errorf("browser: open tab: %w", err)
	}
	return nil
}

// Close closes the tab and disposes of its browser context. Calls after the first return the first call's result.
func (s *Session) Close() error {
	s.closeOnce.Do(func() { s.closeErr = s.close() })
	return s.closeErr
}

func (s *Session) close() error {
	var errs []error
	if s.tabCtx != nil {
		// chromedp.Cancel, unlike the cancel func, reports a failure to detach from or close the tab.
		if err := chromedp.Cancel(s.tabCtx); err != nil {
			errs = append(errs, fmt.Errorf("browser: close tab: %w", err))
		}
	}
	ctx, cancel := context.WithTimeout(s.browser.ctx, disposeTimeout)
	defer cancel()
	if err := target.DisposeBrowserContext(s.contextID).Do(s.browser.onBrowser(ctx)); err != nil {
		errs = append(errs, fmt.Errorf("browser: dispose browser context: %w", err))
	}
	return errors.Join(errs...)
}

// Navigate loads url in the tab and waits for its load event, for up to 30 seconds.
func (s *Session) Navigate(ctx context.Context, url string) error {
	if err := s.runNavigation(ctx, chromedp.Navigate(url)); err != nil {
		return fmt.Errorf("browser: navigate to %s: %w", url, err)
	}
	return nil
}

// runNavigation runs a chromedp navigation action and waits for the page's load event, for up to 30 seconds.
func (s *Session) runNavigation(ctx context.Context, action chromedp.Action) error {
	// chromedp's navigation actions find the tab through chromedp's own context, so they run under the tab's context,
	// which ends at the timeout or when ctx does.
	navCtx, cancel := context.WithTimeout(s.tabCtx, navigateTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	return chromedp.Run(navCtx, action)
}

// Screenshot returns a PNG of the viewport.
func (s *Session) Screenshot(ctx context.Context) ([]byte, error) {
	data, err := page.CaptureScreenshot().WithFormat(page.CaptureScreenshotFormatPng).Do(s.onTab(ctx))
	if err != nil {
		return nil, fmt.Errorf("browser: screenshot: %w", err)
	}
	return data, nil
}

// Eval evaluates js in the page and returns its result decoded from JSON. A thrown exception is an error.
func (s *Session) Eval(ctx context.Context, js string) (any, error) {
	res, exc, err := runtime.Evaluate(js).WithReturnByValue(true).Do(s.onTab(ctx))
	if err != nil {
		return nil, fmt.Errorf("browser: evaluate: %w", err)
	}
	if exc != nil {
		return nil, fmt.Errorf("browser: evaluate: %w", exc)
	}
	if res.Type == runtime.TypeUndefined {
		return nil, nil
	}
	var v any
	if err := json.Unmarshal(res.Value, &v); err != nil {
		return nil, fmt.Errorf("browser: evaluate: decode %s result: %w", res.Type, err)
	}
	return v, nil
}

// onTab returns ctx with the tab as the executor of raw CDP commands.
func (s *Session) onTab(ctx context.Context) context.Context {
	return cdp.WithExecutor(ctx, chromedp.FromContext(s.tabCtx).Target)
}
