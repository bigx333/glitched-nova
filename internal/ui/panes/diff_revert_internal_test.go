package panes

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestMountedRevertPopoverContrast(t *testing.T) {
	gray := style.Hex("#707070")
	ov := theme.Overrides{Background: gray, Surface: gray}
	m := NewManager()
	defer m.Close()
	var diff editor.DiffState
	f := protocol.DiffFile{Path: "a.txt", Patch: "@@ -1 +1 @@\n-a\n+b\n"}
	m.offerRevert(m.diffsStateFor("d"), state.NewAppState(nil), &diff, "t", f)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(ov)
		bar := ui.Row().Style(style.Margin(12))
		bar.Children(func() { diff.RenderHunkActions(bar, &editor.DiffHunkActions{}) })
	}, 160, 72)
	defer tt.Close()
	const scale = 3 // Full coverage inside the label strokes.
	tt.SetScale(scale)
	tt.SetDark(true)
	tt.Advance(time.Second)
	r, ok := tt.Find("Revert this change")
	if !ok {
		t.Fatal("missing Revert button")
	}
	img := tt.Image()
	bg := img.RGBAAt(int((r.X+4)*scale), int(r.Center().Y*scale))
	fill := style.RGB(bg.R, bg.G, bg.B)
	if want := theme.PaletteFor(true, ov).Popover; fill != want {
		t.Fatalf("Revert background %v, want popover %v", fill, want)
	}
	// The solid label pixels have the most contrast against the popover.
	var ratio float64
	for y := int((r.Y + 4) * scale); y < int((r.Y+r.H-4)*scale); y++ {
		for x := int((r.X + 8) * scale); x < int((r.X+r.W-8)*scale); x++ {
			px := img.RGBAAt(x, y)
			ratio = max(ratio, theme.ContrastRatio(style.RGB(px.R, px.G, px.B), fill))
		}
	}
	t.Logf("Revert label: %.2f:1", ratio)
	if ratio < theme.ContrastText {
		t.Errorf("Revert label: %.2f:1, want at least %.1f:1", ratio, theme.ContrastText)
	}
}
