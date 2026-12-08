package thread

import (
	"fmt"
	"image"
	"image/png"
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
// with the model picker set to effort, and returns the tester settled past
// the glow's fade-in.
func renderGlowComposer(t *testing.T, kind protocol.ThreadKind, effort protocol.ReasoningEffort, width int) *ui.Tester {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "opus",
		Capabilities: protocol.ProviderCapabilities{EffortLevels: []string{"low", "medium", "high", "xhigh", "max"}},
		Models:       []protocol.ModelInfo{{ID: "opus", ProviderID: "claude", Name: "Opus 5.5", Enabled: true}},
	}})
	st.UpsertThread(protocol.Thread{ID: "thr_glow", ProviderID: "claude", ModelID: "opus", Kind: kind, Effort: effort})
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
					tt := renderGlowComposer(t, kind, effort, width)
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
