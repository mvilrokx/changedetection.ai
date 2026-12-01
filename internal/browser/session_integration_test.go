//go:build integration

package browser

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"changedetection/internal/policy"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// The test stack's services, as seen from a container on the sandbox network.
const (
	cdpAddr  = "browser:9223"
	testPage = "http://testpages/index.html"
)

// Built by hand, because SiteOf refuses "testpages": it has no registrable domain.
var testSite = policy.Site{Domain: "testpages"}

func connect(t *testing.T) *Browser {
	t.Helper()
	// Not t.Context(): it ends before cleanups run, and sessions must be closed while the connection is still up.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b, err := Connect(ctx, cdpAddr)
	if err != nil {
		t.Fatalf("Connect(%q): %v", cdpAddr, err)
	}
	return b
}

func newSession(t *testing.T, b *Browser) *Session {
	t.Helper()
	s, err := b.NewSession(t.Context(), testSite)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return s
}

func navigate(t *testing.T, s *Session, url string) {
	t.Helper()
	if err := s.Navigate(t.Context(), url); err != nil {
		t.Fatalf("Navigate(%q): %v", url, err)
	}
}

func eval(t *testing.T, s *Session, js string) any {
	t.Helper()
	v, err := s.Eval(t.Context(), js)
	if err != nil {
		t.Fatalf("Eval(%q): %v", js, err)
	}
	return v
}

func TestConnect(t *testing.T) {
	b := connect(t)
	version, err := cdp.Call(t.Context(), b.cdpBrowser(), cdpbrowser.GetVersion, cdp.Empty{})
	if err != nil {
		t.Fatalf("Browser.getVersion: %v", err)
	}
	if !strings.Contains(version.Product, "Chrome") {
		t.Errorf("product = %q, want a Chrome version", version.Product)
	}
}

func TestScreenshotIsTheViewport(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, testPage)

	data, err := s.Screenshot(t.Context())
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode screenshot as PNG: %v", err)
	}
	if got, want := img.Bounds().Size(), image.Pt(1280, 720); got != want {
		t.Errorf("screenshot size = %v, want %v", got, want)
	}
}

func TestEvalReturnsTheTitle(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, testPage)

	if got := eval(t, s, "document.title"); got != "monitor test page" {
		t.Errorf("document.title = %#v, want %q", got, "monitor test page")
	}
}

func TestSessionsDoNotShareCookiesOrStorage(t *testing.T) {
	b := connect(t)

	a := newSession(t, b)
	navigate(t, a, testPage)
	eval(t, a, `document.cookie = "x=1"; localStorage.setItem("y", "2")`)
	// Read them back in A, so that B seeing nothing means isolation, not a write that never happened.
	if got := eval(t, a, "document.cookie"); got != "x=1" {
		t.Fatalf("session A: document.cookie = %#v, want %q", got, "x=1")
	}
	if got := eval(t, a, `localStorage.getItem("y")`); got != "2" {
		t.Fatalf(`session A: localStorage.getItem("y") = %#v, want %q`, got, "2")
	}

	// A stays open, so the two contexts exist side by side.
	other := newSession(t, b)
	navigate(t, other, testPage)
	if got := eval(t, other, "document.cookie"); got != "" {
		t.Errorf("session B: document.cookie = %#v, want empty", got)
	}
	if got := eval(t, other, `localStorage.getItem("y")`); got != nil {
		t.Errorf(`session B: localStorage.getItem("y") = %#v, want null`, got)
	}
}

func TestCloseDisposesTheContextAndIsSafeTwice(t *testing.T) {
	b := connect(t)
	s, err := b.NewSession(t.Context(), testSite)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	navigate(t, s, testPage)

	// The tab must be listed before Close, or its absence afterwards proves nothing.
	if !hasTarget(t, b, s) {
		t.Fatalf("tab %s in context %s is not listed before Close", s.targetID, s.contextID)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if hasTarget(t, b, s) {
		t.Errorf("a target of tab %s or context %s is still listed after Close", s.targetID, s.contextID)
	}
}

// hasTarget reports whether the browser lists the session's tab or any other target in its browser context.
func hasTarget(t *testing.T, b *Browser, s *Session) bool {
	t.Helper()
	res, err := cdp.Call(t.Context(), b.cdpBrowser(), target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatalf("Target.getTargets: %v", err)
	}
	for _, info := range res.TargetInfos {
		if info.TargetID == s.targetID || info.BrowserContextID == s.contextID {
			return true
		}
	}
	return false
}

func TestEvalReturnsAnExceptionAsAnError(t *testing.T) {
	s := newSession(t, connect(t))

	_, err := s.Eval(t.Context(), `throw new Error("boom")`)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("Eval(throw) error = %v, want one containing %q", err, "boom")
	}
}

func clickOn(t *testing.T, s *Session, query, line string) {
	t.Helper()
	ref := refOn(t, find(t, s, query), line)
	if err := s.ClickRef(t.Context(), ref); err != nil {
		t.Fatalf("ClickRef(%s) on %s: %v", ref, line, err)
	}
}

func takeNotes(t *testing.T, s *Session) []string {
	t.Helper()
	notes, err := s.TakeNotes()
	if err != nil {
		t.Fatalf("TakeNotes: %v", err)
	}
	return notes
}

// tabWatch records the tabs that open in a session's browser context besides its own, and which of them have closed.
type tabWatch struct {
	mu     sync.Mutex
	opened map[target.ID]bool
	closed map[target.ID]bool
}

func watchTabs(t *testing.T, s *Session) *tabWatch {
	t.Helper()
	w := &tabWatch{opened: map[target.ID]bool{}, closed: map[target.ID]bool{}}
	ctx, cancel := context.WithCancel(s.tabCtx)
	t.Cleanup(cancel)
	err := chromedp.Listen(ctx, func(ev any) {
		w.mu.Lock()
		defer w.mu.Unlock()
		switch ev := ev.(type) {
		case *target.EventTargetCreated:
			info := ev.TargetInfo
			if info.BrowserContextID == s.contextID && info.Type == "page" && info.TargetID != s.targetID {
				w.opened[info.TargetID] = true
			}
		case *target.EventTargetDestroyed:
			w.closed[ev.TargetID] = true
		}
	})
	if err != nil {
		t.Fatalf("listen to the tab: %v", err)
	}
	return w
}

// waitAllClosed waits until at least one tab has opened and every tab that opened has closed again.
func (w *tabWatch) waitAllClosed(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w.mu.Lock()
		opened, open := len(w.opened), 0
		for id := range w.opened {
			if !w.closed[id] {
				open++
			}
		}
		w.mu.Unlock()
		if opened > 0 && open == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after 5 s, %d tabs had opened and %d were still open; want at least one opened and none open",
				opened, open)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// pageTargets lists the page targets in the session's browser context.
func pageTargets(t *testing.T, b *Browser, s *Session) []target.ID {
	t.Helper()
	res, err := cdp.Call(t.Context(), b.cdpBrowser(), target.GetTargets, target.GetTargetsParams{})
	if err != nil {
		t.Fatalf("Target.getTargets: %v", err)
	}
	var ids []target.ID
	for _, info := range res.TargetInfos {
		if info.BrowserContextID == s.contextID && info.Type == "page" {
			ids = append(ids, info.TargetID)
		}
	}
	return ids
}

func assertOnlyItsTab(t *testing.T, b *Browser, s *Session) {
	t.Helper()
	if got := pageTargets(t, b, s); !slices.Equal(got, []target.ID{s.targetID}) {
		t.Errorf("page targets in the session's context = %v, want only its tab %s", got, s.targetID)
	}
}

const popupClosedNote = "A new tab the page opened was closed. Use navigate to open a page in this tab."

func TestWindowOpenFromAClickIsClosed(t *testing.T) {
	b := connect(t)
	s := newSession(t, b)
	navigate(t, s, "http://testpages/popup.html")
	tabs := watchTabs(t, s)

	clickOn(t, s, "open a window", `button "Open a window"`)
	tabs.waitAllClosed(t)
	assertOnlyItsTab(t, b, s)
	if notes := takeNotes(t, s); !slices.Contains(notes, popupClosedNote) {
		t.Errorf("notes = %q, want %q", notes, popupClosedNote)
	}
}

func TestTargetBlankLinkIsClosed(t *testing.T) {
	b := connect(t)
	s := newSession(t, b)
	navigate(t, s, "http://testpages/popup.html")
	tabs := watchTabs(t, s)

	clickOn(t, s, "new tab", `link "Open in a new tab"`)
	tabs.waitAllClosed(t)
	assertOnlyItsTab(t, b, s)
	if got := eval(t, s, "document.title"); got != "popup test page" {
		t.Errorf("after the click, the tab's title = %#v, want the popup page still", got)
	}
}

// Every session hears about every tab in the browser, so each must close only the extra tabs of its own context.
func TestSessionsDoNotCloseEachOthersTabs(t *testing.T) {
	b := connect(t)
	// other hears a's tab open. a hears of other's tab too, in the list of existing targets a tab gets when it
	// attaches. a opens first, so other's window covers it. The click in a must still land, which needs Chromium's
	// --disable-backgrounding-occluded-windows. Without it, a covered window counts as hidden and drops clicks.
	a := newSession(t, b)
	other := newSession(t, b)
	navigate(t, a, "http://testpages/popup.html")
	navigate(t, other, testPage)
	tabs := watchTabs(t, a)

	clickOn(t, a, "open a window", `button "Open a window"`)
	tabs.waitAllClosed(t)
	assertOnlyItsTab(t, b, a)
	assertOnlyItsTab(t, b, other)
	if got := eval(t, other, "document.title"); got != "monitor test page" {
		t.Errorf("the other session's title = %#v, want %q", got, "monitor test page")
	}
}

func TestDownloadsAreDenied(t *testing.T) {
	b := connect(t)
	s := newSession(t, b)
	navigate(t, s, "http://testpages/download.html")

	// Download events don't name a context, so the session's downloads are the ones its tab's frame starts.
	var mu sync.Mutex
	began := map[string]bool{}
	var ended []cdpbrowser.DownloadProgressState
	ctx, cancel := context.WithCancel(s.conn)
	defer cancel()
	err := chromedp.ListenBrowser(ctx, func(ev any) {
		mu.Lock()
		defer mu.Unlock()
		switch ev := ev.(type) {
		case *cdpbrowser.EventDownloadWillBegin:
			if ev.FrameID == cdp.FrameID(s.targetID) {
				began[ev.GUID] = true
			}
		case *cdpbrowser.EventDownloadProgress:
			if began[ev.GUID] && ev.State != cdpbrowser.DownloadProgressStateInProgress {
				ended = append(ended, ev.State)
			}
		}
	})
	if err != nil {
		t.Fatalf("listen to the browser: %v", err)
	}

	clickOn(t, s, "download", `link "Download the file"`)
	// Chromium reports a denied download as one that begins and is cancelled straight away. Seeing it begin shows the
	// click did start a download, so that the cancellation is the denial at work.
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		got := slices.Clone(ended)
		mu.Unlock()
		if len(got) > 0 {
			if !slices.Equal(got, []cdpbrowser.DownloadProgressState{cdpbrowser.DownloadProgressStateCanceled}) {
				t.Errorf("the download ended as %v, want canceled", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("after 5 s, no download from the tab had ended; want one that began and was cancelled")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestAlertIsDismissedAndNoted(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/dialog.html")
	ref := refOn(t, find(t, s, "say hi"), `button "Say hi"`)

	// A click whose handler opens a dialog doesn't return until the dialog closes, so the bound turns a hang into a
	// failure.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := s.ClickRef(ctx, ref); err != nil {
		t.Fatalf("ClickRef on the button that calls alert(): %v", err)
	}
	if got := eval(t, s, "document.body.dataset.alerted"); got != "yes" {
		t.Errorf("data-alerted = %#v, want %q: the handler did not get past alert()", got, "yes")
	}
	want := []string{"A dialog was dismissed: alert"}
	if notes := takeNotes(t, s); !slices.Equal(notes, want) {
		t.Errorf("notes = %q, want %q", notes, want)
	}
	if notes := takeNotes(t, s); len(notes) != 0 {
		t.Errorf("notes taken a second time = %q, want none", notes)
	}
}

// Dismissing a beforeunload dialog would cancel the navigation. A page could then keep the tab, even off the site
// when the site lock sends it to about:blank. It is accepted instead.
func TestBeforeUnloadDoesNotKeepTheTabOnThePage(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/beforeunload.html")
	clickOn(t, s, "click me", `button "Click me"`)

	navigate(t, s, testPage)
	if got := eval(t, s, "document.title"); got != "monitor test page" {
		t.Errorf("after navigating away, document.title = %#v, want %q", got, "monitor test page")
	}
	want := []string{"A dialog was dismissed: beforeunload"}
	if notes := takeNotes(t, s); !slices.Equal(notes, want) {
		t.Errorf("notes = %q, want %q", notes, want)
	}
}
