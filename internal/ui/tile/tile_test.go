package tile_test

import (
	"image"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
)

func assertValidRGBA(t *testing.T, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("expected non-empty RGBA image, got %v", img)
	}
	b := img.Bounds()
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	for y := b.Min.Y; y < b.Max.Y; y += 6 {
		for x := b.Min.X; x < b.Max.X; x += 6 {
			if img.RGBAAt(x, y) != first {
				return
			}
		}
	}
	t.Fatalf("rendered image is uniform %v", first)
}

func TestTileSurfaceRenderSplitAndExpand(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-tile"

	renderer := func(tab state.PaneTab, leafID string, active bool) ui.Element {
		p := theme.Current()
		return ui.Column().Key("content-"+leafID+"-"+tab.ID).
			Style(s.Grow(1), s.Width(s.Fill), s.Padding(16), s.Gap(6)).
			Children(func() {
				// TODO(mygo 1.0): .TextColor(p.Text) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text("Rendered: "+tab.Title).Style(s.FontWeight(s.Bold), s.TextColor(p.Text))
				// TODO(mygo 1.0): .TextColor(p.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text("Leaf: "+leafID).Style(s.FontSize(12), s.TextColor(p.TextMuted))
			})
	}

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		tile.Surface(st, tid, renderer)
	}

	tt := ui.NewTester(view, 1200, 760)
	if !tt.HasText("Rendered: Chat") || !tt.HasText("Rendered: Overview") {
		t.Fatalf("expected Chat and Overview panes rendered; texts=%q", tt.Texts())
	}
	lightImg := tt.Image()
	assertValidRGBA(t, lightImg)

	// Switch active tab in right pane by clicking "Diffs"
	if err := tt.Click("Diffs"); err != nil {
		t.Fatalf("click Diffs tab failed: %v", err)
	}
	if !tt.HasText("Rendered: Diffs") {
		t.Fatalf("expected Diffs pane after click; texts=%q", tt.Texts())
	}

	// Open Shell and split vertically into bottom tile
	shellID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Terminal", Closable: true})
	if !st.MovePaneTab(tid, "side", shellID, "main", state.DropBottom) {
		t.Fatal("failed to split Terminal to bottom")
	}
	tt.Frame()
	if !tt.HasText("Rendered: Terminal") || !tt.HasText("Rendered: Chat") {
		t.Fatalf("expected 3 tiled panes visible; texts=%q", tt.Texts())
	}

	// Maximize Terminal pane
	layout := st.LayoutForThread(tid)
	st.ToggleExpandPane(tid, layout.ActivePaneID)
	tt.Frame()
	if !tt.HasText("Rendered: Terminal") || tt.HasText("Rendered: Chat") {
		t.Fatalf("expected only expanded Terminal pane; texts=%q", tt.Texts())
	}

	// Restore tiles and render in Dark mode
	st.ToggleExpandPane(tid, layout.ActivePaneID)
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertValidRGBA(t, darkImg)

	if lightImg.RGBAAt(10, 10) == darkImg.RGBAAt(10, 10) {
		t.Fatal("expected distinct pixel colors between Light and Dark modes")
	}
}

func TestTileSurfaceDefaultPlaceholder(t *testing.T) {
	st := state.NewAppState(nil)
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, "thread-default", nil)
	}
	tt := ui.NewTester(view, 960, 600)
	if !tt.HasText("Chat") || !tt.HasText("Overview") {
		t.Fatalf("expected default placeholders rendered; texts=%q", tt.Texts())
	}
	assertValidRGBA(t, tt.Image())
}

func TestTileDividerDragAndDoubleClickReset(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-divider"
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}
	tt := ui.NewTester(view, 1000, 600)
	// Second frame ensures containerHandle bounds are committed for the 8px divider grip.
	tt.Frame()

	grip, ok := tt.Find("Resize tile panes")
	if !ok {
		t.Fatal("expected Resize tile panes divider grip to be present")
	}
	layout := st.LayoutForThread(tid)
	startPct := layout.Root.RatioPct

	cx, cy := grip.X+grip.W/2, grip.Y+grip.H/2
	tt.Press(cx, cy)
	tt.Move(cx+80, cy)
	tt.Release(cx+80, cy)

	if layout.Root.RatioPct <= startPct+3 {
		t.Fatalf("expected dragging TileDivider right to increase RatioPct from %.1f, got %.1f", startPct, layout.Root.RatioPct)
	}

	// Double-click grip resets split to 50/50.
	grip, ok = tt.Find("Resize tile panes")
	if !ok {
		t.Fatal("expected Resize tile panes divider grip after drag")
	}
	rx, ry := grip.X+grip.W/2, grip.Y+grip.H/2
	tt.Press(rx, ry)
	tt.Release(rx, ry)
	tt.Press(rx, ry)
	tt.Release(rx, ry)
	if layout.Root.RatioPct != 50 {
		t.Fatalf("expected double-clicking TileDivider to reset RatioPct to 50, got %.1f", layout.Root.RatioPct)
	}
}

func TestTileMiddleClickClosesPaneTab(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-middle-click"
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}
	tt := ui.NewTester(view, 1200, 600)
	// Second frame commits the tab bounds the middle-click handler reads.
	tt.Frame()

	middleClick := func(x, y float32) {
		tt.PressButton(2, x, y)
		tt.ReleaseButton(2, x, y)
		tt.Frame()
	}
	sideTabs := func() []string {
		var ids []string
		for _, tab := range st.LayoutForThread(tid).Root.FindNode("side").Tabs {
			ids = append(ids, tab.ID)
		}
		return ids
	}

	// Middle-clicking the active Overview tab closes it like its ×: the tab
	// that took its place (Diffs) becomes active.
	r, ok := tt.Find("Overview")
	if !ok {
		t.Fatal("expected Overview tab")
	}
	middleClick(r.X+r.W/2, r.Y+r.H/2)
	side := st.LayoutForThread(tid).Root.FindNode("side")
	if got := sideTabs(); len(got) != 2 || got[0] != "tab-diffs" || got[1] != "tab-files" {
		t.Fatalf("expected Overview closed, side tabs = %v", got)
	}
	if side.ActiveTabID != "tab-diffs" {
		t.Fatalf("expected Diffs active after closing Overview, got %q", side.ActiveTabID)
	}

	// A middle press released outside the tab closes nothing.
	r, ok = tt.Find("Files")
	if !ok {
		t.Fatal("expected Files tab")
	}
	tt.PressButton(2, r.X+r.W/2, r.Y+r.H/2)
	tt.Move(r.X+r.W/2, r.Y+300)
	tt.ReleaseButton(2, r.X+r.W/2, r.Y+300)
	tt.Frame()
	if got := sideTabs(); len(got) != 2 {
		t.Fatalf("expected release outside the tab to close nothing, side tabs = %v", got)
	}

	// The pinned, non-closable Chat tab ignores a middle-click.
	r, ok = tt.Find("Chat")
	if !ok {
		t.Fatal("expected Chat tab")
	}
	middleClick(r.X+r.W/2, r.Y+r.H/2)
	if main := st.LayoutForThread(tid).Root.FindNode("main"); main == nil || len(main.Tabs) != 1 {
		t.Fatal("expected non-closable Chat tab to stay open")
	}

	// Empty tab-bar space to the right of the side leaf's tabs does nothing.
	r, _ = tt.Find("Files")
	middleClick(r.X+r.W+120, r.Y+r.H/2)
	if got := sideTabs(); len(got) != 2 {
		t.Fatalf("expected middle-click on empty tab bar to close nothing, side tabs = %v", got)
	}

	// A primary click still only selects the tab.
	if err := tt.Click("Files"); err != nil {
		t.Fatal(err)
	}
	if got := sideTabs(); len(got) != 2 || st.LayoutForThread(tid).Root.FindNode("side").ActiveTabID != "tab-files" {
		t.Fatalf("expected primary click to select Files without closing; tabs = %v", got)
	}
}

// TestInactivePaneTabCloseShowsUnderKeyboardFocus tabs to the close button
// of an inactive pane tab: it is drawn while focused.
func TestInactivePaneTabCloseShowsUnderKeyboardFocus(t *testing.T) {
	st := state.NewAppState(nil)
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, "thread-close-focus", nil)
	}
	tt := ui.NewTester(view, 1200, 600)
	tt.Frame()

	var box ui.Rect
	for range 60 {
		tt.Key(0, ui.KeyTab)
		for _, a := range tt.AccessAll() {
			if a.Focused && a.Name == "Close Diffs" {
				box = a.Bounds
			}
		}
		if box.W > 0 {
			break
		}
	}
	if box.W == 0 {
		t.Fatal("Tab never reached the inactive pane tab's close button")
	}
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 1200
	seen := map[[4]uint8]bool{}
	for y := int(box.Y * scale); y < int((box.Y+box.H)*scale); y++ {
		for x := int(box.X * scale); x < int((box.X+box.W)*scale); x++ {
			p := img.RGBAAt(x, y)
			seen[[4]uint8{p.R, p.G, p.B, p.A}] = true
		}
	}
	if len(seen) < 2 {
		t.Errorf("focused close button at %+v is not drawn", box)
	}
}
