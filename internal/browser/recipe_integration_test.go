//go:build integration

package browser

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"changedetection/internal/policy"
)

// The test container's network alias. The browser reaches a server in this test through the proxy, which allows the
// sandbox network in the test stack.
var inttestSite = policy.Site{Domain: "inttest"}

// serve starts handler on port 80 of the test container and returns its base URL as the browser sees it. The proxy
// allows only ports 80 and 443, and the tests run one at a time, so each can have the port.
func serve(t *testing.T, handler http.Handler) string {
	t.Helper()
	l, err := net.Listen("tcp", "0.0.0.0:80")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: handler}}
	srv.Start()
	t.Cleanup(func() {
		// Close waits for handlers, and some handlers stall until their connection closes.
		srv.CloseClientConnections()
		srv.Close()
	})
	return "http://inttest"
}

// htmlPage serves html at every path.
func htmlPage(html string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, html)
	}
}

// stall holds the request open until the connection closes.
func stall(r *http.Request) {
	<-r.Context().Done()
}

// shorten sets a time limit for one test.
func shorten(t *testing.T, limit *time.Duration, d time.Duration) {
	t.Helper()
	old := *limit
	*limit = d
	t.Cleanup(func() { *limit = old })
}

// runRecipe serves handler, runs a recipe for path on it in a fresh session and reports how long the run took.
func runRecipe(t *testing.T, handler http.Handler, path, js string) (RecipeOutcome, time.Duration) {
	t.Helper()
	return runRecipeCtx(t.Context(), t, handler, path, js)
}

func runRecipeCtx(
	ctx context.Context,
	t *testing.T,
	handler http.Handler,
	path, js string,
) (RecipeOutcome, time.Duration) {
	t.Helper()
	base := serve(t, handler)
	s, err := connect(t).NewSession(t.Context(), inttestSite)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	start := time.Now()
	out := s.RunRecipe(ctx, Recipe{URL: base + path, ExtractJS: js})
	return out, time.Since(start)
}

func wantOK(t *testing.T, got RecipeOutcome, extract string) {
	t.Helper()
	if got.Kind != OK || got.Extract != extract {
		t.Errorf("RunRecipe = %+v, want OK with extract %q", got, extract)
	}
}

func wantKind(t *testing.T, got RecipeOutcome, kind OutcomeKind, errPart string) {
	t.Helper()
	if got.Kind != kind || !strings.Contains(got.Err, errPart) || got.Extract != "" {
		t.Errorf("RunRecipe = %+v, want %s with an error containing %q", got, kind, errPart)
	}
}

func TestTheBrowserReachesTheTestsOwnServer(t *testing.T) {
	base := serve(t, htmlPage("<title>inttest</title>"))
	s, err := connect(t).NewSession(t.Context(), inttestSite)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	navigate(t, s, base+"/")
	if got := eval(t, s, "document.title"); got != "inttest" {
		t.Errorf("title = %#v, want %q", got, "inttest")
	}
}

func TestRecipeReadsAStaticPage(t *testing.T) {
	got, _ := runRecipe(t, htmlPage(`<p id="price">€42</p>`), "/", `document.getElementById("price").textContent`)
	wantOK(t, got, "€42")
}

func TestRecipeRetriesUntilAScriptRendersTheContent(t *testing.T) {
	html := `<script>
		setTimeout(() => document.body.insertAdjacentHTML("beforeend", '<p id="stock">in stock</p>'), 3000);
	</script>`
	got, took := runRecipe(t, htmlPage(html), "/", `document.getElementById("stock").textContent`)
	wantOK(t, got, "in stock")
	if took < 3*time.Second {
		t.Errorf("RunRecipe took %s, before the content was rendered", took)
	}
}

func TestRecipeDoesNotWaitForImages(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", htmlPage(`<img src="/slow.png"><p id="ready">ready</p>`))
	mux.HandleFunc("/slow.png", func(_ http.ResponseWriter, r *http.Request) { stall(r) })
	got, took := runRecipe(t, mux, "/", `document.getElementById("ready").textContent`)
	wantOK(t, got, "ready")
	// The load event never fires, so a runner that waited for it would take the full load limit.
	if took > 5*time.Second {
		t.Errorf("RunRecipe took %s, want well under the %s load limit", took, recipeLoadTimeout)
	}
}

func TestRecipeReturnsAnObjectAsJSON(t *testing.T) {
	got, _ := runRecipe(t, htmlPage(`<p>x</p>`), "/", `({available: false, price: 42})`)
	wantOK(t, got, `{"available":false,"price":42}`)
}

func TestRecipeThatKeepsThrowingFails(t *testing.T) {
	shorten(t, &recipeExtractWindow, 2*time.Second)
	got, took := runRecipe(t, htmlPage(`<p>x</p>`), "/", `throw new Error("no price here")`)
	wantKind(t, got, RecipeFailure, "no price here")
	if took < 2*time.Second || took > 4*time.Second {
		t.Errorf("RunRecipe took %s, want about the 2s extraction window", took)
	}
}

func TestRecipeThatReturnsNothingFails(t *testing.T) {
	shorten(t, &recipeExtractWindow, 2*time.Second)
	got, took := runRecipe(t, htmlPage(`<p>x</p>`), "/", `""`)
	wantKind(t, got, RecipeFailure, "returned nothing")
	if took < 2*time.Second || took > 4*time.Second {
		t.Errorf("RunRecipe took %s, want about the 2s extraction window", took)
	}
}

func TestRecipeStatuses(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		kind   OutcomeKind
	}{
		{"404", http.StatusNotFound, "<p>Not here</p>", RecipeFailure},
		// With no body, Chromium shows its own error page and reports the navigation as failed.
		{"404 with no body", http.StatusNotFound, "", RecipeFailure},
		{"410", http.StatusGone, "<p>Gone</p>", RecipeFailure},
		{"403", http.StatusForbidden, "<p>Forbidden</p>", Transient},
		{"429", http.StatusTooManyRequests, "<p>Slow down</p>", Transient},
		{"503", http.StatusServiceUnavailable, "<p>Back soon</p>", Transient},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(tt.status)
				io.WriteString(w, tt.body)
			})
			got, _ := runRecipe(t, handler, "/", `document.body.innerText`)
			wantKind(t, got, tt.kind, "HTTP "+strconv.Itoa(tt.status))
		})
	}
}

func TestRecipeRedirectedOffTheSiteFails(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://example.com/", http.StatusFound)
	})
	got, _ := runRecipe(t, handler, "/", `document.title`)
	// Chromium upgrades the navigation to https on its own when the host supports it.
	wantKind(t, got, RecipeFailure, "redirected off the site to ")
	if !strings.HasSuffix(got.Err, "://example.com/") {
		t.Errorf("RunRecipe's error = %q, want it to name example.com", got.Err)
	}
}

func TestRecipeFollowsARedirectOnTheSite(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/old", http.RedirectHandler("/new", http.StatusMovedPermanently))
	mux.HandleFunc("/new", htmlPage(`<p id="where">new</p>`))
	got, _ := runRecipe(t, mux, "/old", `document.getElementById("where").textContent`)
	wantOK(t, got, "new")
}

func TestRecipeWhosePageLeavesTheSiteFails(t *testing.T) {
	html := `<script>setTimeout(() => { location.href = "http://testpages/index.html" }, 1000)</script>`
	got, _ := runRecipe(t, htmlPage(html), "/", `document.getElementById("never").textContent`)
	wantKind(t, got, RecipeFailure, "left the site")
}

func TestRecipeWhosePageStallsBeforeDOMContentLoadedIsTransient(t *testing.T) {
	shorten(t, &recipeLoadTimeout, 3*time.Second)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<html><head><title>Slow</title>")
		w.(http.Flusher).Flush()
		stall(r)
	})
	got, took := runRecipe(t, handler, "/", `document.title`)
	wantKind(t, got, Transient, "did not load within 3s")
	if took < 3*time.Second || took > 5*time.Second {
		t.Errorf("RunRecipe took %s, want about the 3s load limit", took)
	}
}

func TestRecipeCancelledByTheCallerIsTransient(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { stall(r) })
	got, _ := runRecipeCtx(ctx, t, handler, "/", `document.title`)
	wantKind(t, got, Transient, "cancelled")
}
