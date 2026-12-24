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

func assertReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %v", se)
	}
}

func TestTileSurfaceRenderSplitAndExpand(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-tile"

	renderer := func(tab state.PaneTab, leafID string, active bool) ui.Element {
		return ui.Column().Key("content-"+leafID+"-"+tab.ID).
			Style(s.Grow(1), s.Width(s.Fill), s.Padding(16), s.Gap(6)).
			Children(func() {
				ui.Text("Rendered: "+tab.Title).
					Style(s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
				ui.Text("Leaf: "+leafID).
					Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			})
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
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
	assertReactiveClean(t, tt)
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
	assertReactiveClean(t, tt)
}

func TestTileDividerDragAndDoubleClickReset(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-divider"
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}
	tt := ui.NewTester(view, 1000, 600)
	// Second frame ensures splitEl Size() is committed for the 8px divider grip.
	tt.Frame()

	grip, ok := tt.Find("Resize tile panes")
	if !ok {
		t.Fatal("expected Resize tile panes divider grip to be present")
	}
	layout := st.LayoutForThread(tid)
	startPct := layout.Root.RatioPct

	cx, cy := grip.X+grip.W/2, grip.Y+grip.H/2
	tt.Press(ui.Point{X: cx, Y: cy}, 0)
	tt.MoveTo(ui.Point{X: cx + 80, Y: cy})
	tt.Release(ui.Point{X: cx + 80, Y: cy})

	if layout.Root.RatioPct <= startPct+3 {
		t.Fatalf("expected dragging TileDivider right to increase RatioPct from %.1f, got %.1f", startPct, layout.Root.RatioPct)
	}

	// Double-click grip resets split to 50/50.
	grip, ok = tt.Find("Resize tile panes")
	if !ok {
		t.Fatal("expected Resize tile panes divider grip after drag")
	}
	rx, ry := grip.X+grip.W/2, grip.Y+grip.H/2
	tt.ClickCount(ui.Point{X: rx, Y: ry}, 2)
	if layout.Root.RatioPct != 50 {
		t.Fatalf("expected double-clicking TileDivider to reset RatioPct to 50, got %.1f", layout.Root.RatioPct)
	}
	assertReactiveClean(t, tt)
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
		p := ui.Point{X: x, Y: y}
		tt.PressButton(p, 2, 1)
		tt.ReleaseButton(p, 2)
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
	tt.PressButton(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}, 2, 1)
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + 300})
	tt.ReleaseButton(ui.Point{X: r.X + r.W/2, Y: r.Y + 300}, 2)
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
	assertReactiveClean(t, tt)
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
	assertReactiveClean(t, tt)
}

func TestTilePreservesMountedChildrenOnResizeAndSiblingUpdates(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-preserve"
	mountCount := map[string]int{}
	draft := ui.NewSignal("keep-me")

	renderer := func(tab state.PaneTab, leafID string, active bool) ui.Element {
		mountCount[leafID+":"+tab.ID]++
		return ui.Column().Key("pane-"+leafID+"-"+tab.ID).
			Style(s.Grow(1), s.Width(s.Fill), s.Padding(12), s.Gap(8)).
			Children(func() {
				ui.Text(tab.Title)
				if leafID == "main" {
					ui.TextInput(draft).Label("Main draft")
				}
			})
	}

	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, renderer)
	}

	tt := ui.NewTester(view, 1200, 700)
	tt.Frame()

	if err := tt.Focus("Main draft"); err != nil {
		t.Fatalf("focus Main draft failed: %v", err)
	}
	tt.Type("!")
	if got := draft.Peek(); got != "keep-me!" {
		t.Fatalf("expected draft %q, got %q", "keep-me!", got)
	}

	// 1. Resize divider
	grip, ok := tt.Find("Resize tile panes")
	if !ok {
		t.Fatal("expected Resize tile panes grip")
	}
	cx, cy := grip.X+grip.W/2, grip.Y+grip.H/2
	tt.Press(ui.Point{X: cx, Y: cy}, 0)
	tt.MoveTo(ui.Point{X: cx + 90, Y: cy})
	tt.Release(ui.Point{X: cx + 90, Y: cy})

	// 2. Switch active tab in sibling leaf ("side")
	if err := tt.Click("Diffs"); err != nil {
		t.Fatalf("click Diffs failed: %v", err)
	}

	// 3. Split sibling leaf ("side")
	shellID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneShell, Title: "Shell", Closable: true})
	if !st.MovePaneTab(tid, "side", shellID, "side", state.DropBottom) {
		t.Fatal("failed to split side leaf")
	}
	tt.Frame()

	if got := mountCount["main:tab-chat"]; got != 1 {
		t.Fatalf("expected main:tab-chat mounted once across resize and sibling updates, got %d", got)
	}
	if draft.Peek() != "keep-me!" {
		t.Fatalf("expected draft preserved, got %q", draft.Peek())
	}
	assertReactiveClean(t, tt)
}

func TestTileDragTabDropZoneDocking(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-dnd"
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}
	tt := ui.NewTester(view, 1200, 700)
	tt.Frame()

	diffsTab, ok := tt.Find("Diffs")
	if !ok {
		t.Fatal("expected Diffs tab")
	}
	mainChat, ok := tt.Find("Chat")
	if !ok {
		t.Fatal("expected Chat tab")
	}

	// Drag Diffs tab from side leaf into main leaf's bottom area to trigger Split Bottom.
	start := ui.Point{X: diffsTab.X + diffsTab.W/2, Y: diffsTab.Y + diffsTab.H/2}
	// Move inside body first so draggingTab triggers overlay, then over bottom zone.
	mid := ui.Point{X: start.X, Y: start.Y + 40}
	dropAt := ui.Point{X: mainChat.X + 120, Y: 700 - 30}
	tt.Press(start, 0)
	tt.MoveTo(mid)
	tt.MoveTo(dropAt)
	tt.Release(dropAt)

	layout := st.LayoutForThread(tid)
	if got := layout.Root.LeafCount(); got != 3 {
		t.Fatalf("expected 3 leaves after dropping Diffs on bottom zone, got %d", got)
	}
	// Commit splitEl Size() for the newly created vertical split's divider grip.
	tt.Frame()

	// Verify vertical split divider created by DropBottom can also be dragged and double-clicked to reset.
	var vertGrip ui.Rect
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleSplitter && a.Bounds.W > a.Bounds.H {
			vertGrip = a.Bounds
			break
		}
	}
	if vertGrip.W == 0 {
		t.Fatal("expected vertical split divider grip after DropBottom")
	}
	vx, vy := vertGrip.X+vertGrip.W/2, vertGrip.Y+vertGrip.H/2
	tt.Press(ui.Point{X: vx, Y: vy}, 0)
	tt.MoveTo(ui.Point{X: vx, Y: vy - 60})
	tt.Release(ui.Point{X: vx, Y: vy - 60})
	vertSplit := layout.Root.First
	if vertSplit == nil || !vertSplit.IsSplit || vertSplit.RatioPct >= 45 {
		t.Fatalf("expected vertical split RatioPct < 45 after dragging up, got %+v", vertSplit)
	}
	// Re-query grip bounds after move and double-click to reset to 50/50.
	vertGrip = ui.Rect{}
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleSplitter && a.Bounds.W > a.Bounds.H {
			vertGrip = a.Bounds
			break
		}
	}
	tt.ClickCount(ui.Point{X: vertGrip.X + vertGrip.W/2, Y: vertGrip.Y + vertGrip.H/2}, 2)
	if vertSplit.RatioPct != 50 {
		t.Fatalf("expected vertical split RatioPct reset to 50, got %.1f", vertSplit.RatioPct)
	}

	// Drag Files tab onto main leaf's header to merge via DropCenter.
	filesTab, ok := tt.Find("Files")
	if !ok {
		t.Fatal("expected Files tab")
	}
	mainChat, ok = tt.Find("Chat")
	if !ok {
		t.Fatal("expected Chat tab")
	}
	fStart := ui.Point{X: filesTab.X + filesTab.W/2, Y: filesTab.Y + filesTab.H/2}
	hDrop := ui.Point{X: mainChat.X + mainChat.W + 40, Y: mainChat.Y + mainChat.H/2}
	tt.Press(fStart, 0)
	tt.MoveTo(ui.Point{X: fStart.X, Y: fStart.Y + 20})
	tt.MoveTo(hDrop)
	tt.Release(hDrop)

	mainLeaf := layout.Root.FindNode("main")
	if mainLeaf == nil || len(mainLeaf.Tabs) != 2 || mainLeaf.ActiveTabID != "tab-files" {
		t.Fatalf("expected Files merged into main leaf via header drop, got %+v", mainLeaf)
	}
	assertReactiveClean(t, tt)
}

func TestTileMenusAndTrailingControls(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-menus"
	view := func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}
	tt := ui.NewTester(view, 1200, 700)
	tt.Frame()

	// Open "+" popover menu on main leaf and add a Shell tab.
	if err := tt.Click("Open pane tab"); err != nil {
		t.Fatalf("click Open pane tab failed: %v", err)
	}
	if err := tt.Click("Shell"); err != nil {
		t.Fatalf("click Shell menu item failed: %v", err)
	}
	// Chat's "+" opens tools in the side panel, never in Chat's own strip.
	mainLeaf := st.LayoutForThread(tid).Root.FindNode("main")
	if mainLeaf == nil || len(mainLeaf.Tabs) != 1 {
		t.Fatalf("expected Chat alone in main leaf, got %+v", mainLeaf)
	}
	side := st.LayoutForThread(tid).Root.FindNode("side")
	if side == nil || side.ActiveTab().Kind != state.PaneShell {
		t.Fatalf("expected Shell tab active in side leaf, got %+v", side)
	}

	// Right-click Overview tab and choose "Split Right" from the popover menu.
	if err := tt.RightClick("Overview"); err != nil {
		t.Fatalf("right click Overview failed: %v", err)
	}
	if err := tt.Click("Split Right"); err != nil {
		t.Fatalf("click Split Right failed: %v", err)
	}
	if got := st.LayoutForThread(tid).Root.LeafCount(); got != 3 {
		t.Fatalf("expected 3 leaves after Split Right, got %d", got)
	}

	// Expand and restore via trailing icon button.
	if err := tt.Click("Expand pane"); err != nil {
		t.Fatalf("click Expand pane failed: %v", err)
	}
	if st.LayoutForThread(tid).ExpandedPaneID == "" {
		t.Fatal("expected ExpandedPaneID set after clicking Expand pane")
	}
	if err := tt.Click("Restore tiles"); err != nil {
		t.Fatalf("click Restore tiles failed: %v", err)
	}
	if st.LayoutForThread(tid).ExpandedPaneID != "" {
		t.Fatal("expected ExpandedPaneID cleared after clicking Restore tiles")
	}
	assertReactiveClean(t, tt)
}

func TestTileRemountsOnPathChangeExceptBrowser(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-path-key"
	mounts := map[string]int{}
	renderer := func(tab state.PaneTab, leafID string, active bool) ui.Element {
		mounts[tab.ID]++
		return ui.Text(tab.Title)
	}
	brID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneBrowser, Title: "Browser", Path: "https://a.example"})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, renderer)
	}, 1200, 700)

	setPath := func(tabID, path string) {
		side := st.LayoutForThread(tid).Root.FindNode("side")
		for i := range side.Tabs {
			if side.Tabs[i].ID == tabID {
				side.Tabs[i].Path = path
			}
		}
		st.Touch(state.DomainTiles)
		tt.Frame()
	}

	setPath(brID, "https://b.example")
	if got := mounts[brID]; got != 1 {
		t.Fatalf("browser pane mounted %d times after its URL changed, want 1", got)
	}

	fileID := st.OpenPaneTab(tid, "side", state.PaneTab{Kind: state.PaneFile, Title: "File", Path: "a.go"})
	tt.Frame()
	setPath(fileID, "b.go")
	if got := mounts[fileID]; got != 2 {
		t.Fatalf("file pane mounted %d times after its path changed, want 2", got)
	}
	assertReactiveClean(t, tt)
}

func TestTileActiveOverflowTabScrollsIntoView(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-overflow-tab"
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}, 960, 640)
	tt.Frame()

	// Open a browser tab in the side pane that overflows its horizontal tab bar.
	tabID := st.OpenPaneTab(tid, "side", state.PaneTab{
		Kind:     state.PaneBrowser,
		Title:    "localhost:3000",
		Closable: true,
	})
	tt.Frame()
	tt.Frame()

	if err := tt.Click("Close localhost:3000"); err != nil {
		t.Fatalf("newly selected overflowing tab close button not clickable: %v", err)
	}
	tt.Frame()
	side := st.LayoutForThread(tid).Root.FindNode("side")
	for _, tab := range side.Tabs {
		if tab.ID == tabID {
			t.Fatalf("expected tab %q to be closed after clicking its close button", tabID)
		}
	}
	assertReactiveClean(t, tt)
}

func TestTileSidePanelToggleKeepsChat(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-side"
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, s.Color{})
		tile.Surface(st, tid, nil)
	}, 1200, 700)
	tt.Frame()

	if _, ok := tt.Find("Close pane"); ok {
		t.Fatal("the side panel offers Close, want Hide")
	}
	hide, _ := tt.Find("Hide side panel")

	for range 2 {
		if err := tt.Click("Hide side panel"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if !tt.HasText("Chat") || tt.HasText("Overview") {
			t.Fatalf("hidden panel: texts=%q", tt.Texts())
		}
		if show, ok := tt.Find("Show side panel"); !ok || show != hide {
			t.Fatalf("show button at %v, want where hide was, %v", show, hide)
		}
		if err := tt.Click("Show side panel"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		chat, ok1 := tt.Find("Chat")
		overview, ok2 := tt.Find("Overview")
		if !ok1 || !ok2 || chat.X >= overview.X {
			t.Fatalf("want Chat left of Overview, got %v %v", chat, overview)
		}
	}
	assertReactiveClean(t, tt)
}
