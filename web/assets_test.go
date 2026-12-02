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
