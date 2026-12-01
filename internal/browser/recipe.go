package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// Variables, so that tests can shorten them.
var (
	// recipeLoadTimeout bounds loading the recipe's URL, up to the main document's DOMContentLoaded.
	recipeLoadTimeout = 30 * time.Second
	// recipeExtractWindow covers content that a script renders after DOMContentLoaded.
	recipeExtractWindow = 15 * time.Second
)

const recipeRetryEvery = 500 * time.Millisecond

// Recipe answers a monitor's question without a model: load URL, then evaluate ExtractJS for a short string.
type Recipe struct {
	URL       string
	ExtractJS string
}

// OutcomeKind is how a recipe run ended.
type OutcomeKind string

const (
	// OK means the recipe produced an extract.
	OK OutcomeKind = "ok"
	// Transient means the page couldn't be read just now, and a later run may succeed with the same recipe.
	Transient OutcomeKind = "transient"
	// RecipeFailure means the site answered, but the recipe no longer gets an extract from it.
	RecipeFailure OutcomeKind = "recipe_failure"
)

// RecipeOutcome is the result of a recipe run. Extract is set when Kind is OK. Otherwise Err is a short reason that
// can be shown to people and to the model.
type RecipeOutcome struct {
	Kind    OutcomeKind
	Extract string
	Err     string
}

var errBrowserLost = errors.New("lost the connection to the browser")

// RunRecipe loads the recipe's URL and evaluates its ExtractJS, retrying while the script throws or returns nothing.
// It waits for the main document's DOMContentLoaded rather than its load event, because images and video don't
// change an extract. The main document must be on the session's site.
func (s *Session) RunRecipe(ctx context.Context, r Recipe) RecipeOutcome {
	// chromedp ends the tab's context when the connection to the browser is lost. The run ends with it, so that a
	// wait between attempts ends too and the outcome names the loss.
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	defer context.AfterFunc(s.tabCtx, func() { cancel(errBrowserLost) })()

	status, errorText, err := s.loadDocument(work, r.URL)
	if err != nil {
		return interrupted(ctx, work, err)
	}
	frame, err := s.mainFrame(work)
	if err != nil {
		return interrupted(ctx, work, err)
	}
	// A navigation that failed before it committed leaves the fresh tab on about:blank.
	if url := documentURL(frame); url != blankPage && !s.site.Allows(url) {
		return RecipeOutcome{Kind: RecipeFailure, Err: "redirected off the site to " + url}
	}
	switch {
	case status == http.StatusForbidden || status == http.StatusTooManyRequests ||
		status >= http.StatusInternalServerError:
		return RecipeOutcome{Kind: Transient, Err: statusText(status)}
	case status >= http.StatusBadRequest:
		return RecipeOutcome{Kind: RecipeFailure, Err: statusText(status)}
	}
	if errorText != "" {
		return RecipeOutcome{Kind: Transient, Err: "the page failed to load: " + errorText}
	}
	return s.extract(ctx, work, r.ExtractJS)
}

// extract evaluates js until it returns something, for up to recipeExtractWindow.
func (s *Session) extract(ctx, work context.Context, js string) RecipeOutcome {
	deadline := time.Now().Add(recipeExtractWindow)
	for {
		v, err := s.EvalOnSite(work, js)
		if errors.Is(err, ErrLeftSite) {
			return RecipeOutcome{Kind: RecipeFailure, Err: err.Error()}
		}
		if work.Err() != nil {
			return interrupted(ctx, work, err)
		}
		if err == nil {
			if extract, empty := extractString(v); !empty {
				return RecipeOutcome{Kind: OK, Extract: extract}
			}
		}
		if time.Now().After(deadline) {
			if err != nil {
				return RecipeOutcome{
					Kind: RecipeFailure,
					Err:  fmt.Sprintf("extract_js kept failing for %s: %v", recipeExtractWindow, err),
				}
			}
			return RecipeOutcome{
				Kind: RecipeFailure,
				Err:  fmt.Sprintf("extract_js returned nothing for %s", recipeExtractWindow),
			}
		}
		if err := sleep(work, recipeRetryEvery); err != nil {
			return interrupted(ctx, work, err)
		}
	}
}

// interrupted is the outcome of a run cut short by err. ctx is the caller's context and work the run's, which ends
// when the connection to the browser is lost.
func interrupted(ctx, work context.Context, err error) RecipeOutcome {
	switch {
	case ctx.Err() != nil:
		return RecipeOutcome{Kind: Transient, Err: "the check was cancelled"}
	case work.Err() != nil:
		return RecipeOutcome{Kind: Transient, Err: context.Cause(work).Error()}
	}
	return RecipeOutcome{Kind: Transient, Err: err.Error()}
}

func statusText(status int64) string {
	return fmt.Sprintf("the page answered HTTP %d %s", status, http.StatusText(int(status)))
}

// loadDocument navigates the tab to url and waits for the main document's DOMContentLoaded, for up to
// recipeLoadTimeout. It returns the HTTP status of the document's final response (0 if none arrived), and Chromium's
// error text when the navigation failed.
func (s *Session) loadDocument(ctx context.Context, url string) (int64, string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, recipeLoadTimeout,
		fmt.Errorf("the page did not load within %s", recipeLoadTimeout))
	defer cancel()

	frame, err := s.mainFrame(ctx)
	if err != nil {
		return 0, "", causeOf(ctx, err)
	}
	loads := newDocumentLoads(frame.ID)
	listenCtx, stopListening := context.WithCancel(s.tabCtx)
	defer stopListening()
	if err = chromedp.Listen(listenCtx, loads.record); err != nil {
		return 0, "", causeOf(ctx, err)
	}

	nav, err := cdp.Call(ctx, s.cdpTab(), page.Navigate, page.NavigateParams{URL: url})
	if err != nil {
		return 0, "", causeOf(ctx, err)
	}
	loaderID, errorText := nav.LoaderID, nav.ErrorText
	for {
		status, done := loads.of(loaderID)
		// A failed navigation never reaches DOMContentLoaded, but its response, as for an HTTP error with no body,
		// arrived before Page.navigate returned.
		if done || errorText != "" {
			return status, errorText, nil
		}
		select {
		case <-loads.changed:
		case <-ctx.Done():
			return 0, "", context.Cause(ctx)
		}
	}
}

// documentLoads records, by loader, the final response status and the DOMContentLoaded of documents loading in one
// frame. Events can arrive before Page.navigate returns the loader ID that picks out this navigation's, so they are
// kept by loader. A redirect stays in the same loader, and only its final response raises responseReceived.
type documentLoads struct {
	frameID cdp.FrameID
	// changed has a value waiting when a document has reached DOMContentLoaded since it was last received from.
	changed chan struct{}

	mu       sync.Mutex
	statuses map[cdp.LoaderID]int64
	ready    map[cdp.LoaderID]bool
}

func newDocumentLoads(frameID cdp.FrameID) *documentLoads {
	return &documentLoads{
		frameID:  frameID,
		changed:  make(chan struct{}, 1),
		statuses: map[cdp.LoaderID]int64{},
		ready:    map[cdp.LoaderID]bool{},
	}
}

// record is the chromedp listener that keeps the frame's document responses and DOMContentLoaded events.
func (d *documentLoads) record(ev any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch ev := ev.(type) {
	case *network.EventResponseReceived:
		if ev.FrameID == d.frameID && ev.Type == network.ResourceTypeDocument {
			d.statuses[ev.LoaderID] = ev.Response.Status
		}
	case *page.EventLifecycleEvent:
		if ev.FrameID == d.frameID && ev.Name == "DOMContentLoaded" {
			d.ready[ev.LoaderID] = true
			select {
			case d.changed <- struct{}{}:
			default:
			}
		}
	}
}

// of returns the status of loaderID's final response, 0 if none has arrived, and whether its document has reached
// DOMContentLoaded.
func (d *documentLoads) of(loaderID cdp.LoaderID) (int64, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.statuses[loaderID], d.ready[loaderID]
}

// causeOf returns why ctx ended when err came from that, and err otherwise.
func causeOf(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return err
}

// extractString turns an evaluated value into the extract a check compares: a string as it is, anything else as
// JSON. It reports whether the value counts as empty.
func extractString(v any) (string, bool) {
	if v == nil {
		return "", true
	}
	s, ok := v.(string)
	if !ok {
		data, err := json.Marshal(v)
		if err != nil {
			// The value came from decoding JSON, so it always encodes again.
			panic(fmt.Sprintf("browser: re-encode an evaluated value: %v", err))
		}
		s = string(data)
	}
	return s, strings.TrimSpace(s) == ""
}
