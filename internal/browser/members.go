package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"changedetection/internal/policy"
)

// The members of the browser toolset that the agent enables. Their errors are shown to the model.

const (
	maxReadPageChars = 50_000
	maxPageTextChars = 50_000
	maxJSOutputChars = 10_000
	maxWaitSeconds   = 30
	// clickSettle gives a click's effects, such as a navigation, time to start before the next call reads the page.
	clickSettle = 500 * time.Millisecond
)

var hasScheme = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:`)

// ErrLeftSite means a script's result was thrown away because the tab was not on the site, or did not stay on the same
// document of the site while the script ran.
var ErrLeftSite = errors.New("the tab left the site")

// interactiveRoles are the roles read_page keeps with filter "interactive".
var interactiveRoles = map[string]bool{
	"link": true, "button": true, "textbox": true, "combobox": true, "checkbox": true, "radio": true, "option": true,
}

// GoTo is the navigate member: a URL on the site, or "back", "forward" or "reload". A URL with no scheme gets
// https://, as the tool documents.
func (s *Session) GoTo(ctx context.Context, to string) error {
	var err error
	switch to {
	case "back":
		err = s.history(ctx, -1)
	case "forward":
		err = s.history(ctx, +1)
	case "reload":
		err = s.runNavigation(ctx, chromedp.Reload())
	default:
		if !hasScheme.MatchString(to) {
			to = "https://" + to
		}
		if !s.site.Allows(to) {
			return fmt.Errorf("%s is not on %s. Stay on %s.", to, s.site.Domain, s.site.Domain)
		}
		err = s.runNavigation(ctx, chromedp.Navigate(to))
	}
	if err != nil {
		return fmt.Errorf("navigate to %s failed: %w", to, err)
	}
	return nil
}

// history moves through the tab's history by delta entries. chromedp's NavigateBack waits for a load event, which a
// page restored from the back/forward cache never fires, so this waits until the entry is current and loaded.
func (s *Session) history(ctx context.Context, delta int64) error {
	tab := s.onTab(ctx)
	current, entries, err := page.GetNavigationHistory().Do(tab)
	if err != nil {
		return err
	}
	want := current + delta
	if want < 0 || want >= int64(len(entries)) {
		return errors.New("there is no page in that direction of the history")
	}
	if err := page.NavigateToHistoryEntry(entries[want].ID).Do(tab); err != nil {
		return err
	}
	deadline := time.Now().Add(navigateTimeout)
	for {
		// While the tab switches documents, and sometimes renderer processes, these calls can fail, so an error
		// means "not yet" until the deadline.
		now, _, err := page.GetNavigationHistory().Do(tab)
		var state any
		if err == nil {
			state, err = s.Eval(ctx, "document.readyState")
		}
		if err == nil && now == want && state == "complete" {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("the page did not load within %s: %w", navigateTimeout, err)
			}
			return fmt.Errorf("the page did not load within %s", navigateTimeout)
		}
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

// ReadPage lists the page's accessibility tree, one node per line as `role "name" [ref_N]`, indented by depth.
// A ref stays the same across reads until the tab loads another document; left_click accepts it until then.
func (s *Session) ReadPage(ctx context.Context, interactiveOnly bool) (string, error) {
	if err := s.syncRefs(ctx); err != nil {
		return "", err
	}
	nodes, err := accessibility.GetFullAXTree().Do(s.onTab(ctx))
	if err != nil {
		return "", fmt.Errorf("read the accessibility tree: %w", err)
	}
	if len(nodes) == 0 {
		return "", errors.New("the page has no accessibility tree")
	}
	byID := make(map[accessibility.NodeID]*accessibility.Node, len(nodes))
	for _, n := range nodes {
		byID[n.NodeID] = n
	}

	var b strings.Builder
	var walk func(n *accessibility.Node, depth int, parentName string)
	walk = func(n *accessibility.Node, depth int, parentName string) {
		role := axString(n.Role)
		name := strings.Join(strings.Fields(axString(n.Name)), " ")
		// Text boxes, and text that repeats its parent's name, say nothing new and would double the output.
		repeats := role == "InlineTextBox" || (role == "StaticText" && name == parentName)
		if !n.Ignored && role != "" && !repeats && (!interactiveOnly || interactiveRoles[role]) {
			b.WriteString(strings.Repeat("  ", depth))
			b.WriteString(role)
			if name != "" {
				fmt.Fprintf(&b, " %q", name)
			}
			if n.BackendDOMNodeID != 0 {
				fmt.Fprintf(&b, " [%s]", s.refFor(n.BackendDOMNodeID))
			}
			b.WriteByte('\n')
			depth++
		}
		for _, id := range n.ChildIDs {
			if child, ok := byID[id]; ok {
				walk(child, depth, name)
			}
		}
	}
	// The first node is the document's root.
	walk(nodes[0], 0, "")
	return capText(b.String(), maxReadPageChars,
		`[The output was cut at 50,000 characters. Use filter "interactive" for a shorter list.]`), nil
}

// syncRefs forgets the refs when the tab has loaded another document since they were handed out.
func (s *Session) syncRefs(ctx context.Context) error {
	frame, err := s.mainFrame(ctx)
	if err != nil {
		return err
	}
	if s.refs == nil || frame.LoaderID != s.refsLoader {
		s.refs = map[string]cdp.BackendNodeID{}
		s.refOf = map[cdp.BackendNodeID]string{}
		s.refsLoader = frame.LoaderID
	}
	return nil
}

func (s *Session) refFor(id cdp.BackendNodeID) string {
	if ref, ok := s.refOf[id]; ok {
		return ref
	}
	ref := fmt.Sprintf("ref_%d", len(s.refs)+1)
	s.refs[ref] = id
	s.refOf[id] = ref
	return ref
}

func axString(v *accessibility.Value) string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(v.Value, &s); err != nil {
		// Roles and names are strings; anything else is shown as its JSON.
		return string(v.Value)
	}
	return s
}

// PageText is the get_page_text member: the page's visible text.
func (s *Session) PageText(ctx context.Context) (string, error) {
	v, err := s.Eval(ctx, `document.body ? document.body.innerText : ""`)
	if err != nil {
		return "", fmt.Errorf("read the page text: %w", err)
	}
	text, _ := v.(string)
	return capText(text, maxPageTextChars, "[The text was cut at 50,000 characters.]"), nil
}

// ClickRef is left_click on a ref from read_page: it scrolls the element into view and clicks its centre.
func (s *Session) ClickRef(ctx context.Context, ref string) error {
	if err := s.syncRefs(ctx); err != nil {
		return err
	}
	id, ok := s.refs[ref]
	if !ok {
		return fmt.Errorf("unknown ref %s; the page may have changed. Call read_page for current refs.", ref)
	}
	tab := s.onTab(ctx)
	if err := dom.ScrollIntoViewIfNeeded().WithBackendNodeID(id).Do(tab); err != nil {
		return fmt.Errorf("scroll %s into view: %w", ref, err)
	}
	box, err := dom.GetBoxModel().WithBackendNodeID(id).Do(tab)
	if err != nil {
		return fmt.Errorf("find %s on the page: %w", ref, err)
	}
	// The border box, because an element's content box can be empty while its padding is clickable.
	var x, y float64
	for i := 0; i < len(box.Border); i += 2 {
		x += box.Border[i]
		y += box.Border[i+1]
	}
	corners := float64(len(box.Border) / 2)
	return s.ClickAt(ctx, x/corners, y/corners)
}

// ClickAt is left_click on a viewport coordinate.
func (s *Session) ClickAt(ctx context.Context, x, y float64) error {
	tab := s.onTab(ctx)
	for _, ev := range []*input.DispatchMouseEventParams{
		input.DispatchMouseEvent(input.MouseMoved, x, y),
		input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithClickCount(1),
		input.DispatchMouseEvent(input.MouseReleased, x, y).WithButton(input.Left).WithClickCount(1),
	} {
		if err := ev.Do(tab); err != nil {
			return fmt.Errorf("click at (%.0f, %.0f): %w", x, y, err)
		}
	}
	return sleep(ctx, clickSettle)
}

// Wait is the wait member.
func (s *Session) Wait(ctx context.Context, seconds float64) error {
	if seconds < 0 || seconds > maxWaitSeconds {
		return fmt.Errorf("duration must be between 0 and %d seconds, not %g.", maxWaitSeconds, seconds)
	}
	return sleep(ctx, time.Duration(seconds*float64(time.Second)))
}

// ExecJS is the javascript_exec member. It runs only while the tab is on the site, because the script runs with the
// page's authority. A string comes back as it is and any other value as JSON.
func (s *Session) ExecJS(ctx context.Context, js string) (string, error) {
	v, err := s.EvalOnSite(ctx, js)
	if errors.Is(err, ErrLeftSite) {
		return "", fmt.Errorf("javascript_exec runs only on %s: %w", s.site.Domain, err)
	}
	if err != nil {
		return "", fmt.Errorf("the script failed: %w", err)
	}
	out, ok := v.(string)
	if !ok {
		data, err := json.Marshal(v)
		if err != nil {
			return "", fmt.Errorf("encode the script's result: %w", err)
		}
		out = string(data)
	}
	return capText(out, maxJSOutputChars, "[The output was cut at 10,000 characters.]"), nil
}

// EvalOnSite runs js only on a document of the site, and returns its result only if that same document is still loaded
// afterwards. A page can navigate itself between a check and an evaluation, so checking only before is not enough.
func (s *Session) EvalOnSite(ctx context.Context, js string) (any, error) {
	before, err := s.mainFrame(ctx)
	if err != nil {
		return nil, err
	}
	if err := sameDocumentOnSite(s.site, before, before); err != nil {
		return nil, err
	}
	v, evalErr := s.Eval(ctx, js)
	after, err := s.mainFrame(ctx)
	if err != nil {
		return nil, err
	}
	if err := sameDocumentOnSite(s.site, before, after); err != nil {
		return nil, err
	}
	return v, evalErr
}

func sameDocumentOnSite(site policy.Site, before, after *cdp.Frame) error {
	if url := documentURL(after); !site.Allows(url) {
		return fmt.Errorf("%w: the tab is on %s", ErrLeftSite, url)
	}
	if after.LoaderID != before.LoaderID {
		return fmt.Errorf("%w: the page loaded another document while the script ran", ErrLeftSite)
	}
	return nil
}

// CheckSite is the site lock that runs after every member. A tab that has left the site goes to about:blank, and
// the error tells the model.
func (s *Session) CheckSite(ctx context.Context) error {
	url, err := s.frameURL(ctx)
	if err != nil {
		return err
	}
	if url == "about:blank" || s.site.Allows(url) {
		return nil
	}
	if err := s.Navigate(ctx, "about:blank"); err != nil {
		return fmt.Errorf("browser: close a page that left %s: %w", s.site.Domain, err)
	}
	return fmt.Errorf("The page left %s; it was closed. Stay on %s.", s.site.Domain, s.site.Domain)
}

// Tab returns the tab's title and URL.
func (s *Session) Tab(ctx context.Context) (title, url string, err error) {
	info, err := target.GetTargetInfo().WithTargetID(s.targetID).Do(s.browser.onBrowser(ctx))
	if err != nil {
		return "", "", fmt.Errorf("browser: read the tab: %w", err)
	}
	return info.Title, info.URL, nil
}

// frameURL is the URL of the main frame's document. For a document that failed to load, it is the URL that failed,
// not Chromium's error page.
func (s *Session) frameURL(ctx context.Context) (string, error) {
	frame, err := s.mainFrame(ctx)
	if err != nil {
		return "", err
	}
	return documentURL(frame), nil
}

// documentURL is a frame's document URL. For a document that failed to load, it is the URL that failed, not
// Chromium's error page.
func documentURL(frame *cdp.Frame) string {
	if frame.UnreachableURL != "" {
		return frame.UnreachableURL
	}
	return frame.URL + frame.URLFragment
}

func (s *Session) mainFrame(ctx context.Context) (*cdp.Frame, error) {
	tree, err := page.GetFrameTree().Do(s.onTab(ctx))
	if err != nil {
		return nil, fmt.Errorf("browser: read the frame tree: %w", err)
	}
	return tree.Frame, nil
}

// capText cuts text to at most limit bytes, at a line break when there is one, and ends it with notice.
func capText(text string, limit int, notice string) string {
	if len(text) <= limit {
		return text
	}
	cut := text[:limit-len(notice)-1]
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	} else {
		cut = strings.ToValidUTF8(cut, "")
	}
	return cut + "\n" + notice
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
