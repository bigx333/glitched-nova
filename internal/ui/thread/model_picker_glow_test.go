package thread

import (
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderGlowComposer renders a dark, reduced-motion composer at scale 2 for a thread of kind
// with the model picker set to effort and the access picker set to perm (the
// default when empty), and returns the tester settled past the glow's fade-in.
func renderGlowComposer(t *testing.T, kind protocol.ThreadKind, effort protocol.ReasoningEffort, perm protocol.PermissionMode, width int) *ui.Tester {
	t.Helper()
	st := glowState()
	st.UpsertThread(protocol.Thread{ID: "thr_glow", ProviderID: "claude", ModelID: "opus", Kind: kind, Effort: effort, PermissionMode: perm})
	cs := newComposerState()
	cs.ProviderID.Set("claude")
	cs.ModelID.Set("opus")
	cs.Effort.Set(effort)
	// Reduce motion holds Max's conic gradient still, so the left and
	// right glow compare the same frame every run.
	tt := ui.NewTesterWith(func() {
		theme.ApplyTheme(true, s.Color{})
		renderComposer(st, cs, composerOptions{KeyPrefix: "t", ThreadID: "thr_glow"})
	}, float32(width), 200, ui.TesterOptions{ReduceMotion: true})
	return settleGlow(tt)
}

func glowState() *state.AppState {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "opus",
		Capabilities: protocol.ProviderCapabilities{EffortLevels: []string{"low", "medium", "high", "xhigh", "max"}},
		Models:       []protocol.ModelInfo{{ID: "opus", ProviderID: "claude", Name: "Opus 5.5", Enabled: true}},
	}})
	return st
}

func settleGlow(tt *ui.Tester) *ui.Tester {
	tt.SetDark(true)
	tt.SetScale(2)
	tt.Frame()
	tt.Advance(1e9)
	tt.Frame()
	return tt
}

// glowReach counts the device pixels from x outward (step -1 or +1) along
// row y that differ visibly from bg.
func glowReach(img *image.RGBA, x, y, step int, bg [3]int) int {
	n := 0
	for ; x >= 0 && x < img.Bounds().Dx(); x += step {
		c := img.RGBAAt(x, y)
		d := abs(int(c.R)-bg[0]) + abs(int(c.G)-bg[1]) + abs(int(c.B)-bg[2])
		if d < 12 {
			return n
		}
		n++
	}
	return n
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// The effort glow around the model picker must not be cut off on the
// chevron side: the toolbar's clipping row has to leave as much room right
// of the picker as left of it, and the pill must sit inside the picker,
// before the chevron (#160).
func TestModelPickerEffortGlowNotClippedBesideChevron(t *testing.T) {
	prev := effortGPUSeen.Load()
	effortGPUSeen.Store(true)
	t.Cleanup(func() { effortGPUSeen.Store(prev) })
	shots := os.Getenv("NOVA_CHIP_SHOTS")

	for _, kind := range []protocol.ThreadKind{protocol.ThreadKindCaptain, ""} {
		for _, width := range []int{900, 420} {
			for _, effort := range []protocol.ReasoningEffort{protocol.EffortLow, protocol.EffortMedium, protocol.EffortHigh, protocol.EffortXHigh, protocol.EffortMax} {
				name := fmt.Sprintf("%s/%d/%s", map[protocol.ThreadKind]string{"": "thread", protocol.ThreadKindCaptain: "captain"}[kind], width, effort)
				t.Run(name, func(t *testing.T) {
					tt := renderGlowComposer(t, kind, effort, "", width)
					pill, _ := effortPillMeta(effort, theme.Palette{Dark: true})
					btn, ok := tt.AccessNamed("Model: Opus 5.5")
					if !ok {
						t.Fatal("model picker not rendered")
					}
					b := btn.Bounds
					pr, ok := tt.Find(pill)
					if !ok {
						t.Fatalf("effort pill %q not rendered; texts=%q", pill, tt.Texts())
					}
					chev, ok := tt.Find("chevron.down")
					if !ok {
						t.Fatal("chevron not rendered")
					}
					if pr.X < b.X || pr.Y < b.Y || pr.X+pr.W > b.X+b.W || pr.Y+pr.H > b.Y+b.H {
						t.Fatalf("pill text %+v leaves picker %+v", pr, b)
					}
					if pr.X+pr.W+theme.Space6 > chev.X {
						t.Fatalf("pill text ends at %v, chevron starts at %v; want >= %v gap", pr.X+pr.W, chev.X, theme.Space6)
					}

					img := tt.Image()
					if shots != "" {
						f, err := os.Create(filepath.Join(shots, fmt.Sprintf("%s-%d-%s.png", map[protocol.ThreadKind]string{"": "thread", protocol.ThreadKindCaptain: "captain"}[kind], width, effort)))
						if err == nil {
							_ = png.Encode(f, img)
							_ = f.Close()
						}
					}
					if effortInfoFor(effort, true).glow == 0 || kind != protocol.ThreadKindCaptain {
						// No glow, or the access picker follows the model picker
						// so the clip edge is not beside it.
						return
					}
					const scale = 2
					y := int((b.Y + b.H/2) * scale)
					bgc := img.RGBAAt(int((b.X+b.W/2)*scale), int((b.Y-14)*scale))
					bg := [3]int{int(bgc.R), int(bgc.G), int(bgc.B)}
					left := glowReach(img, int(b.X*scale)-1, y, -1, bg)
					right := glowReach(img, int((b.X+b.W)*scale), y, +1, bg)
					t.Logf("glow reach left=%d right=%d device px", left, right)
					if left < 4 {
						t.Fatalf("left glow reach %d px; the probe is not seeing the glow", left)
					}
					// The glow spans about 18 device px; a longer run means bg
					// was sampled off something painted and the compare is void.
					if left > 40 || right > 40 {
						t.Fatalf("glow reach left=%d right=%d px exceeds the glow; background sample is wrong", left, right)
					}
					if right+4 < left { // the still conic gradient is not symmetric; a clip leaves 0-1 px
						t.Fatalf("glow clipped beside the chevron: reaches %d px right of the picker, %d px left", right, left)
					}
				})
			}
		}
	}
}

// The crisp effort border (no GPU blur) must stay inside the 28pt model
// picker, so it lines up with the Full access pill beside it and leaves the
// whole Space6 gap clean between the two, in the composer and in the launch
// bar.
func TestModelPickerEffortBorderBesideFullAccess(t *testing.T) {
	prev := effortGPUSeen.Load()
	effortGPUSeen.Store(false)
	t.Cleanup(func() { effortGPUSeen.Store(prev) })

	renders := map[string]func(effort protocol.ReasoningEffort) *ui.Tester{
		"composer": func(effort protocol.ReasoningEffort) *ui.Tester {
			return renderGlowComposer(t, "", effort, protocol.PermissionFullAccess, 900)
		},
		"launch": func(effort protocol.ReasoningEffort) *ui.Tester {
			st := glowState()
			cfg := &LaunchConfig{ProviderID: "claude", ModelID: "opus", Effort: effort, PermissionMode: protocol.PermissionFullAccess}
			return settleGlow(ui.NewTesterWith(func() {
				theme.ApplyTheme(true, s.Color{})
				RenderLaunchPickers(st, "lp", cfg, "")
			}, 900, 300, ui.TesterOptions{ReduceMotion: true}))
		},
	}
	for name, render := range renders {
		for _, effort := range []protocol.ReasoningEffort{protocol.EffortHigh, protocol.EffortMax} {
			t.Run(fmt.Sprintf("%s/%s", name, effort), func(t *testing.T) {
				tt := render(effort)
				model, ok := tt.AccessNamed("Model: Opus 5.5")
				if !ok {
					t.Fatalf("model picker not rendered; texts=%q", tt.Texts())
				}
				perm, ok := tt.AccessNamed("Permissions: Full access")
				if !ok {
					t.Fatalf("Full access picker not rendered; texts=%q", tt.Texts())
				}
				m, p := model.Bounds, perm.Bounds
				if m.Y != p.Y || m.H != p.H {
					t.Fatalf("model picker %+v and Full access %+v do not share a row band", m, p)
				}
				if gap := p.X - (m.X + m.W); gap < theme.Space6 {
					t.Fatalf("gap between model picker and Full access is %vpt, want >= %v", gap, theme.Space6)
				}

				const scale = 2
				img := tt.Image()
				// The gap's whole device pixels; the partly covered pixel at
				// each end belongs to the button's own anti-aliased edge.
				x0, x1 := int(math.Ceil(float64((m.X+m.W)*scale))), int(math.Floor(float64(p.X*scale)))
				y0, y1 := int(math.Floor(float64(m.Y*scale))), int(math.Ceil(float64((m.Y+m.H)*scale)))
				midY := (y0 + y1) / 2
				bgc := img.RGBAAt((x0+x1)/2, y0-2)
				bg := [3]int{int(bgc.R), int(bgc.G), int(bgc.B)}
				painted := func(x, y int) bool {
					c := img.RGBAAt(x, y)
					return abs(int(c.R)-bg[0])+abs(int(c.G)-bg[1])+abs(int(c.B)-bg[2]) >= 12
				}

				for x := x0; x < x1; x++ {
					if painted(x, midY) {
						t.Fatalf("device px x=%d in the gap [%d,%d) is painted; the effort border bleeds toward Full access", x, x0, x1)
					}
				}
				if !painted(x0-1, midY) {
					t.Fatal("no effort border on the model picker's right edge; the probe is not seeing it")
				}
				if !painted(x1, midY) {
					t.Fatal("Full access fill not painted at its left edge; the probe is not seeing it")
				}

				cx := (int(m.X*scale) + x0) / 2
				topEdge := int(math.Floor(float64((m.Y + 0.5) * scale)))
				botEdge := int(math.Floor(float64((m.Y + m.H - 0.5) * scale)))
				if !painted(cx, topEdge) || !painted(cx, botEdge) {
					t.Fatalf("effort border missing on the picker's top or bottom edge at x=%d", cx)
				}
				for _, y := range []int{y0 - 2, y0 - 1, y1, y1 + 1} {
					if painted(cx, y) {
						t.Fatalf("effort border paints device px y=%d outside the picker rows [%d,%d)", y, y0, y1)
					}
				}
			})
		}
	}
}
