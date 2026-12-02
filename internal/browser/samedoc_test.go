package browser

import (
	"errors"
	"testing"

	"changedetection/internal/policy"

	"github.com/chromedp/cdproto/cdp"
)

func TestSameDocumentOnSite(t *testing.T) {
	site := policy.Site{Domain: "firewalla.com"}
	onSite := &cdp.Frame{LoaderID: "A", URL: "https://firewalla.com/products/x"}
	tests := []struct {
		name          string
		before, after *cdp.Frame
		wantErr       bool
	}{
		{"same on-site document", onSite, onSite, false},
		{
			"same document, fragment changed",
			onSite,
			&cdp.Frame{LoaderID: "A", URL: "https://firewalla.com/products/x", URLFragment: "#b"},
			false,
		},
		{
			"started off the site",
			&cdp.Frame{LoaderID: "A", URL: "https://evil.com/"},
			&cdp.Frame{LoaderID: "A", URL: "https://evil.com/"},
			true,
		},
		{"navigated off the site meanwhile", onSite, &cdp.Frame{LoaderID: "B", URL: "https://evil.com/"}, true},
		{
			"reloaded another on-site document meanwhile",
			onSite,
			&cdp.Frame{LoaderID: "B", URL: "https://firewalla.com/products/x"},
			true,
		},
		{
			"failed load of an off-site URL",
			onSite,
			&cdp.Frame{LoaderID: "A", URL: "chrome-error://chromewebdata/", UnreachableURL: "https://evil.com/"},
			true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sameDocumentOnSite(site, tt.before, tt.after)
			if (err != nil) != tt.wantErr {
				t.Fatalf("sameDocumentOnSite() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !errors.Is(err, ErrLeftSite) {
				t.Errorf("error %v is not ErrLeftSite", err)
			}
		})
	}
}

func TestCapTextKeepsShortTextAndCutsLongText(t *testing.T) {
	if got := capText("short", maxPageTextChars, "[cut]"); got != "short" {
		t.Errorf("capText(short) = %q", got)
	}
	long := make([]byte, maxPageTextChars+10)
	for i := range long {
		long[i] = 'x'
	}
	got := capText(string(long), maxPageTextChars, "[cut]")
	if len(got) > maxPageTextChars {
		t.Errorf("len(capText(long)) = %d, want at most %d", len(got), maxPageTextChars)
	}
}
