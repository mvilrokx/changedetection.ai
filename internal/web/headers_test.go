package web

import (
	"net/http"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// wantCSP is the policy with the nonce left as %s.
const wantCSP = "default-src 'none'; script-src 'self' 'nonce-%s'; style-src 'self'; style-src-attr 'unsafe-inline'; " +
	"img-src 'self' data:; font-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; " +
	"frame-ancestors 'none'"

func TestResponsesSendTheSecurityHeaders(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/", "/static/app.css", "/no-such-page"} {
		rec := e.do(t, http.MethodGet, path, nil)
		for key, want := range map[string]string{
			"X-Content-Type-Options":       "nosniff",
			"Referrer-Policy":              "no-referrer",
			"Cross-Origin-Opener-Policy":   "same-origin",
			"Cross-Origin-Resource-Policy": "same-origin",
		} {
			if got := rec.Header().Get(key); got != want {
				t.Errorf("GET %s: %s %q, want %q", path, key, got, want)
			}
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("GET %s: no Content-Security-Policy", path)
		}
	}
}

// Datastar compiles the page's expressions into scripts. It tags each with the nonce from <html data-nonce>, so the
// policy lets them run without 'unsafe-eval'.
func TestPagesCarryTheNonceFromThePolicy(t *testing.T) {
	e := newEnv(t)
	var nonces []string
	for range 2 {
		rec := e.do(t, http.MethodGet, "/", nil)
		doc, err := html.Parse(strings.NewReader(rec.Body.String()))
		if err != nil {
			t.Fatal(err)
		}
		root := elements(doc, func(n *html.Node) bool { return n.Data == "html" })
		nonce := attr(root[0], "data-nonce")
		if len(nonce) < 22 {
			t.Fatalf("<html data-nonce=%q>, want a random nonce of at least 128 bits", nonce)
		}
		if got, want := rec.Header().
			Get("Content-Security-Policy"),
			strings.Replace(
				wantCSP,
				"%s",
				nonce,
				1,
			); got != want {
			t.Errorf("Content-Security-Policy:\n got %s\nwant %s", got, want)
		}
		nonces = append(nonces, nonce)
	}
	if nonces[0] == nonces[1] {
		t.Error("two pages got the same nonce, want a new one for each response")
	}
}
