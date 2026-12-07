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
	var charge float32
	tt := ui.NewTester(func() {
		c := ui.Current()
		ApplyTheme(c.Theme().Dark, s.Color{})
		ui.Box().Style(s.Padding(40)).Children(func() {
			p := Current()
			b := ui.ButtonBase().Key("charged").Size(120, 24).Label("Charged")
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
			charge = dangerCharge(b, p, buttonFaceOf(p, ButtonDangerCharged), b.Hovered(), b.Pressed())
		})
	}, 320, 140)
	tt.Advance(time.Second)
	r, _ := tt.Find("Charged")
	tt.Move(r.X+r.W/2, r.Y+r.H/2)
	tt.Advance(40 * time.Millisecond)

	tt.Move(300, 130)
	left := charge
	if left <= 0.3 || left >= 1 {
		t.Fatalf("charge as the pointer leaves = %v, want mid-charge", left)
	}
	tt.Advance(30 * time.Millisecond)
	if charge <= 0 || charge >= left {
		t.Fatalf("charge 30ms after leaving = %v, want between 0 and %v", charge, left)
	}
	tt.Advance(time.Second)
	if charge != 0 {
		t.Fatalf("charge after settling = %v, want 0", charge)
	}
	if tt.FramePending() {
		t.Fatal("still asks for frames after the charge settled")
	}
}
