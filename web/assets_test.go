package web

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

const fontFile = "fonts/inter-latin-wght-normal.woff2"

func versionOf(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])[:12]
}

func TestURLCarriesTheHashOfTheFilesContent(t *testing.T) {
	body, err := static.ReadFile("static/datastar.js")
	if err != nil {
		t.Fatal(err)
	}
	want := "/static/datastar.js?v=" + versionOf(body)
	if got := URL("datastar.js"); got != want {
		t.Errorf("URL(datastar.js) = %q, want %q", got, want)
	}
}

func TestStylesheetLoadsTheFontByItsVersionedURL(t *testing.T) {
	css, ok := Lookup("app.css")
	if !ok {
		t.Fatal("app.css isn't an asset")
	}
	if want := `url("` + URL(fontFile) + `")`; !strings.Contains(string(css.Body), want) {
		t.Errorf("app.css doesn't contain %s", want)
	}
	// The stylesheet's version must cover the rewritten URL, or a new font would leave the old stylesheet cached.
	if css.Version != versionOf(css.Body) {
		t.Errorf("app.css has version %s, want the hash of what is served, %s", css.Version, versionOf(css.Body))
	}
}

// The dark colors appear twice in app.css: once for a dark device and once for Dark picked in Settings.
func TestStylesheetsTwoDarkThemesHaveTheSameColors(t *testing.T) {
	css, ok := Lookup("app.css")
	if !ok {
		t.Fatal("app.css isn't an asset")
	}
	device := declarations(t, string(css.Body), `:root:not([data-theme="light"]) {`)
	picked := strings.TrimSpace(
		strings.TrimPrefix(declarations(t, string(css.Body), `:root[data-theme="dark"] {`), "color-scheme: dark;"),
	)
	if device == "" || device != picked {
		t.Errorf("the dark colors differ.\nFor a dark device: %s\nFor Dark picked in Settings: %s", device, picked)
	}
}

// declarations returns the declarations of the first rule that starts with selector, with whitespace collapsed.
func declarations(t *testing.T, css, selector string) string {
	t.Helper()
	_, rest, found := strings.Cut(css, selector)
	if !found {
		t.Fatalf("app.css has no rule %s", selector)
	}
	body, _, _ := strings.Cut(rest, "}")
	return strings.Join(strings.Fields(body), " ")
}
