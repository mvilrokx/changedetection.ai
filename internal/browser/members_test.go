package browser

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	jsonv2 "github.com/chromedp/cdproto/cdp/jsonv2"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

func TestAXLine(t *testing.T) {
	tests := []struct{ role, name, ref, want string }{
		{"button", "Sold out", "ref_3", `button "Sold out" [ref_3]`},
		{"generic", "", "ref_4", `generic [ref_4]`},
		{"RootWebArea", "Shop", "", `RootWebArea "Shop"`},
		{"link", `Say "hi"`, "ref_5", `link "Say \"hi\"" [ref_5]`},
	}
	for _, tt := range tests {
		if got := axLine(tt.role, tt.name, tt.ref); got != tt.want {
			t.Errorf("axLine(%q, %q, %q) = %q, want %q", tt.role, tt.name, tt.ref, got, tt.want)
		}
	}
}

// Chromium rejects a mouseWheel event that lacks deltaX or deltaY, so a zero delta must be sent, not left out.
func TestWheelParamsKeepAZeroDelta(t *testing.T) {
	data, err := jsonv2.Marshal(wheelParams{Type: input.DispatchMouseEventTypeMouseWheel, X: 640, Y: 360, DeltaY: 300},
		chromedp.DefaultMarshalOptions)
	if err != nil {
		t.Fatalf("encode the wheel event: %v", err)
	}
	want := `{"type":"mouseWheel","x":640,"y":360,"deltaX":0,"deltaY":300}`
	if string(data) != want {
		t.Errorf("wheel event = %s, want %s", data, want)
	}
}

func TestScrollDelta(t *testing.T) {
	tests := []struct {
		direction string
		amount    int64
		dx, dy    float64
	}{
		{"down", 3, 0, 300},
		{"up", 1, 0, -100},
		{"right", 10, 1000, 0},
		{"left", 2, -200, 0},
	}
	for _, tt := range tests {
		dx, dy, err := scrollDelta(tt.direction, tt.amount)
		if err != nil || dx != tt.dx || dy != tt.dy {
			t.Errorf(
				"scrollDelta(%s, %d) = %g, %g, %v; want %g, %g",
				tt.direction,
				tt.amount,
				dx,
				dy,
				err,
				tt.dx,
				tt.dy,
			)
		}
	}
	for _, bad := range []struct {
		direction string
		amount    int64
	}{{"down", 0}, {"down", 11}, {"sideways", 3}} {
		if _, _, err := scrollDelta(bad.direction, bad.amount); err == nil {
			t.Errorf("scrollDelta(%s, %d) succeeded, want an error", bad.direction, bad.amount)
		}
	}
}

// testTree is the small page below.
//
//	RootWebArea "Shop"
//	  navigation "Menu"
//	    link "Switch"
//	      StaticText "Switch"       repeats its parent's name
//	        InlineTextBox "Switch"
//	  generic, ignored
//	    StaticText "Hidden", ignored
//	  button "Add to cart"
func testTree() axTree {
	type n struct {
		role, name string
		ignored    bool
		children   []int
	}
	spec := map[int]n{
		1: {"RootWebArea", "Shop", false, []int{2, 6, 8}},
		2: {"navigation", "Menu", false, []int{3}},
		3: {"link", "Switch", false, []int{4}},
		4: {"StaticText", "Switch", false, []int{5}},
		5: {"InlineTextBox", "Switch", false, nil},
		6: {"generic", "", true, []int{7}},
		7: {"StaticText", "Hidden", true, nil},
		8: {"button", "Add to cart", false, nil},
	}
	value := func(s string) *accessibility.Value {
		data, _ := json.Marshal(s)
		return &accessibility.Value{Type: accessibility.ValueTypeString, Value: data}
	}
	var nodes []*accessibility.Node
	for id := 1; id <= len(spec); id++ {
		s := spec[id]
		node := &accessibility.Node{
			NodeID:           accessibility.NodeID(strconv.Itoa(id)),
			Ignored:          s.ignored,
			Role:             value(s.role),
			BackendDOMNodeID: cdp.BackendNodeID(id),
		}
		if s.name != "" {
			node.Name = value(s.name)
		}
		for _, c := range s.children {
			node.ChildIDs = append(node.ChildIDs, accessibility.NodeID(strconv.Itoa(c)))
		}
		nodes = append(nodes, node)
	}
	return newAXTree(nodes)
}

func refByID(id cdp.BackendNodeID) string { return fmt.Sprintf("ref_%d", id) }

func TestListTree(t *testing.T) {
	tree := testTree()
	tests := []struct {
		name string
		root cdp.BackendNodeID
		opts ReadPageOptions
		want string
	}{
		{"default", 1, ReadPageOptions{Depth: 15}, `RootWebArea "Shop" [ref_1]
  navigation "Menu" [ref_2]
    link "Switch" [ref_3]
  button "Add to cart" [ref_8]
`},
		{"depth", 1, ReadPageOptions{Depth: 2}, `RootWebArea "Shop" [ref_1]
  navigation "Menu" [ref_2]
  button "Add to cart" [ref_8]
[Nodes deeper than 2 levels were left out. Pass a node's ref to read below it, or a larger depth.]
`},
		{"interactive", 1, ReadPageOptions{Filter: "interactive", Depth: 15}, `link "Switch" [ref_3]
button "Add to cart" [ref_8]
`},
		{"all", 1, ReadPageOptions{Filter: "all", Depth: 15}, `RootWebArea "Shop" [ref_1]
  navigation "Menu" [ref_2]
    link "Switch" [ref_3]
  generic [ref_6]
    StaticText "Hidden" [ref_7]
  button "Add to cart" [ref_8]
`},
		{"ref", 2, ReadPageOptions{Depth: 15}, `navigation "Menu" [ref_2]
  link "Switch" [ref_3]
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := listTree(tree, tree.nodeOf(tt.root), tt.opts, refByID); got != tt.want {
				t.Errorf("listTree =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestFindInTree(t *testing.T) {
	tree := testTree()
	tests := []struct{ query, want string }{
		{"CART", `button "Add to cart" [ref_8]` + "\n"},
		{"Navig", `navigation "Menu" [ref_2]` + "\n"},
		// Ignored nodes, and text that repeats its parent, are left out as read_page leaves them out.
		{"switch", `link "Switch" [ref_3]` + "\n"},
		{"hidden", `Nothing on the page matches "hidden".`},
		// Claude writes natural-language queries, so words count separately and the best match comes first.
		{"add to cart / buy button and price", `button "Add to cart" [ref_8]` + "\n"},
		{"switch cart button", `button "Add to cart" [ref_8]` + "\n" + `link "Switch" [ref_3]` + "\n"},
		{"the and", `Nothing on the page matches "the and".`},
	}
	for _, tt := range tests {
		if got := findInTree(tree, tt.query, refByID); got != tt.want {
			t.Errorf("findInTree(%q) = %q, want %q", tt.query, got, tt.want)
		}
	}
}

func TestFindInTreeListsAtMost20(t *testing.T) {
	var nodes []*accessibility.Node
	root := &accessibility.Node{NodeID: "0", Role: &accessibility.Value{Value: []byte(`"RootWebArea"`)}}
	nodes = append(nodes, root)
	for i := 1; i <= 25; i++ {
		id := accessibility.NodeID(strconv.Itoa(i))
		root.ChildIDs = append(root.ChildIDs, id)
		nodes = append(nodes, &accessibility.Node{
			NodeID:           id,
			Role:             &accessibility.Value{Value: []byte(`"button"`)},
			Name:             &accessibility.Value{Value: fmt.Appendf(nil, `"Item %d"`, i)},
			BackendDOMNodeID: cdp.BackendNodeID(i),
		})
	}

	got := findInTree(newAXTree(nodes), "item", refByID)
	lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n")
	if len(lines) != 21 || lines[19] != `button "Item 20" [ref_20]` ||
		lines[20] != "[20 of 25 matches are shown. Use a narrower query to see the others.]" {
		t.Errorf("findInTree(item) on 25 buttons =\n%s\nwant 20 lines and a notice", got)
	}
}
