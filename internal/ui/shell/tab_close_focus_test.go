package shell_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// TestInactiveTabCloseShowsUnderKeyboardFocus tabs to the close button of
// an inactive window tab: Tab reaches it, and it is drawn while focused.
func TestInactiveTabCloseShowsUnderKeyboardFocus(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tt := ui.NewTester(func() { shell.RootView(st, shell.RouteRenderer{}) }, 1280, 800)
	t.Cleanup(tt.Close)
	st.Navigate(state.Route{Kind: state.RouteThreads})
	st.NewTab(state.Route{Kind: state.RouteIssues})
	tt.Frame()

	var box ui.Rect
	for range 60 {
		tt.Key(0, ui.KeyTab)
		if r, ok := focusedNamed(tt, "Close Threads"); ok {
			box = r
			break
		}
	}
	if box.W == 0 {
		t.Fatal("Tab never reached the inactive tab's close button")
	}
	if n := colorsIn(tt, box, 1280); n < 2 {
		t.Errorf("focused close button at %+v is not drawn (%d colors)", box, n)
	}
}

func focusedNamed(tt *ui.Tester, name string) (ui.Rect, bool) {
	for _, a := range tt.AccessAll() {
		if a.Focused && a.Name == name {
			return a.Bounds, true
		}
	}
	return ui.Rect{}, false
}

// colorsIn counts the distinct pixel colors inside r in a window w wide.
func colorsIn(tt *ui.Tester, r ui.Rect, w float32) int {
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / w
	seen := map[[4]uint8]bool{}
	for y := int(r.Y * scale); y < int((r.Y+r.H)*scale); y++ {
		for x := int(r.X * scale); x < int((r.X+r.W)*scale); x++ {
			p := img.RGBAAt(x, y)
			seen[[4]uint8{p.R, p.G, p.B, p.A}] = true
		}
	}
	return len(seen)
}
