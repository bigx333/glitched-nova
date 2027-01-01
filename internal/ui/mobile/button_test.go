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
	custom := theme.Preset{ID: "custom-dark", Appearance: "dark", AccentHex: "#8B7CF6", BgHex: "#696969", SurfaceHex: "#696969"}
	for _, preset := range append([]theme.Preset{custom}, theme.BuiltInPresets...) {
		var st state.AppState
		st.ApplyThemePreset(preset)
		p := theme.PaletteFor(st.DarkMode, st.ThemeColors())
		if got := theme.ContrastRatio(theme.OnPopover(theme.Roles.TextSecondary)(p), p.Popover); got < theme.ContrastText {
			t.Errorf("%s toast body: %.2f:1, want at least %.1f:1", preset.ID, got, theme.ContrastText)
		}
		for name, surface := range map[string]style.Color{"chrome": p.Chrome, "panel": p.Panel, "card": p.Card, "popover": p.Popover} {
			check := func(kind string, spec ButtonSpec) {
				t.Helper()
				for state, pressed := range map[string]bool{"rest": false, "pressed": true} {
					f := buttonFaceOf(p, spec, pressed, surface)
					if got := theme.ContrastRatio(f.ink, theme.Over(f.fill, surface)); got < theme.ContrastText {
						t.Errorf("%s %s %s on %s: %.2f:1, want at least %.1f:1", preset.ID, kind, state, name, got, theme.ContrastText)
					}
				}
			}
			for kind, variant := range map[string]ButtonVariant{
				"secondary": ButtonSecondary, "primary": ButtonPrimary, "ghost": ButtonGhost,
				"danger": ButtonDanger, "danger filled": ButtonDangerFilled, "tonal": ButtonTonal,
			} {
				check(kind, ButtonSpec{Variant: variant})
				check(kind+" disabled", ButtonSpec{Variant: variant, Disabled: true})
			}
			for tone, v := range map[string]theme.Tone{
				"accent": theme.ToneAccent, "success": theme.ToneSuccess, "warning": theme.ToneWarning,
				"danger": theme.ToneDanger, "info": theme.ToneInfo,
			} {
				check("tonal "+tone, ButtonSpec{Variant: ButtonTonal, Tone: v})
			}
		}
	}
}

func TestMountedDisabledButtonContrast(t *testing.T) {
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		theme.SurfaceColumn(theme.Roles.Panel).Style(style.Padding(12)).Children(func() {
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
		f := disabledFace(p, p.Panel)
		colors := colorsIn(tt.Image(), r)
		for name, want := range map[string]style.Color{"label": f.ink, "fill": theme.Over(f.fill, p.Panel)} {
			if colors[color.RGBA{R: want.R, G: want.G, B: want.B, A: 255}] == 0 {
				t.Errorf("dark=%v: no disabled %s pixels in %v", dark, name, want)
			}
		}
	}
}

func TestPhoneRevertContrast(t *testing.T) {
	_, st, sh, tt := diffsPhone(t)
	// The translucent toolbar button needs light text on the panel, while
	// the Cancel button on the confirmation sheet needs dark text.
	st.ApplyThemePreset(theme.Preset{
		ID: "custom-dark", Appearance: "dark", AccentHex: "#FFD166", BgHex: "#606060", SurfaceHex: "#707070",
	})
	openDiffsFile(st, sh, tt)
	tapLine(t, tt, 1)
	tt.SetScale(3)
	p := theme.PaletteFor(true, st.ThemeColors())
	check := func(label string, variant ButtonVariant, surface style.Color) {
		t.Helper()
		button, ok := tt.AccessByRole(ui.RoleButton, label)
		if !ok {
			t.Fatalf("missing %q button", label)
		}
		face := buttonFaceOf(p, ButtonSpec{Variant: variant}, false, surface)
		fill := theme.Over(face.fill, surface)
		colors := colorsIn(tt.Image(), button.Bounds)
		for name, want := range map[string]style.Color{"label": face.ink, "fill": fill} {
			if colors[color.RGBA{R: want.R, G: want.G, B: want.B, A: 255}] == 0 {
				t.Fatalf("%s: no %s pixels in %v", label, name, want)
			}
		}
		ratio := theme.ContrastRatio(face.ink, fill)
		t.Logf("%s: %.2f:1", label, ratio)
		if ratio < theme.ContrastText {
			t.Errorf("%s: %.2f:1, want at least %.1f:1", label, ratio, theme.ContrastText)
		}
	}
	check("Revert this change", ButtonSecondary, p.Panel)
	press(t, tt, "Revert this change")
	check("Revert", ButtonDangerFilled, p.Popover)
	check("Cancel", ButtonGhost, p.Popover)
}

// The same translucent button can need opposite inks on a sheet and on a
// card inside it, even when the panel and card use the same custom gray.
func TestMountedTonalButtonContrast(t *testing.T) {
	gray := style.Hex("#696969")
	var p theme.Palette
	tt := ui.NewTester(func() {
		p = theme.ApplyThemeWithOverrides(true, theme.Overrides{Background: gray, Surface: gray})
		theme.SurfaceColumn(theme.Roles.Popover).Style(style.Padding(12), style.Gap(8)).Children(func() {
			Button("sheet", ButtonSpec{Variant: ButtonTonal, Label: "Sheet"}).OnClick(func() {})
			Group(func() {
				Button("card", ButtonSpec{Variant: ButtonTonal, Label: "Card"}).OnClick(func() {})
			})
		})
	}, 390, 160)
	defer tt.Close()
	tt.SetScale(3)
	for label, surface := range map[string]style.Color{"Card": p.Card, "Sheet": p.Popover} {
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %s button", label)
		}
		for _, pressed := range []bool{false, true} {
			if pressed {
				tt.Press(r.Center(), 0)
			}
			tt.Advance(time.Second)
			f := buttonFaceOf(p, ButtonSpec{Variant: ButtonTonal}, pressed, surface)
			colors := colorsIn(tt.Image(), r)
			for name, want := range map[string]style.Color{"label": f.ink, "fill": theme.Over(f.fill, surface)} {
				if colors[color.RGBA{R: want.R, G: want.G, B: want.B, A: 255}] == 0 {
					t.Errorf("%s pressed=%v: no %s pixels in %v", label, pressed, name, want)
				}
			}
			t.Logf("%s pressed=%v: %.3f:1", label, pressed, theme.ContrastRatio(f.ink, theme.Over(f.fill, surface)))
		}
		tt.Release(r.Center())
	}
}
