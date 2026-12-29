package shell

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A working row of the sidebar's activity list shows the dot matrix the other
// thread lists show: it has a lit dot in its middle, where an arc is empty.
func TestActivityRowMarkShowsTheSharedIndicator(t *testing.T) {
	st := state.NewAppState(nil)
	now := time.Now()
	th := protocol.Thread{ID: "t1", Title: "Working", Status: protocol.ThreadStatusWorking}
	tt := ui.NewTester(func() {
		ui.Row().Children(func() { renderActivityRowMark(st, th, actCatWorking, false, now, now) })
	}, 40, 40)
	defer tt.Close()
	tt.Frame()
	img := tt.Image()
	scale := img.Bounds().Dx() / 40
	if img.RGBAAt(7*scale, 7*scale) == img.RGBAAt(39*scale, 39*scale) {
		t.Error("the working mark is not the dot matrix")
	}
}
