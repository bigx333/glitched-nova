package tile_test

import (
	"image"
	"testing"

	"github.com/egoist/mygo/ui"

	"capy/internal/ui/state"
	"capy/internal/ui/theme"
	"capy/internal/ui/tile"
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

	renderer := func(c *ui.Context, tab state.PaneTab, leafID string, active bool) ui.Element {
		p := theme.Current(c)
		return ui.Column(c.Key("content-"+leafID+"-"+tab.ID)).
			Grow(1).
			FillWidth().
			Padding(16).
			Gap(6).
			Children(func() {
				ui.Text(c, "Rendered: "+tab.Title).Bold().TextColor(p.Text)
				ui.Text(c, "Leaf: "+leafID).FontSize(12).TextColor(p.TextMuted)
			})
	}

	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		tile.Surface(c, st, tid, renderer)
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
	view := func(c *ui.Context) {
		theme.ApplyTheme(c, false, ui.Color{})
		tile.Surface(c, st, "thread-default", nil)
	}
	tt := ui.NewTester(view, 960, 600)
	if !tt.HasText("Chat") || !tt.HasText("Overview") {
		t.Fatalf("expected default placeholders rendered; texts=%q", tt.Texts())
	}
	assertValidRGBA(t, tt.Image())
}
