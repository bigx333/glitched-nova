package panes

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestDefaultFloat: an unplaced float sits 480x360 in the window's
// bottom-right corner, 12 in; over a composer, it moves up to end 12 above
// it, or, with too little room there, starts 12 below it; never sideways;
// a small window shrinks it toward 320x200.
func TestDefaultFloat(t *testing.T) {
	for _, tc := range []struct {
		name     string
		w, h     float32
		composer ui.Rect
		want     ui.Rect
	}{
		{"no chat", 1440, 900, ui.Rect{}, ui.Rect{X: 948, Y: 528, W: 480, H: 360}},
		{"chat left of the float", 1440, 900, ui.Rect{X: 0, Y: 740, W: 900, H: 160}, ui.Rect{X: 948, Y: 528, W: 480, H: 360}},
		{"chat under the float", 1440, 900, ui.Rect{X: 0, Y: 740, W: 1440, H: 160}, ui.Rect{X: 948, Y: 368, W: 480, H: 360}},
		{"short room above", 1440, 520, ui.Rect{X: 0, Y: 280, W: 1440, H: 240}, ui.Rect{X: 948, Y: 12, W: 480, H: 256}},
		{"room above and below", 1440, 900, ui.Rect{X: 0, Y: 450, W: 1440, H: 100}, ui.Rect{X: 948, Y: 78, W: 480, H: 360}},
		{"chat over the float's pane", 1440, 600, ui.Rect{X: 0, Y: 120, W: 1440, H: 180}, ui.Rect{X: 948, Y: 312, W: 480, H: 276}},
		{"small window", 500, 300, ui.Rect{}, ui.Rect{X: 12, Y: 12, W: 476, H: 276}},
		{"tiny window", 300, 180, ui.Rect{}, ui.Rect{X: 12, Y: 12, W: 276, H: 156}},
	} {
		if got := defaultFloat(tc.w, tc.h, tc.composer); got != tc.want {
			t.Errorf("%s: defaultFloat(%v, %v, %+v) = %+v, want %+v", tc.name, tc.w, tc.h, tc.composer, got, tc.want)
		}
	}
}
