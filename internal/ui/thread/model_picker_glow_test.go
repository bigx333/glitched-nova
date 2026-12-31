package thread

import (
	"fmt"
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
	t.Cleanup(tt.Close)
	return settleGlow(tt)
}

func glowState() *state.AppState {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "opus",
		Capabilities: protocol.ProviderCapabilities{EffortLevels: []string{"low", "medium", "high", "xhigh", "max"}},
		Models:       []protocol.ModelInfo{{ID: "opus", ProviderID: "claude", Name: "Opus 5.5", Enabled: true, SupportsEffort: true}},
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

// The effort pill sits inside the model picker at every effort and width,
// with and without the GPU glow (#160).
func TestModelPickerEffortPillStaysInsidePicker(t *testing.T) {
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
					if pr.X < b.X || pr.Y < b.Y || pr.X+pr.W > b.X+b.W || pr.Y+pr.H > b.Y+b.H {
						t.Fatalf("pill text %+v leaves picker %+v", pr, b)
					}
					if shots != "" {
						f, err := os.Create(filepath.Join(shots, fmt.Sprintf("%s-%d-%s.png", map[protocol.ThreadKind]string{"": "thread", protocol.ThreadKindCaptain: "captain"}[kind], width, effort)))
						if err == nil {
							_ = png.Encode(f, tt.Image())
							_ = f.Close()
						}
					}
				})
			}
		}
	}
}

// The model picker, with its crisp effort border (no GPU blur), never
// covers the Full access picker beside it, in the composer and in the
// launch bar.
func TestModelPickerDoesNotOverlapFullAccess(t *testing.T) {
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
			tt := ui.NewTesterWith(func() {
				theme.ApplyTheme(true, s.Color{})
				RenderLaunchPickers(st, "lp", cfg, "")
			}, 900, 300, ui.TesterOptions{ReduceMotion: true})
			t.Cleanup(tt.Close)
			return settleGlow(tt)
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
				perm, ok := tt.AccessNamed("Access: Full access")
				if !ok {
					t.Fatalf("Full access picker not rendered; texts=%q", tt.Texts())
				}
				m, p := model.Bounds, perm.Bounds
				if m.X < p.X+p.W && p.X < m.X+m.W && m.Y < p.Y+p.H && p.Y < m.Y+m.H {
					t.Fatalf("model picker %+v overlaps Full access %+v", m, p)
				}
			})
		}
	}
}
