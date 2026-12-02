//go:build integration

package monitor

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"changedetection/internal/browser"
	"changedetection/internal/policy"
)

// The test stack's browser, as seen from a container on the sandbox network.
const cdpAddr = "browser:9223"

// Built by hand, because SiteOf refuses "testpages": it has no registrable domain.
var testSite = policy.Site{Domain: "testpages"}

func TestBrowserRunnerPageTextReadsTheVisibleText(t *testing.T) {
	// Not t.Context(): it ends before cleanups run, and sessions must be closed while the connection is still up.
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	b, err := browser.Connect(ctx, cdpAddr)
	if err != nil {
		t.Fatalf("Connect(%q): %v", cdpAddr, err)
	}
	r := BrowserRunner{Browser: b, Logger: slog.New(slog.NewTextHandler(t.Output(), nil))}

	text, err := r.PageText(t.Context(), testSite, "http://testpages/product.html")
	if err != nil {
		t.Fatalf("PageText: %v", err)
	}
	for _, want := range []string{"Test Switch", "Price: $59.00", "Sold out"} {
		if !strings.Contains(text, want) {
			t.Errorf("PageText = %q, want it to contain %q", text, want)
		}
	}
	// Only visible text: the product JSON in its script tag isn't.
	if strings.Contains(text, `"available"`) {
		t.Errorf("PageText = %q, want no script contents", text)
	}

	if _, err := r.PageText(t.Context(), testSite, "https://elsewhere.example/"); err == nil {
		t.Error("PageText of a URL off the site = nil error, want a refusal")
	}
}
