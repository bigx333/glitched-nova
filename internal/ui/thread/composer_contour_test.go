package thread

import (
	"fmt"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The card's edge keeps clear of the send button all around it, and of the
// controls inside the card, at every width and in every state. The toolbar
// stacks up to 511.
func TestComposerContourClearsControls(t *testing.T) {
	for _, width := range []float32{340, 420, 511, 513, 760} {
		for _, running := range []bool{false, true} {
			for _, draft := range []string{"", "Also run the race tests"} {
				t.Run(fmt.Sprintf("w=%v running=%v draft=%v", width, running, draft != ""), func(t *testing.T) {
					testComposerContour(t, width, running, draft)
				})
			}
		}
	}
}

func testComposerContour(t *testing.T, width float32, running bool, draft string) {
	st := state.NewAppState(nil)
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Contour", Status: protocol.ThreadStatusIdle, ProviderID: "p"})
	st.SetProviders([]protocol.ProviderInfo{{ID: "p", Capabilities: protocol.ProviderCapabilities{SteerInFlight: true}}})
	cs := newComposerState()
	var card ui.Element
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		card = ui.Column().Style(s.Width(s.Fill)).Children(func() {
			renderComposer(st, cs, composerOptions{
				KeyPrefix: "ct", ThreadID: "th", SubmitLabel: "Send",
				IsRunningFn: func() bool { return running },
				OnSubmit:    func(string) {}, OnStop: func() {},
			})
		})
	}, width, 500)
	t.Cleanup(tt.Close)
	cs.Draft.Set(draft)
	for range 4 {
		tt.Frame()
	}
	box := card.LayoutBounds()
	edge := composerContour(box, 0)
	// Hover fills stay off the card's edge, even at their square corners.
	room := composerContour(box, 2)

	action := "Send"
	if running && draft == "" {
		action = "Stop"
	}
	btn, ok := tt.AccessByRole(ui.RoleButton, action)
	if !ok {
		t.Fatalf("no %s button; texts=%q", action, tt.Texts())
	}
	b := btn.Bounds
	if b.W != composerSendSize || b.H != composerSendSize {
		t.Fatalf("%s is %vx%v", action, b.W, b.H)
	}
	if b.X < box.X || b.X+b.W > box.X+box.W || b.Y < box.Y || b.Y+b.H > box.Y+box.H {
		t.Fatalf("%s %+v leaves the composer's box %+v", action, b, box)
	}
	cx, cy := b.X+b.W/2, b.Y+b.H/2
	for deg := 0; deg < 360; deg += 15 {
		sin, cos := math.Sincos(float64(deg) * math.Pi / 180)
		reach := composerSendSize/2 + composerSendGap - 0.5
		if x, y := cx+reach*float32(cos), cy+reach*float32(sin); edge.Contains(x, y) {
			t.Errorf("the card reaches within the gap of %s at %d°", action, deg)
		}
	}

	inside := []string{"Attach files", "Permissions: Ask for approval"}
	if running && draft != "" {
		inside = append(inside, "Queue")
	}
	for _, name := range inside {
		el, ok := tt.AccessByRole(ui.RoleButton, name)
		if !ok {
			t.Fatalf("no %q button", name)
		}
		r := el.Bounds
		for _, p := range [][2]float32{{r.X, r.Y}, {r.X + r.W, r.Y}, {r.X, r.Y + r.H}, {r.X + r.W, r.Y + r.H}} {
			if !room.Contains(p[0], p[1]) {
				t.Errorf("%q %+v crosses the card's edge at %v (card %+v)", name, r, p, box)
			}
		}
	}
}

// The button's corner shows what is behind the composer, not the card.
func TestComposerNotchShowsBackdrop(t *testing.T) {
	st := state.NewAppState(nil)
	cs := newComposerState()
	backdrop := s.Hex("#00ff00")
	var card ui.Element
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(40), s.Background(backdrop)).Children(func() {
			card = ui.Column().Style(s.Width(s.Fill)).Children(func() {
				renderComposer(st, cs, composerOptions{KeyPrefix: "nb", IsHome: true, OnSubmit: func(string) {}})
			})
		})
	}, 700, 300)
	t.Cleanup(tt.Close)
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Advance(time.Second)
		img := tt.Image()
		scale := float32(img.Bounds().Dx()) / 700
		box := card.LayoutBounds()
		at := func(x, y float32) (r, g, b uint8) {
			c := img.RGBAAt(int(x*scale), int(y*scale))
			return c.R, c.G, c.B
		}
		// The corner of the box, past the button: the backdrop, at most
		// shaded by the card's shadow.
		if r, g, b := at(box.X+box.W-2, box.Y+box.H-2); g < 150 || r > 40 || b > 40 {
			t.Errorf("dark=%v: the notch paints #%02x%02x%02x over the backdrop", dark, r, g, b)
		}
		want := theme.PaletteFor(dark, theme.Overrides{}).Card
		r, g, b := at(box.X+box.W-composerNotchSize-20, box.Y+box.H-5)
		for _, d := range []int{int(r) - int(want.R), int(g) - int(want.G), int(b) - int(want.B)} {
			if d < -12 || d > 12 {
				t.Errorf("dark=%v: the card beside the notch is #%02x%02x%02x, want near %v", dark, r, g, b, want)
				break
			}
		}
	}
}

// The edge moves on Home, and in a thread that has the focus or runs. A
// thread left idle draws no frames for it.
func TestComposerEdgeMotion(t *testing.T) {
	t.Cleanup(theme.MoveLightOnCPUForTest())
	for _, tc := range []struct {
		name                       string
		home, focus, running, want bool
	}{
		{name: "home", home: true, want: true},
		{name: "idle thread"},
		{name: "focused thread", focus: true, want: true},
		{name: "running thread", running: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			cs := newComposerState()
			opts := composerOptions{KeyPrefix: "em", IsHome: tc.home, Placeholder: submitTestPlaceholder, OnSubmit: func(string) {}, OnStop: func() {}, IsRunning: tc.running}
			if !tc.home {
				st.UpsertThread(protocol.Thread{ID: "th", Title: "Edge", Status: protocol.ThreadStatusIdle})
				opts.ThreadID = "th"
			}
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				renderComposer(st, cs, opts)
			}, 700, 260)
			t.Cleanup(tt.Close)
			if tc.focus {
				if err := tt.Click(submitTestPlaceholder); err != nil {
					t.Fatal(err)
				}
			}
			tt.Advance(2 * time.Second) // past the focus and run fades
			// The left edge, away from the caret and the controls.
			edge := func() (px [40]uint32) {
				img := tt.Image()
				for i := range px {
					c := img.RGBAAt(i%2, 30+i)
					px[i] = uint32(c.R)<<16 | uint32(c.G)<<8 | uint32(c.B)
				}
				return px
			}
			before := edge()
			for range 20 {
				tt.Advance(50 * time.Millisecond)
			}
			if moved := edge() != before; moved != tc.want {
				t.Fatalf("edge moved = %v, want %v", moved, tc.want)
			}
		})
	}
}
