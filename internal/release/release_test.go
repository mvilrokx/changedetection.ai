package release

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewerNamesTheLatestReleaseOnlyWhenItIsNewer(t *testing.T) {
	for _, c := range []struct{ current, latest, want string }{
		{"v0.2.2", "v0.2.3", "v0.2.3"},
		{"v0.2.2", "v0.2.2", ""},
		{"v0.2.3", "v0.2.2", ""},
		{"v0.9.0", "v0.10.0", "v0.10.0"},
		// git describe names a build after a tag by the tag, its distance and its commit.
		{"v0.2.2-3-gabc1234", "v0.2.3", "v0.2.3"},
		{"v0.2.2-3-gabc1234", "v0.2.2", ""},
		{"v0.2.2-dirty", "v0.2.2", ""},
		// A development build, or no answer from GitHub yet, compares with nothing.
		{"dev", "v0.2.3", ""},
		{"v0.2.2", "", ""},
	} {
		if got := newer(c.current, c.latest); got != c.want {
			t.Errorf("newer(%q, %q) = %q, want %q", c.current, c.latest, got, c.want)
		}
	}
}

// github.com redirects the latest release to its page. The checker reads the tag from that address and doesn't follow
// it.
func TestCheckReadsTheTagFromTheRedirect(t *testing.T) {
	srv := redirectTo(t, "https://github.com/owner/repo/releases/tag/v0.2.3")
	c := NewChecker(srv.URL, slog.New(slog.DiscardHandler))

	if err := c.Check(t.Context()); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if got := c.Latest(); got != "v0.2.3" {
		t.Errorf("Latest() = %q, want v0.2.3", got)
	}
}

func TestCheckRefusesAnAnswerThatNamesNoRelease(t *testing.T) {
	for _, location := range []string{
		"https://github.com/owner/repo/releases",
		"https://github.com/owner/repo/releases/tag/<script>",
		"",
	} {
		c := NewChecker(redirectTo(t, location).URL, slog.New(slog.DiscardHandler))
		if err := c.Check(t.Context()); err == nil {
			t.Errorf("Check with a redirect to %q = nil, want an error", location)
		}
		if got := c.Latest(); got != "" {
			t.Errorf("Latest() after a redirect to %q = %q, want nothing", location, got)
		}
	}
}

func TestCheckFailsWhenGitHubFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	c := NewChecker(srv.URL, slog.New(slog.DiscardHandler))

	if err := c.Check(t.Context()); err == nil {
		t.Error("Check when GitHub answers 503 = nil, want an error")
	}
}

// redirectTo is a stand-in for github.com that redirects every request to location, or answers 302 without a
// Location when it's empty.
func redirectTo(t *testing.T, location string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("the checker sent %s, want HEAD: it needs only the redirect", r.Method)
		}
		if location != "" {
			w.Header().Set("Location", location)
		}
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}
