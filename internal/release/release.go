// Package release knows which release the app was built from, and asks GitHub once a day whether a newer one exists.
package release

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/semver"
)

// Version is the release the binary was built from, as git describe names it, such as v0.2.3 or v0.2.3-4-gabc1234.
// The build sets it with -ldflags "-X changedetection/internal/release.Version=…". Without that, it's "dev".
var Version = "dev"

const (
	// Repo is the GitHub repository the releases come from.
	Repo = "mvilrokx/changedetection.ai"
	// LatestURL redirects to the newest release's page, whose address ends in its tag. It's a page on github.com, not
	// the API, so a daily check needs no token and meets no rate limit.
	LatestURL = "https://github.com/" + Repo + "/releases/latest"

	checkTimeout = 15 * time.Second
)

// tag is a release tag. GitHub's answer is checked against it, because the settings page shows the tag in a link.
var tag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// Checker remembers the newest release's tag, as GitHub last named it.
type Checker struct {
	url    string
	client *http.Client
	log    *slog.Logger

	mu     sync.Mutex
	latest string
}

// NewChecker returns a checker that asks url, which is LatestURL outside tests.
func NewChecker(url string, logger *slog.Logger) *Checker {
	return &Checker{
		url: url,
		client: &http.Client{
			Timeout: checkTimeout,
			// The redirect is the answer, so it isn't followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		log: logger,
	}
}

// Run checks now, and then every interval until ctx ends. A failed check is logged, and the next one tries again.
func (c *Checker) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := c.Check(ctx); err != nil {
			c.log.WarnContext(ctx, "release: couldn't find out whether a newer release exists", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Check asks GitHub for the newest release's tag once.
func (c *Checker) Check(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.url, nil)
	if err != nil {
		return fmt.Errorf("release: build the request: %w", err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("release: ask GitHub: %w", err)
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("release: close the answer: %w", err)
	}
	if resp.StatusCode != http.StatusFound {
		return fmt.Errorf("release: GitHub answered %s, want a redirect to the newest release", resp.Status)
	}
	latest := path.Base(resp.Header.Get("Location"))
	if !tag.MatchString(latest) {
		return errors.New("release: GitHub's redirect doesn't end in a release tag")
	}
	c.mu.Lock()
	c.latest = latest
	c.mu.Unlock()
	return nil
}

// Latest is the newest release's tag, or empty before the first successful check.
func (c *Checker) Latest() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

// Version is the release this binary was built from. It's a method, so that the UI can take a stand-in.
func (*Checker) Version() string { return Version }

// Newer is the newest release's tag when it's newer than this build, and empty otherwise.
func (c *Checker) Newer() string {
	return newer(Version, c.Latest())
}

// newer returns latest when it's a newer release than current. current may carry git describe's suffix, which
// names a build after its tag. A development build compares with nothing.
func newer(current, latest string) string {
	base, _, _ := strings.Cut(current, "-")
	if !semver.IsValid(base) || !semver.IsValid(latest) || semver.Compare(latest, base) <= 0 {
		return ""
	}
	return latest
}
