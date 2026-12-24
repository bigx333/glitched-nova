package mobile

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
)

// The card's edge keeps the same distance all around the send or stop
// circle, clear of the chips beside it, and lights up with the focus there.
func TestComposerContourClearsControls(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		width        float32
		running      bool
	}{
		{"send", "Send message", 390, false},
		{"stop", "Stop run", 390, true},
		{"send narrow", "Send message", 320, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
			st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
			if tc.running {
				st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "run-1"
			}
			sh := NewShell()
			sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
			sh.MessagesLoaded["th-1"] = true
			tt := newPhoneTester(st, sh)
			tt.Resize(tc.width, 800)
			tt.Frame()
			tt.Frame()

			hit := findRect(t, tt, tc.action)
			if hit.W != HitMin || hit.H != HitMin {
				t.Fatalf("%s hit area is %vx%v", tc.action, hit.W, hit.H)
			}
			// The card spans the dock, and ends where the button's inset says.
			card := ui.Rect{X: 12, W: tc.width - 24}
			if right := hit.X + hit.W + composerHitInset; right != card.X+card.W {
				t.Fatalf("%s ends at %v, card at %v", tc.action, right, card.X+card.W)
			}
			input := findRect(t, tt, "Message")
			card.Y = input.Y - 9
			card.H = hit.Y + hit.H + composerHitInset - card.Y
			edge := composerContour(card, 0)

			cx, cy := hit.X+hit.W/2, hit.Y+hit.H/2
			reach := CompactHeight/2 + composerActionGap
			for deg := 0; deg < 360; deg += 15 {
				sin, cos := math.Sincos(float64(deg) * math.Pi / 180)
				if x, y := cx+(reach-0.5)*float32(cos), cy+(reach-0.5)*float32(sin); edge.Contains(x, y) {
					t.Errorf("the card reaches within the gap of %s at %d°", tc.action, deg)
				}
			}
			if !edge.Contains(cx-reach-1, cy) {
				t.Errorf("the card leaves more than the gap beside %s", tc.action)
			}
			if input.X+input.W > card.X+card.W || input.Y+input.H > hit.Y {
				t.Errorf("input %+v reaches the notch around %+v", input, hit)
			}

			// The focus ring runs through the gap, just outside the edge.
			at := func() [3]int {
				img := tt.Image()
				scale := float32(img.Bounds().Dx()) / tc.width
				c := img.RGBAAt(int((cx-reach+0.5)*scale), int(cy*scale))
				return [3]int{int(c.R), int(c.G), int(c.B)}
			}
			before := at()
			tapRect(tt, input)
			tt.Advance(time.Second)
			after := at()
			moved := 0
			for i := range before {
				moved += max(before[i]-after[i], after[i]-before[i])
			}
			if moved < 60 {
				t.Errorf("focus left the edge beside %s at %v, was %v", tc.action, after, before)
			}
		})
	}
}
