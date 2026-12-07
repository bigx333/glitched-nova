package theme

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A charge the pointer leaves halfway fades back to 0 from where it was,
// rather than snapping off or holding, and then rests.
func TestDangerChargeReversesFromMidCharge(t *testing.T) {
	var charge *ui.Animated
	tt := ui.NewTester(func() {
		c := ui.Current()
		ApplyTheme(c.Theme().Dark, s.Color{})
		ui.Box().Style(s.Padding(40)).Children(func() {
			p := Current()
			b := ui.ButtonBase().Key("charged").Style(s.Width(120), s.Height(24)).Label("Charged")
			charge = dangerCharge(b, p)
		})
	}, 320, 140)
	tt.Advance(time.Second)
	r, _ := tt.Find("Charged")
	tt.MoveTo(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2})
	tt.Advance(40 * time.Millisecond)

	tt.MoveTo(ui.Point{X: 300, Y: 130})
	left := charge.Peek()
	if left <= 0.3 || left >= 1 {
		t.Fatalf("charge as the pointer leaves = %v, want mid-charge", left)
	}
	tt.Advance(30 * time.Millisecond)
	cur := charge.Peek()
	if cur <= 0 || cur >= left {
		t.Fatalf("charge 30ms after leaving = %v, want between 0 and %v", cur, left)
	}
	tt.Advance(time.Second)
	if charge.Peek() != 0 {
		t.Fatalf("charge after settling = %v, want 0", charge.Peek())
	}
	if tt.FrameRequested() {
		t.Fatal("still asks for frames after the charge settled")
	}
}
