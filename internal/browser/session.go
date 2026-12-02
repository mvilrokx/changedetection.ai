package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"changedetection/internal/policy"

	"github.com/chromedp/cdproto"
	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

const (
	viewportWidth   = 1280
	viewportHeight  = 720
	navigateTimeout = 30 * time.Second
	disposeTimeout  = 10 * time.Second
	// hygieneTimeout bounds closing a tab the page opened and dismissing a dialog.
	hygieneTimeout = 10 * time.Second
	// blankPage is where a new tab starts and where the site lock sends a tab that left the site.
	blankPage = "about:blank"
)

// Session is one tab in a browser context of its own, so it starts with no cookies or storage.
type Session struct {
	browser *Browser
	// conn is the browser connection the session was opened on.
	conn      context.Context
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

	// mu guards what the session did on its own since TakeNotes last ran.
	mu       sync.Mutex
	notes    []string
	notesErr error

	closeOnce sync.Once
	closeErr  error
}

// NewSession opens a tab in a new browser context, with a 1280×720 viewport. ctx bounds the opening only; the
// session lasts until Close. While it lasts, the session closes any other tab its page opens, denies downloads and
// dismisses dialogs, and TakeNotes reports what it did.
func (b *Browser) NewSession(ctx context.Context, site policy.Site) (*Session, error) {
	conn, err := b.addSession()
	if err != nil {
		return nil, err
	}
	// Raw CDP rather than chromedp's WithNewBrowserContext, so that downloads are denied in the context before its tab
	// exists.
	created, err := cdp.Call(ctx, cdpBrowser(conn), target.CreateBrowserContext, target.CreateBrowserContextParams{})
	if err != nil {
		b.removeSession()
		return nil, fmt.Errorf("browser: create browser context: %w", err)
	}
	s := &Session{browser: b, conn: conn, site: site, contextID: created.BrowserContextID}
	if err := s.openTab(ctx); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

func (s *Session) openTab(ctx context.Context) error {
	// With events on, Chromium reports a denied download as one that begins and is cancelled at once, which is how
	// tests see the denial.
	_, err := cdp.Call(ctx, s.cdpBrowser(), cdpbrowser.SetDownloadBehavior, cdpbrowser.SetDownloadBehaviorParams{
		Behavior:         cdpbrowser.SetDownloadBehaviorBehaviorDeny,
		BrowserContextID: s.contextID,
		EventsEnabled:    new(true),
	})
	if err != nil {
		return fmt.Errorf("browser: deny downloads: %w", err)
	}
	tab, err := cdp.Call(ctx, s.cdpBrowser(), target.CreateTarget, target.CreateTargetParams{
		URL:              blankPage,
		BrowserContextID: s.contextID,
		NewWindow:        new(true),
	})
	if err != nil {
		return fmt.Errorf("browser: create tab: %w", err)
	}
	s.targetID = tab.TargetID
	// The listener goes in before the first call, which attaches to the tab, so that no event is missed.
	s.tabCtx, s.cancelTab = chromedp.NewContext(s.conn, chromedp.WithTargetID(s.targetID),
		chromedp.WithListener(s.onTabEvent))

	// The first call attaches to the tab, and the tab's event loop lasts as long as that call's context. So the call
	// runs on the tab's own context. ctx can still cut the attach short.
	stop := context.AfterFunc(ctx, s.cancelTab)
	// The window size alone leaves a smaller viewport, because the window's frame takes part of it.
	_, err = chromedp.Call(s.tabCtx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
		Width:             viewportWidth,
		Height:            viewportHeight,
		DeviceScaleFactor: 1,
		Mobile:            false,
	})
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
	ctx, cancel := context.WithTimeout(s.conn, disposeTimeout)
	defer cancel()
	_, err := cdp.Call(ctx, s.cdpBrowser(), target.DisposeBrowserContext,
		target.DisposeBrowserContextParams{BrowserContextID: s.contextID})
	if err != nil {
		errs = append(errs, fmt.Errorf("browser: dispose browser context: %w", err))
	}
	s.browser.removeSession()
	return errors.Join(errs...)
}

// onTabEvent closes the other tabs the page opens and dismisses its dialogs. chromedp calls it on the tab's event
// loop, which also delivers the responses to CDP commands, so the commands it sends run in goroutines.
func (s *Session) onTabEvent(ev any) {
	switch ev := ev.(type) {
	case *target.EventTargetCreated:
		// The tab hears of every target in the browser. Other sessions' tabs, and the browser_ui targets that come
		// with a new window, are not this session's to close.
		info := ev.TargetInfo
		if info.BrowserContextID == s.contextID && info.Type == "page" && info.TargetID != s.targetID {
			go s.closeExtraTab(info.TargetID)
		}
	case *page.EventJavascriptDialogOpening:
		go s.dismissDialog(ev.Type)
	}
}

func (s *Session) closeExtraTab(id target.ID) {
	ctx, cancel := context.WithTimeout(s.conn, hygieneTimeout)
	defer cancel()
	_, err := cdp.Call(ctx, s.cdpBrowser(), target.CloseTarget, target.CloseTargetParams{TargetID: id})
	var cdpErr *cdproto.Error
	if errors.As(err, &cdpErr) && cdpErr.Message == "No target with given id found" {
		// The page closed it first, as scripts that test for a popup blocker do.
		return
	}
	if err != nil {
		s.noteErr(fmt.Errorf("browser: close a tab the page opened: %w", err))
		return
	}
	s.note("A new tab the page opened was closed. Use navigate to open a page in this tab.")
}

func (s *Session) dismissDialog(kind page.DialogType) {
	ctx, cancel := context.WithTimeout(s.tabCtx, hygieneTimeout)
	defer cancel()
	// beforeunload is accepted. Dismissing it would cancel the navigation. A page could then keep the tab, even off the
	// site when the site lock sends it to about:blank.
	accept := kind == page.DialogTypeBeforeunload
	_, err := cdp.Call(ctx, s.cdpTab(), page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: accept})
	if err != nil {
		s.noteErr(fmt.Errorf("browser: dismiss a %s dialog: %w", kind, err))
		return
	}
	s.note("A dialog was dismissed: " + string(kind))
}

func (s *Session) note(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notes = append(s.notes, text)
}

func (s *Session) noteErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notesErr = errors.Join(s.notesErr, err)
}

// TakeNotes returns, and forgets, what the session did on its own since the last call, as sentences for the model. It
// also returns, and forgets, any error from doing it.
func (s *Session) TakeNotes() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	notes, err := s.notes, s.notesErr
	s.notes, s.notesErr = nil, nil
	return notes, err
}

// Navigate loads url in the tab and waits for its load event, for up to 30 seconds.
func (s *Session) Navigate(ctx context.Context, url string) error {
	if err := s.runNavigation(ctx, chromedp.Navigate(url)); err != nil {
		return fmt.Errorf("browser: navigate to %s: %w", url, err)
	}
	return nil
}

// runNavigation runs a chromedp navigation action and waits for the page's load event, for up to 30 seconds.
func (s *Session) runNavigation(ctx context.Context, action chromedp.Action[chromedp.Void]) error {
	// chromedp's navigation actions find the tab through chromedp's own context. So they run under the tab's context,
	// which ends at the timeout or when ctx does.
	navCtx, cancel := context.WithTimeout(s.tabCtx, navigateTimeout)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	return chromedp.Do(navCtx, action)
}

// Screenshot returns a PNG of the viewport.
func (s *Session) Screenshot(ctx context.Context) ([]byte, error) {
	shot, err := cdp.Call(ctx, s.cdpTab(), page.CaptureScreenshot,
		page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatPng})
	if err != nil {
		return nil, fmt.Errorf("browser: screenshot: %w", err)
	}
	return shot.Data, nil
}

// Eval evaluates js in the page and returns its result decoded from JSON. A thrown exception is an error.
func (s *Session) Eval(ctx context.Context, js string) (any, error) {
	evaluated, err := cdp.Call(ctx, s.cdpTab(), runtime.Evaluate,
		runtime.EvaluateParams{Expression: js, ReturnByValue: new(true)})
	if err != nil {
		return nil, fmt.Errorf("browser: evaluate: %w", err)
	}
	if exc := evaluated.ExceptionDetails; exc != nil {
		return nil, fmt.Errorf("browser: evaluate: %w", &chromedp.ExceptionError{ExceptionDetails: exc})
	}
	res := evaluated.Result
	// undefined has no JSON value, so it comes back as nil, as null does.
	var v any
	if res.Type != runtime.RemoteObjectTypeUndefined {
		if err := json.Unmarshal(res.Value, &v); err != nil {
			return nil, fmt.Errorf("browser: evaluate: decode %s result: %w", res.Type, err)
		}
	}
	return v, nil
}

// cdpBrowser returns the browser's CDP session on the session's connection, for raw CDP commands.
func (s *Session) cdpBrowser() *chromedp.Browser {
	return cdpBrowser(s.conn)
}

// cdpTab returns the tab's CDP session, for raw CDP commands.
func (s *Session) cdpTab() *chromedp.Target {
	return chromedp.FromContext(s.tabCtx).Target
}
