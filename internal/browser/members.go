package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"changedetection/internal/policy"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// The members of the browser toolset that the agent enables. Their errors are shown to the model.

const (
	maxReadPageChars = 50_000
	maxFindResults   = 20
	maxPageTextChars = 50_000
	maxJSOutputChars = 10_000
	maxWaitSeconds   = 30
	maxScrollAmount  = 10
	// scrollNotch is how far one notch of scroll_amount moves the page.
	scrollNotch = 100
	// clickSettle gives the effects of a click or a form input, such as a navigation, time to start before the next
	// call reads the page.
	clickSettle = 500 * time.Millisecond
	// scrollSettle covers the frames Chromium takes to move the page after it has acknowledged a wheel event, which
	// were up to 150 ms in tests.
	scrollSettle = 500 * time.Millisecond
	// historyPollEvery is how often navigate's back and forward check whether the history entry has loaded.
	historyPollEvery = 100 * time.Millisecond
	// pointCoords is the number of values per point in a CDP quad, which lists its corners as x, y pairs.
	pointCoords = 2
)

// The defaults the tool documents for inputs the model leaves out.
const (
	DefaultReadPageDepth = 15
	DefaultScrollAmount  = 3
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
			//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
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
	tab := s.cdpTab()
	navHistory, err := cdp.Call(ctx, tab, page.GetNavigationHistory, cdp.Empty{})
	if err != nil {
		return err
	}
	want := navHistory.CurrentIndex + delta
	if want < 0 || want >= int64(len(navHistory.Entries)) {
		return errors.New("there is no page in that direction of the history")
	}
	_, err = cdp.Call(ctx, tab, page.NavigateToHistoryEntry,
		page.NavigateToHistoryEntryParams{EntryID: navHistory.Entries[want].ID})
	if err != nil {
		return err
	}
	deadline := time.Now().Add(navigateTimeout)
	for {
		// While the tab switches documents, and sometimes renderer processes, these calls can fail, so an error
		// means "not yet" until the deadline.
		now, err := cdp.Call(ctx, tab, page.GetNavigationHistory, cdp.Empty{})
		var state any
		if err == nil {
			state, err = s.Eval(ctx, "document.readyState")
		}
		if err == nil && now.CurrentIndex == want && state == "complete" {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return fmt.Errorf("the page did not load within %s: %w", navigateTimeout, err)
			}
			return fmt.Errorf("the page did not load within %s", navigateTimeout)
		}
		if err := sleep(ctx, historyPollEvery); err != nil {
			return err
		}
	}
}

// ReadPageOptions are read_page's inputs.
type ReadPageOptions struct {
	// Filter is "" for every rendered node, "interactive" or "all".
	Filter string
	// Depth is how many levels of the tree to list, at least 1.
	Depth int
	// Ref, when set, lists only the subtree of that node.
	Ref string
}

// ReadPage lists the page's accessibility tree, one node per line as `role "name" [ref_N]`, indented by depth.
// A ref stays the same across reads until the tab loads another document; left_click and form_input accept it until
// then.
func (s *Session) ReadPage(ctx context.Context, opts ReadPageOptions) (string, error) {
	if opts.Depth < 1 {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return "", fmt.Errorf("depth must be at least 1, not %d.", opts.Depth)
	}
	switch opts.Filter {
	case "", "interactive", "all":
	default:
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return "", fmt.Errorf(`unknown filter %q; use "interactive", "all" or none.`, opts.Filter)
	}
	var refNode cdp.BackendNodeID
	if opts.Ref != "" {
		var err error
		if refNode, err = s.nodeOfRef(ctx, opts.Ref); err != nil {
			return "", err
		}
	}
	tree, err := s.axTree(ctx)
	if err != nil {
		return "", err
	}
	root := tree.nodes[0]
	if opts.Ref != "" {
		if root = tree.nodeOf(refNode); root == nil {
			//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
			return "", fmt.Errorf("%s is no longer on the page. Call read_page for current refs.", opts.Ref)
		}
	}
	return capText(listTree(tree, root, opts, s.refFor), maxReadPageChars,
		`[The output was cut at 50,000 characters. Use filter "interactive" for a shorter list.]`), nil
}

// Find is the find member: up to 20 of the nodes read_page lists whose name or role contains query, ignoring case.
// It hands out read_page's refs.
func (s *Session) Find(ctx context.Context, query string) (string, error) {
	tree, err := s.axTree(ctx)
	if err != nil {
		return "", err
	}
	return findInTree(tree, query, s.refFor), nil
}

// axTree reads the page's accessibility tree, first forgetting refs from an earlier document.
func (s *Session) axTree(ctx context.Context) (axTree, error) {
	if err := s.syncRefs(ctx); err != nil {
		return axTree{}, err
	}
	tree, err := cdp.Call(ctx, s.cdpTab(), accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{})
	if err != nil {
		return axTree{}, fmt.Errorf("read the accessibility tree: %w", err)
	}
	if len(tree.Nodes) == 0 {
		return axTree{}, errors.New("the page has no accessibility tree")
	}
	return newAXTree(tree.Nodes), nil
}

// axTree is a page's accessibility tree. Its first node is the document's root.
type axTree struct {
	nodes []*accessibility.Node
	byID  map[accessibility.NodeID]*accessibility.Node
}

func newAXTree(nodes []*accessibility.Node) axTree {
	byID := make(map[accessibility.NodeID]*accessibility.Node, len(nodes))
	for _, n := range nodes {
		byID[n.NodeID] = n
	}
	return axTree{nodes: nodes, byID: byID}
}

// nodeOf returns the node of a DOM node, or nil when the tree has none.
func (t axTree) nodeOf(id cdp.BackendNodeID) *accessibility.Node {
	for _, n := range t.nodes {
		if n.BackendDOMNodeID == id {
			return n
		}
	}
	return nil
}

// axEntry is a node that read_page or find lists. depth counts the listed nodes above it.
type axEntry struct {
	node       *accessibility.Node
	role, name string
	depth      int
}

// list walks the subtree at root in document order and returns the nodes that include accepts. A node left out
// doesn't count towards its children's depth, so they aren't indented under nothing.
func (t axTree) list(
	root *accessibility.Node,
	include func(n *accessibility.Node, role, name, parentName string) bool,
) []axEntry {
	var entries []axEntry
	var walk func(n *accessibility.Node, depth int, parentName string)
	walk = func(n *accessibility.Node, depth int, parentName string) {
		role := axString(n.Role)
		name := strings.Join(strings.Fields(axString(n.Name)), " ")
		if include(n, role, name, parentName) {
			entries = append(entries, axEntry{node: n, role: role, name: name, depth: depth})
			depth++
		}
		for _, id := range n.ChildIDs {
			if child, ok := t.byID[id]; ok {
				walk(child, depth, name)
			}
		}
	}
	walk(root, 0, "")
	return entries
}

// shown is read_page's rule for the nodes worth a line. Ignored nodes are shown only when withIgnored is set.
func shown(n *accessibility.Node, role, name, parentName string, withIgnored bool) bool {
	// Text boxes, and text that repeats its parent's name, say nothing new and would double the output.
	repeats := role == "InlineTextBox" || (role == "StaticText" && name == parentName)
	return (withIgnored || !n.Ignored) && role != "" && !repeats
}

// listTree is read_page's output for the subtree at root. refFor hands out the refs.
func listTree(t axTree, root *accessibility.Node, opts ReadPageOptions, refFor func(cdp.BackendNodeID) string) string {
	// The tool documents the default as the visible nodes and "all" as adding the off-viewport ones. Telling those
	// apart needs a layout query per node, so the default lists every rendered node, and "all" adds the nodes
	// Chromium marks ignored, such as layout-only containers. Hidden content, aria-hidden included, isn't in
	// Chromium's tree at all.
	withIgnored := opts.Filter == "all"
	interactiveOnly := opts.Filter == "interactive"
	entries := t.list(root, func(n *accessibility.Node, role, name, parentName string) bool {
		return shown(n, role, name, parentName, withIgnored) && (!interactiveOnly || interactiveRoles[role])
	})

	var b strings.Builder
	deeper := false
	for _, e := range entries {
		if e.depth >= opts.Depth {
			deeper = true
			continue
		}
		b.WriteString(strings.Repeat("  ", e.depth))
		b.WriteString(axLine(e.role, e.name, nodeRef(e.node, refFor)))
		b.WriteByte('\n')
	}
	if deeper {
		fmt.Fprintf(&b, "[Nodes deeper than %d levels were left out. "+
			"Pass a node's ref to read below it, or a larger depth.]\n", opts.Depth)
	}
	return b.String()
}

// findInTree is find's output: up to 20 of the nodes read_page shows, best match first. Claude writes natural-language
// queries such as "add to cart button", so each word of the query counts on its own, and the whole query appearing
// as a phrase ranks a node highest.
func findInTree(t axTree, query string, refFor func(cdp.BackendNodeID) string) string {
	phrase := strings.ToLower(strings.TrimSpace(query))
	words := findWords(query)
	type scored struct {
		match axEntry
		score int
	}
	var ranked []scored
	for _, m := range t.list(t.nodes[0], func(n *accessibility.Node, role, name, parentName string) bool {
		return shown(n, role, name, parentName, false)
	}) {
		if score := findScore(strings.ToLower(m.role+" "+m.name), phrase, words); score > 0 {
			ranked = append(ranked, scored{m, score})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	matches := make([]axEntry, len(ranked))
	for i, r := range ranked {
		matches[i] = r.match
	}
	if len(matches) == 0 {
		return fmt.Sprintf("Nothing on the page matches %q.", query)
	}
	var b strings.Builder
	for _, m := range matches[:min(len(matches), maxFindResults)] {
		b.WriteString(axLine(m.role, m.name, nodeRef(m.node, refFor)))
		b.WriteByte('\n')
	}
	if len(matches) > maxFindResults {
		fmt.Fprintf(&b, "[%d of %d matches are shown. Use a narrower query to see the others.]\n",
			maxFindResults, len(matches))
	}
	return b.String()
}

// findStopwords are left out of a query's words, because they match almost every name.
var findStopwords = map[string]bool{
	"a": true, "an": true, "and": true, "for": true, "in": true, "is": true,
	"of": true, "on": true, "or": true, "the": true, "to": true, "with": true,
}

// findWords is a query's words that count: lowercase runs of letters and digits, without stopwords.
func findWords(query string) []string {
	var words []string
	for _, f := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if !findStopwords[f] {
			words = append(words, f)
		}
	}
	return words
}

// findScore is how well a node's lowercased "role name" text matches: one point per query word it contains, and more
// than all the words together when it contains the whole query.
func findScore(text, phrase string, words []string) int {
	score := 0
	for _, w := range words {
		if strings.Contains(text, w) {
			score++
		}
	}
	if phrase != "" && strings.Contains(text, phrase) {
		score += len(words) + 1
	}
	return score
}

// axLine is one node of read_page or find: `role "name" [ref_N]`, leaving out an empty name or ref.
func axLine(role, name, ref string) string {
	line := role
	if name != "" {
		line += " " + strconv.Quote(name)
	}
	if ref != "" {
		line += " [" + ref + "]"
	}
	return line
}

// nodeRef is the ref of a node's DOM node. A node with no DOM node, which can't be acted on, has none.
func nodeRef(n *accessibility.Node, refFor func(cdp.BackendNodeID) string) string {
	if n.BackendDOMNodeID == 0 {
		return ""
	}
	return refFor(n.BackendDOMNodeID)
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

// nodeOfRef returns the DOM node of a ref that read_page or find handed out for the current document.
func (s *Session) nodeOfRef(ctx context.Context, ref string) (cdp.BackendNodeID, error) {
	if err := s.syncRefs(ctx); err != nil {
		return 0, err
	}
	id, ok := s.refs[ref]
	if !ok {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return 0, fmt.Errorf("unknown ref %s; the page may have changed. Call read_page for current refs.", ref)
	}
	return id, nil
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

// ClickRef is left_click on a ref from read_page or find: it scrolls the element into view and clicks its centre.
func (s *Session) ClickRef(ctx context.Context, ref string) error {
	id, err := s.nodeOfRef(ctx, ref)
	if err != nil {
		return err
	}
	tab := s.cdpTab()
	_, err = cdp.Call(ctx, tab, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: id})
	if err != nil {
		return fmt.Errorf("scroll %s into view: %w", ref, err)
	}
	model, err := cdp.Call(ctx, tab, dom.GetBoxModel, dom.GetBoxModelParams{BackendNodeID: id})
	if err != nil {
		return fmt.Errorf("find %s on the page: %w", ref, err)
	}
	box := model.Model
	// The border box, because an element's content box can be empty while its padding is clickable.
	var x, y float64
	for i := 0; i < len(box.Border); i += pointCoords {
		x += box.Border[i]
		y += box.Border[i+1]
	}
	corners := float64(len(box.Border) / pointCoords)
	return s.ClickAt(ctx, x/corners, y/corners)
}

// ClickAt is left_click on a viewport coordinate.
func (s *Session) ClickAt(ctx context.Context, x, y float64) error {
	tab := s.cdpTab()
	for _, ev := range []input.DispatchMouseEventParams{
		{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y},
		{Type: input.DispatchMouseEventTypeMousePressed, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1},
		{Type: input.DispatchMouseEventTypeMouseReleased, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1},
	} {
		if _, err := cdp.Call(ctx, tab, input.DispatchMouseEvent, ev); err != nil {
			return fmt.Errorf("click at (%.0f, %.0f): %w", x, y, err)
		}
	}
	return sleep(ctx, clickSettle)
}

// Scroll is the scroll member: amount notches of the mouse wheel at a viewport coordinate, 100 pixels each.
func (s *Session) Scroll(ctx context.Context, x, y float64, direction string, amount int64) error {
	dx, dy, err := scrollDelta(direction, amount)
	if err != nil {
		return err
	}
	wheel := wheelParams{Type: input.DispatchMouseEventTypeMouseWheel, X: x, Y: y, DeltaX: dx, DeltaY: dy}
	if _, err := cdp.Call(ctx, s.cdpTab(), dispatchWheel, wheel); err != nil {
		return fmt.Errorf("scroll at (%.0f, %.0f): %w", x, y, err)
	}
	return sleep(ctx, scrollSettle)
}

// dispatchWheel is Input.dispatchMouseEvent with parameters of its own, because cdproto's leave out a zero deltaX or
// deltaY, and Chromium rejects a mouseWheel event that lacks either.
var dispatchWheel = cdp.Command[wheelParams, cdp.Empty]{Method: input.CommandDispatchMouseEvent}

type wheelParams struct {
	Type   input.DispatchMouseEventType `json:"type"`
	X      float64                      `json:"x"`
	Y      float64                      `json:"y"`
	DeltaX float64                      `json:"deltaX"`
	DeltaY float64                      `json:"deltaY"`
}

// scrollDelta is the wheel movement of amount notches in direction, as deltaX and deltaY.
func scrollDelta(direction string, amount int64) (float64, float64, error) {
	if amount < 1 || amount > maxScrollAmount {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return 0, 0, fmt.Errorf("scroll_amount must be between 1 and %d, not %d.", maxScrollAmount, amount)
	}
	d := float64(amount * scrollNotch)
	switch direction {
	case "up":
		return 0, -d, nil
	case "down":
		return 0, d, nil
	case "left":
		return -d, 0, nil
	case "right":
		return d, 0, nil
	}
	//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
	return 0, 0, fmt.Errorf("unknown scroll_direction %q; use up, down, left or right.", direction)
}

// formInputGroup holds the handles FormInput takes on elements, so it can release them even after the page has
// navigated away.
const formInputGroup = "form_input"

// setFieldJS sets the field it's called on to value, then fires input and change as a person's edit would. It returns
// what's wrong, or "" when the value is set.
const setFieldJS = `function (value) {
	const el = this;
	const tag = el.nodeName.toLowerCase();
	// The prototype's setter, because frameworks such as React replace the element's own and would miss the change.
	const set = (prop, v) => {
		let proto = Object.getPrototypeOf(el);
		while (!Object.getOwnPropertyDescriptor(proto, prop)) proto = Object.getPrototypeOf(proto);
		Object.getOwnPropertyDescriptor(proto, prop).set.call(el, v);
	};
	const textTypes = ["text", "search", "email", "url", "tel", "password", "number", "date", "time",
		"datetime-local", "month", "week"];
	if (tag === "select") {
		if (typeof value === "boolean") return "is a select; pass an option's value or text.";
		const want = String(value);
		const option = Array.from(el.options).find(o => o.value === want || o.text === want.trim());
		if (!option) {
			const texts = Array.from(el.options, o => JSON.stringify(o.text));
			return "has no option whose value or text is " + JSON.stringify(want) + ". Its options are " +
				texts.join(", ") + ".";
		}
		option.selected = true;
	} else if (tag === "input" && (el.type === "checkbox" || el.type === "radio")) {
		if (typeof value !== "boolean") return "is a " + el.type + "; pass true or false.";
		set("checked", value);
	} else if (tag === "textarea" || (tag === "input" && textTypes.includes(el.type))) {
		if (typeof value === "boolean") return "is a text field; pass a string.";
		set("value", String(value));
	} else {
		const kind = tag === "input" ? "<input type=" + el.type + ">" : "<" + tag + ">";
		return "is the element " + kind + ", not a field form_input can set: " +
			"a text input, textarea, select, checkbox or radio.";
	}
	el.dispatchEvent(new Event("input", {bubbles: true}));
	el.dispatchEvent(new Event("change", {bubbles: true}));
	return "";
}`

// FormInput is the form_input member: it sets the field of a ref from read_page or find. value is a string or number
// for a text field or a select's option (its value or visible text), and a boolean for a checkbox or radio.
func (s *Session) FormInput(ctx context.Context, ref string, value any) (err error) {
	switch value.(type) {
	case string, float64, bool:
	default:
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
		return errors.New("value must be a string, a number or a boolean.")
	}
	arg, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode the value: %w", err)
	}
	id, err := s.nodeOfRef(ctx, ref)
	if err != nil {
		return err
	}
	tab := s.cdpTab()
	resolved, err := cdp.Call(ctx, tab, dom.ResolveNode,
		dom.ResolveNodeParams{BackendNodeID: id, ObjectGroup: formInputGroup})
	if err != nil {
		return fmt.Errorf("find %s on the page: %w", ref, err)
	}
	defer func() {
		_, releaseErr := cdp.Call(ctx, tab, runtime.ReleaseObjectGroup,
			runtime.ReleaseObjectGroupParams{ObjectGroup: formInputGroup})
		if releaseErr != nil {
			err = errors.Join(err, fmt.Errorf("browser: release %s: %w", ref, releaseErr))
		}
	}()
	called, err := cdp.Call(ctx, tab, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: setFieldJS,
		ObjectID:            resolved.Object.ObjectID,
		Arguments:           []*runtime.CallArgument{{Value: arg}},
		ReturnByValue:       new(true),
	})
	if err != nil {
		return fmt.Errorf("set %s: %w", ref, err)
	}
	if exc := called.ExceptionDetails; exc != nil {
		return fmt.Errorf("set %s: %w", ref, &chromedp.ExceptionError{ExceptionDetails: exc})
	}
	var problem string
	if err := json.Unmarshal(called.Result.Value, &problem); err != nil {
		return fmt.Errorf("set %s: decode the result: %w", ref, err)
	}
	if problem != "" {
		return fmt.Errorf("%s %s", ref, problem)
	}
	return sleep(ctx, clickSettle)
}

// Wait is the wait member.
func (s *Session) Wait(ctx context.Context, seconds float64) error {
	if seconds < 0 || seconds > maxWaitSeconds {
		//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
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
	if err = sameDocumentOnSite(s.site, before, before); err != nil {
		return nil, err
	}
	v, evalErr := s.Eval(ctx, js)
	after, err := s.mainFrame(ctx)
	if err != nil {
		return nil, err
	}
	if err = sameDocumentOnSite(s.site, before, after); err != nil {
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
	if url == blankPage || s.site.Allows(url) {
		return nil
	}
	if err := s.Navigate(ctx, blankPage); err != nil {
		return fmt.Errorf("browser: close a page that left %s: %w", s.site.Domain, err)
	}
	//nolint:revive,staticcheck // The model reads this error, so it is written as full sentences.
	return fmt.Errorf("The page left %s; it was closed. Stay on %s.", s.site.Domain, s.site.Domain)
}

// Tab returns the tab's title and URL.
func (s *Session) Tab(ctx context.Context) (string, string, error) {
	res, err := cdp.Call(ctx, s.cdpBrowser(), target.GetTargetInfo, target.GetTargetInfoParams{TargetID: s.targetID})
	if err != nil {
		return "", "", fmt.Errorf("browser: read the tab: %w", err)
	}
	return res.TargetInfo.Title, res.TargetInfo.URL, nil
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
	res, err := cdp.Call(ctx, s.cdpTab(), page.GetFrameTree, cdp.Empty{})
	if err != nil {
		return nil, fmt.Errorf("browser: read the frame tree: %w", err)
	}
	return res.FrameTree.Frame, nil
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
