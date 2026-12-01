//go:build integration

package browser

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"strings"
	"testing"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/target"

	"changedetection/internal/policy"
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
	_, product, _, _, _, err := cdpbrowser.GetVersion().Do(b.onBrowser(t.Context()))
	if err != nil {
		t.Fatalf("Browser.getVersion: %v", err)
	}
	if !strings.Contains(product, "Chrome") {
		t.Errorf("product = %q, want a Chrome version", product)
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
	infos, err := target.GetTargets().Do(b.onBrowser(t.Context()))
	if err != nil {
		t.Fatalf("Target.getTargets: %v", err)
	}
	for _, info := range infos {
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
