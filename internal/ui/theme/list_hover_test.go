package theme

import (
	"image/color"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A list row made anew under a still pointer shows its hover fill from its
// first frame, in every list that uses StyleListRow. Leaving it still fades.
func TestListRowKeepsHoverWhenMadeAnew(t *testing.T) {
	rev := ui.NewSignal(0)
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill)).Children(func() {
			ui.Dynamic(func() {
				rev.Get()
				ListRow("row", ListRowSpec{Height: 40})
			})
		})
	}, 100, 100)
	defer tt.Close()
	tt.Frame()
	px := func() color.RGBA { return tt.Image().RGBAAt(50, 20) }
	rest := px()
	tt.MoveTo(ui.Point{X: 50, Y: 20})
	tt.Advance(time.Second)
	want := px()
	if want == rest {
		t.Fatal("hovering the row does not fill it")
	}
	for range 3 {
		rev.Update(func(v int) int { return v + 1 })
		for i := range 4 {
			tt.Frame()
			if got := px(); got != want {
				t.Fatalf("frame %d after the row was made anew shows %v, want %v", i, got, want)
			}
		}
	}
	tt.MoveTo(ui.Point{X: 50, Y: 90})
	tt.Advance(MotionFast / 6)
	if got := px(); got == want || got == rest {
		t.Fatalf("shows %v as the pointer leaves, want a fade from %v to %v", got, want, rest)
	}
	tt.Advance(time.Second)
	if got := px(); got != rest {
		t.Fatalf("shows %v after the pointer left, want %v", got, rest)
	}
}
