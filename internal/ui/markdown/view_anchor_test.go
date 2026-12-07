package markdown

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"
)

func TestViewAnchorInitialAndRepeated(t *testing.T) {
	scroll := ui.NewScrollState()
	anchor := ui.NewSignal("#target")
	o := Options{Anchor: anchor.Get}
	source := ui.NewSignal("# Intro\n\n" + strings.Repeat("A paragraph before the destination.\n\n", 30) + "# Target\n\nDestination.\n")
	var v *ViewElement
	tt := ui.NewTester(func() {
		c := ui.Current()
		c.DisableAnimations()
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(scroll).Children(func() { v = View(source, &o) })
	}, 400, 160)
	tt.Frame()
	if scroll.Y() <= 0 {
		t.Fatal("initial anchor did not reveal the heading")
	}
	scroll.ScrollTo(0, 0)
	tt.Frame()
	if scroll.Y() != 0 {
		t.Fatalf("unchanged anchor kept forcing scroll: %g", scroll.Y())
	}
	if !v.ScrollToAnchor("#target") {
		t.Fatal("ScrollToAnchor did not find #target")
	}
	tt.Frame()
	if scroll.Y() <= 0 {
		t.Fatal("ScrollToAnchor did not repeat the same anchor jump")
	}
	scroll.ScrollTo(0, 0)
	source.Set("# Another document\n\n" + strings.Repeat("Different text before the target.\n\n", 20) + "# Target\n\nNew destination.\n")
	tt.Frame()
	if scroll.Y() <= 0 {
		t.Fatal("a replacement document did not apply the same anchor")
	}
}

// TestViewOnLinkSetsAnchor checks that OnLink keeps getting #a-heading
// links, and scrolls the view to the heading by setting Anchor.
func TestViewOnLinkSetsAnchor(t *testing.T) {
	scroll := ui.NewScrollState()
	anchor := ui.NewSignal("")
	var clicked []string
	o := Options{
		Anchor: anchor.Get,
		OnLink: func(dest string) {
			clicked = append(clicked, dest)
			if strings.HasPrefix(dest, "#") {
				anchor.Set(dest)
			}
		},
	}
	source := "[Jump](#target) [File](next.md)\n\n" + strings.Repeat("A paragraph before the destination.\n\n", 30) + "# Target\n\nDestination.\n"
	tt := ui.NewTester(func() {
		c := ui.Current()
		c.DisableAnimations()
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(scroll).Children(func() { View(source, &o) })
	}, 400, 160)
	clickText(t, tt, "Jump File", "File")
	clickText(t, tt, "Jump File", "Jump")
	tt.Frame()
	if len(clicked) != 2 || clicked[0] != "next.md" || clicked[1] != "#target" {
		t.Fatalf("OnLink got %q, want next.md and #target", clicked)
	}
	if scroll.Y() <= 0 {
		t.Fatal("the anchor OnLink set did not reveal its heading")
	}
	if len(tt.OpenedURLs()) != 0 {
		t.Fatalf("links escaped to the system opener: %q", tt.OpenedURLs())
	}
}

// blockIDs is an Options.AnchorBlock that finds what an anchor of
// Obsidian's names, ^block-id: the paragraph ending in it, or, for one
// ending in "-item", that paragraph's list item, and a table's cell
// ending in it. It notes the names it is asked for, and returns -1 for
// others.
func blockIDs(asked *[]string) func(d *parser.Document, name string) int {
	return func(d *parser.Document, name string) int {
		*asked = append(*asked, name)
		if !strings.HasPrefix(name, "^") {
			return -1
		}
		for i := 1; i < d.Len(); i++ {
			b := d.Block(i)
			if (b.Kind == parser.Paragraph || b.Kind == parser.TableCell) && strings.HasSuffix(parser.PlainText(d.Inlines(i)), " "+name) {
				if strings.HasSuffix(name, "-item") {
					return b.Parent
				}
				return i
			}
		}
		return -1
	}
}

// anchorView builds source in a view of 400 by 160 that scrolls, and
// returns the Tester, ViewElement, whether it shows text s whole, and a function that
// scrolls back to the top, where it shows none of the anchors' blocks.
func anchorView(t *testing.T, source *ui.Signal[string], o *Options) (*ui.Tester, *ViewElement, func(s string) bool, func()) {
	scroll := ui.NewScrollState()
	var v *ViewElement
	tt := ui.NewTester(func() {
		c := ui.Current()
		c.DisableAnimations()
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(scroll).Children(func() { v = View(source, o) })
	}, 400, 160)
	tt.Frame()
	shows := func(s string) bool {
		r, ok := tt.Find(s)
		return ok && r.Y >= -0.01 && r.Y+r.H <= 160.01
	}
	return tt, v, shows, func() {
		t.Helper()
		scroll.ScrollTo(0, 0)
		tt.Frame()
		if !shows("Before.") {
			t.Fatal("the view did not scroll back to the top")
		}
	}
}

// TestAnchorBlockScrollsToABlock checks that Anchor scrolls to the
// paragraph AnchorBlock finds, given the anchor without its "#", to the
// list item and to the table of a cell it finds, and to the heading of the
// slug when it finds nothing or answers a block the document does not have.
func TestAnchorBlockScrollsToABlock(t *testing.T) {
	var asked []string
	anchor := ui.NewSignal("#^para")
	o := Options{Anchor: anchor.Get, AnchorBlock: blockIDs(&asked)}
	source := ui.NewSignal("Before.\n\n" + strings.Repeat("Before.\n\n", 30) + "Destination. ^para\n\n" +
		strings.Repeat("Between.\n\n", 30) + "- first\n- far away ^far-item\n\n" +
		strings.Repeat("Between.\n\n", 30) + "| a | b |\n|---|---|\n| 1 | cell ^cell |\n\n" +
		strings.Repeat("Between.\n\n", 30) + "# Target\n\n" + strings.Repeat("After.\n\n", 30))
	tt, v, shows, top := anchorView(t, source, &o)
	if !shows("Destination. ^para") {
		t.Error("Anchor did not scroll to the paragraph AnchorBlock found")
	}
	if len(asked) != 1 || asked[0] != "^para" {
		t.Errorf("AnchorBlock was asked for %q, want ^para", asked)
	}
	for _, a := range []struct{ name, text string }{
		{"^far-item", "far away ^far-item"},
		{"^cell", "cell ^cell"},
		{"#target", "Target"},
		{"^para", "Destination. ^para"},
	} {
		top()
		anchor.Set(a.name)
		tt.Frame()
		if !shows(a.text) {
			t.Errorf("Anchor %q did not scroll to %q", a.name, a.text)
		}
	}
	// Blocks the document does not have, the root among them, leave the
	// heading of the slug.
	for _, i := range []int{0, -2, 1} {
		o.AnchorBlock = func(d *parser.Document, name string) int {
			if i > 0 {
				return d.Len() + i - 1
			}
			return i
		}
		top()
		v.ScrollToAnchor("target")
		tt.Frame()
		if !shows("Target") {
			t.Errorf("AnchorBlock answering %d did not leave the heading", i)
		}
	}
}

// TestAnchorBlockFollowsLinks checks that links to #an-anchor the view
// follows itself go where AnchorBlock says, or to a heading.
func TestAnchorBlockFollowsLinks(t *testing.T) {
	var asked []string
	o := Options{AnchorBlock: blockIDs(&asked)}
	source := ui.NewSignal("[Block](#^para) and [Heading](#target)\n\nBefore.\n\n" + strings.Repeat("Before.\n\n", 30) +
		"Destination. ^para\n\n" + strings.Repeat("Between.\n\n", 30) + "# Target\n\n" + strings.Repeat("After.\n\n", 30))
	for _, link := range []struct{ text, name, shows string }{
		{"Block", "^para", "Destination. ^para"},
		{"Heading", "target", "Target"},
	} {
		asked = nil
		tt, _, shows, _ := anchorView(t, source, &o)
		clickText(t, tt, "Block and Heading", link.text)
		tt.Frame()
		if !shows(link.shows) || len(asked) != 1 || asked[0] != link.name {
			t.Errorf("%s: AnchorBlock asked for %q, shows %q: %v", link.text, asked, link.shows, shows(link.shows))
		}
		if len(tt.OpenedURLs()) != 0 {
			t.Errorf("%s: links escaped to the system opener: %q", link.text, tt.OpenedURLs())
		}
	}
}
