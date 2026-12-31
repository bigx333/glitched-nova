package mobile

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestButtonAndToastContrast(t *testing.T) {
	for _, preset := range theme.BuiltInPresets {
		var st state.AppState
		st.ApplyThemePreset(preset)
		p := theme.PaletteFor(st.DarkMode, st.ThemeColors())
		if got := theme.ContrastRatio(theme.OnPopover(theme.Roles.TextSecondary)(p), p.Popover); got < theme.ContrastText {
			t.Errorf("%s toast body: %.2f:1, want at least %.1f:1", preset.ID, got, theme.ContrastText)
		}
		for name, surface := range map[string]style.Color{"chrome": p.Chrome, "panel": p.Panel, "card": p.Card, "popover": p.Popover} {
			check := func(kind string, f buttonFace) {
				t.Helper()
				for state, fill := range map[string]style.Color{"rest": f.fill, "pressed": f.pressed} {
					if got := theme.ContrastRatio(f.ink, theme.Over(fill, surface)); got < theme.ContrastText {
						t.Errorf("%s %s %s on %s: %.2f:1, want at least %.1f:1", preset.ID, kind, state, name, got, theme.ContrastText)
					}
				}
			}
			check("disabled", disabledFace(p))
			for kind, variant := range map[string]ButtonVariant{
				"secondary": ButtonSecondary, "primary": ButtonPrimary, "ghost": ButtonGhost,
				"danger": ButtonDanger, "danger filled": ButtonDangerFilled, "tonal": ButtonTonal,
			} {
				check(kind, buttonFaceOf(p, variant, theme.ToneNeutral))
			}
			for tone, v := range map[string]theme.Tone{
				"accent": theme.ToneAccent, "success": theme.ToneSuccess, "warning": theme.ToneWarning,
				"danger": theme.ToneDanger, "info": theme.ToneInfo,
			} {
				check("tonal "+tone, buttonFaceOf(p, ButtonTonal, v))
			}
		}
	}
}

func TestMountedDisabledButtonContrast(t *testing.T) {
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		ui.Column().Style(style.Padding(12), style.Background(style.Palette.Background)).Children(func() {
			Button("remove", ButtonSpec{Variant: ButtonDangerFilled, Label: "Remove", Disabled: true})
		})
	}, 390, 84)
	defer tt.Close()
	tt.SetScale(3) // Sample solid pixels inside the label strokes.
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Advance(time.Second)
		r, ok := tt.Find("Remove")
		if !ok {
			t.Fatal("missing Remove button")
		}
		p := theme.PaletteFor(dark, theme.Overrides{})
		f := disabledFace(p)
		colors := colorsIn(tt.Image(), r)
		for name, want := range map[string]style.Color{"label": f.ink, "fill": theme.Over(f.fill, p.Panel)} {
			if colors[color.RGBA{R: want.R, G: want.G, B: want.B, A: 255}] == 0 {
				t.Errorf("dark=%v: no disabled %s pixels in %v", dark, name, want)
			}
		}
	}
}
