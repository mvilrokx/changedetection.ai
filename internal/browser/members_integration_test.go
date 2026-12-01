//go:build integration

package browser

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

var refPattern = regexp.MustCompile(`\[(ref_\d+)\]`)

// refOn returns the ref on the first line of out that starts with prefix, after its indentation.
func refOn(t *testing.T, out, prefix string) string {
	t.Helper()
	for line := range strings.Lines(out) {
		if strings.HasPrefix(strings.TrimSpace(line), prefix) {
			if m := refPattern.FindStringSubmatch(line); m != nil {
				return m[1]
			}
		}
	}
	t.Fatalf("no line starting with %q has a ref in:\n%s", prefix, out)
	return ""
}

// treeLines counts read_page's node lines, leaving out its notices.
func treeLines(out string) int {
	n := 0
	for line := range strings.Lines(out) {
		if !strings.HasPrefix(line, "[") {
			n++
		}
	}
	return n
}

func readPage(t *testing.T, s *Session, opts ReadPageOptions) string {
	t.Helper()
	out, err := s.ReadPage(t.Context(), opts)
	if err != nil {
		t.Fatalf("ReadPage(%+v): %v", opts, err)
	}
	return out
}

func find(t *testing.T, s *Session, query string) string {
	t.Helper()
	out, err := s.Find(t.Context(), query)
	if err != nil {
		t.Fatalf("Find(%q): %v", query, err)
	}
	return out
}

func TestNavigateBackAndForward(t *testing.T) {
	s := newSession(t, connect(t))
	for _, to := range []string{testPage, "http://testpages/product.html"} {
		if err := s.GoTo(t.Context(), to); err != nil {
			t.Fatalf("GoTo(%q): %v", to, err)
		}
	}

	for _, step := range []struct{ to, title string }{{"back", "monitor test page"}, {"forward", "Test Switch - Shop"}} {
		if err := s.GoTo(t.Context(), step.to); err != nil {
			t.Fatalf("GoTo(%q): %v", step.to, err)
		}
		if got := eval(t, s, "document.title"); got != step.title {
			t.Errorf("after %s, document.title = %#v, want %q", step.to, got, step.title)
		}
	}
}

func TestFindReturnsRefsThatLeftClickAccepts(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/find.html")

	ref := refOn(t, find(t, s, "SHOW the answer"), `button "Show the answer"`)
	if err := s.ClickRef(t.Context(), ref); err != nil {
		t.Fatalf("ClickRef(%s) from find: %v", ref, err)
	}
	if got := eval(t, s, "document.body.dataset.clicked"); got != "yes" {
		t.Errorf("after the click, data-clicked = %#v, want %q", got, "yes")
	}
}

func TestFindMatchesRolesIgnoringCase(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/find.html")

	out := find(t, s, "BUTTON")
	if !strings.Contains(out, `button "Show the answer" [ref_`) || strings.Contains(out, "Home") {
		t.Errorf("find(BUTTON) = %q, want only the button", out)
	}
}

func TestFindSaysWhenNothingMatches(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/find.html")

	out := find(t, s, "no such thing")
	if !strings.Contains(out, `"no such thing"`) || strings.Contains(out, "[ref_") {
		t.Errorf("find(no such thing) = %q, want a sentence saying nothing matches", out)
	}
}

func TestFindListsAtMost20Matches(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/find-many.html")

	out := find(t, s, "item")
	if got := len(refPattern.FindAllString(out, -1)); got != 20 {
		t.Errorf("find(item) on 30 buttons listed %d refs, want 20:\n%s", got, out)
	}
	if !strings.Contains(out, "30") {
		t.Errorf("find(item) = %q, want it to say that 30 match", out)
	}
}

func TestScrollMovesThePage(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/scroll.html")

	if err := s.Scroll(t.Context(), 640, 360, "down", 3); err != nil {
		t.Fatalf("Scroll(down, 3): %v", err)
	}
	if got := eval(t, s, "window.scrollY"); got != 300.0 {
		t.Errorf("after scrolling down 3 notches, scrollY = %#v, want 300", got)
	}
}

func TestScrollRefusesAnAmountOver10(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/scroll.html")

	if err := s.Scroll(
		t.Context(),
		640,
		360,
		"down",
		11,
	); err == nil ||
		!strings.Contains(err.Error(), "between 1 and 10") {
		t.Errorf("Scroll(down, 11) error = %v, want one saying the amount is between 1 and 10", err)
	}
	if got := eval(t, s, "window.scrollY"); got != 0.0 {
		t.Errorf("after a refused scroll, scrollY = %#v, want 0", got)
	}
}

func TestFormInputSetsFieldsAndFiresChange(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/form.html")
	page := readPage(t, s, ReadPageOptions{Depth: DefaultReadPageDepth})

	tests := []struct {
		name, line, id string
		value          any
		// The value the field had when its change event fired.
		changed string
	}{
		{"select by value", `combobox "Colour"`, "colour", "g", "g"},
		{"select by visible text", `combobox "Colour"`, "colour", "Blue", "b"},
		{"checkbox", `checkbox "Gift wrap"`, "gift", true, "true"},
		{"text input", `textbox "Note"`, "note", "Leave it at the door", "Leave it at the door"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := s.FormInput(t.Context(), refOn(t, page, tt.line), tt.value); err != nil {
				t.Fatalf("FormInput(%#v): %v", tt.value, err)
			}
			js := `document.getElementById("` + tt.id + `").dataset.changed`
			if got := eval(t, s, js); got != tt.changed {
				t.Errorf("data-changed of #%s = %#v, want %q", tt.id, got, tt.changed)
			}
		})
	}
}

func TestFormInputRefusesAnUnknownOption(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/form.html")
	ref := refOn(t, find(t, s, "colour"), `combobox "Colour"`)

	err := s.FormInput(t.Context(), ref, "Purple")
	if err == nil || !strings.Contains(err.Error(), "Purple") || !strings.Contains(err.Error(), "Green") {
		t.Errorf("FormInput(Purple) error = %v, want one naming Purple and the options", err)
	}
	if got := eval(t, s, `document.getElementById("colour").value`); got != "r" {
		t.Errorf("after a refused input, the select's value = %#v, want %q", got, "r")
	}
}

func TestFormInputRefusesAnElementThatIsNotAField(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/form.html")
	ref := refOn(t, find(t, s, "order options"), `heading "Order options"`)

	if err := s.FormInput(t.Context(), ref, "x"); err == nil || !strings.Contains(err.Error(), "<h1>") {
		t.Errorf("FormInput on a heading: error = %v, want one saying it is an <h1>", err)
	}
}

// A change handler can navigate, which destroys the page's handles while form_input still holds one.
func TestFormInputWhoseChangeNavigates(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/form-navigates.html")
	ref := refOn(t, find(t, s, "go to"), `combobox "Go to"`)

	if err := s.FormInput(t.Context(), ref, "Home"); err != nil {
		t.Fatalf("FormInput(Home): %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for eval(t, s, "document.title") != "monitor test page" {
		if time.Now().After(deadline) {
			t.Fatalf("the select's change handler did not load the home page")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestReadPageDepthLimitsTheTree(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/readpage.html")

	full := readPage(t, s, ReadPageOptions{Depth: DefaultReadPageDepth})
	shallow := readPage(t, s, ReadPageOptions{Depth: 1})
	if treeLines(shallow) >= treeLines(full) {
		t.Errorf(
			"depth 1 lists %d nodes and the default %d, want fewer:\n%s",
			treeLines(shallow),
			treeLines(full),
			shallow,
		)
	}
	if strings.Contains(shallow, "Alpha one") || !strings.Contains(shallow, "depth") {
		t.Errorf("depth 1 = %q, want no links and a notice that deeper nodes were left out", shallow)
	}
	if _, err := s.ReadPage(t.Context(), ReadPageOptions{Depth: 0}); err == nil {
		t.Error("ReadPage(depth 0) succeeded, want an error")
	}
}

func TestReadPageReadsTheSubtreeOfARef(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/readpage.html")
	ref := refOn(t, readPage(t, s, ReadPageOptions{Depth: DefaultReadPageDepth}), `navigation "Alpha"`)

	sub := readPage(t, s, ReadPageOptions{Depth: DefaultReadPageDepth, Ref: ref})
	if !strings.HasPrefix(sub, `navigation "Alpha" [`+ref+`]`) || !strings.Contains(sub, `link "Alpha one"`) ||
		strings.Contains(sub, "Beta") || strings.Contains(sub, "Two menus") {
		t.Errorf("read_page of %s = %q, want only the Alpha menu", ref, sub)
	}
}

func TestReadPageFilterAllAddsIgnoredNodes(t *testing.T) {
	s := newSession(t, connect(t))
	navigate(t, s, "http://testpages/readpage.html")

	// Chromium marks the containers <html> and <body> ignored, with the role "none".
	def := readPage(t, s, ReadPageOptions{Depth: DefaultReadPageDepth})
	all := readPage(t, s, ReadPageOptions{Filter: "all", Depth: DefaultReadPageDepth})
	if strings.Contains(def, "  none") {
		t.Errorf("the default filter lists ignored nodes:\n%s", def)
	}
	if !strings.Contains(all, "  none [ref_") || treeLines(all) <= treeLines(def) {
		t.Errorf("filter all lists no more than the default:\n%s", all)
	}
}
