package web

import (
	"crypto/rand"
	"net/http"
	"strings"

	"github.com/a-h/templ"
)

// csp is the Content Security Policy, with the response's nonce in place of %s.
//
// It lets a page load only the app's own files, and nothing may frame it.
//   - Scripts: Datastar compiles each data-* expression into a script tagged with the nonce from <html data-nonce>,
//     so the policy needs no 'unsafe-eval'.
//   - Styles: inline style attributes are allowed, because data-show starts with style="display: none". Style
//     elements aren't.
//   - Images: data: is for the empty icon, which stops the browser asking for /favicon.ico.
//
// The policy can't stop an injected data-* attribute, since Datastar runs those itself. templ's escaping prevents
// that.
var csp = strings.Join([]string{
	"default-src 'none'",
	"script-src 'self' 'nonce-%s'",
	"style-src 'self'",
	"style-src-attr 'unsafe-inline'",
	"img-src 'self' data:",
	"font-src 'self'",
	"connect-src 'self'",
	"base-uri 'none'",
	"form-action 'self'",
	"frame-ancestors 'none'",
}, "; ")

// securityHeaders sets the headers that limit what a page may load and who may use it. Each response gets a new
// nonce, which the page's layout reads from the context.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := rand.Text()
		h := w.Header()
		h.Set("Content-Security-Policy", strings.Replace(csp, "%s", nonce, 1))
		h.Set("X-Content-Type-Options", "nosniff")
		// Links lead to the monitored sites, which needn't see the app's addresses.
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r.WithContext(templ.WithNonce(r.Context(), nonce)))
	})
}
