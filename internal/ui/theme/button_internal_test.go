package theme

import (
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestButtonAndToastContrast(t *testing.T) {
	custom := Preset{ID: "custom-dark", Appearance: "dark", AccentHex: "#8B7CF6", BgHex: "#696969", SurfaceHex: "#696969"}
	for _, preset := range append([]Preset{custom}, BuiltInPresets...) {
		accent, _ := ParseHex(preset.AccentHex)
		bg, _ := ParseHex(preset.BgHex)
		card, _ := ParseHex(preset.SurfaceHex)
		p := PaletteFor(preset.Appearance == "dark", Overrides{Accent: accent, Background: bg, Surface: card})

		if got := ContrastRatio(OnPopover(Roles.TextMuted)(p), p.Popover); got < ContrastText {
			t.Errorf("%s toast body: %.2f:1, want at least %.1f:1", preset.ID, got, ContrastText)
		}
		for name, surface := range map[string]style.Color{"chrome": p.Chrome, "panel": p.Panel, "card": p.Card, "popover": p.Popover} {
			check := func(kind, state string, ink, fill style.Color) {
				t.Helper()
				if got := ContrastRatio(ink, Over(fill, surface)); got < ContrastText {
					t.Errorf("%s %s %s on %s: %.2f:1, want at least %.1f:1", preset.ID, kind, state, name, got, ContrastText)
				}
			}
			for kind, variant := range map[string]ButtonVariant{
				"secondary": ButtonSecondary, "primary": ButtonPrimary, "ghost": ButtonGhost,
				"danger": ButtonDanger, "danger filled": ButtonDangerFilled, "danger charged": ButtonDangerCharged,
			} {
				f := buttonFaceOf(p, variant, false, surface)
				check(kind, "rest", f.fg, f.bg)
				check(kind, "hover", f.fgHover, f.hover)
				check(kind, "pressed", f.fgPressed, f.pressed)
				check(kind, "disabled", f.fgDisabled, p.Hover)
			}
			active := buttonFaceOf(p, ButtonGhost, true, surface)
			check("ghost", "active", active.fg, active.bg)
		}
	}
}

// A dark theme's popover can be light enough to need dark ink while the
// panel, cards and sidebar still need light ink.
func TestCustomDarkTextContrast(t *testing.T) {
	gray := style.Hex("#707070")
	p := PaletteFor(true, Overrides{Background: gray, Surface: gray})
	for name, role := range map[string]Role{"desktop": Roles.TextMuted, "phone": Roles.TextSecondary} {
		if got := ContrastRatio(OnPopover(role)(p), p.Popover); got < ContrastText {
			t.Errorf("%s toast body: %.2f:1, want at least %.1f:1", name, got, ContrastText)
		}
	}
	for name, bg := range map[string]style.Color{"panel": p.Panel, "card": p.Card, "sidebar": p.Sidebar} {
		text, secondary, muted := ContrastRatio(p.Text, bg), ContrastRatio(p.TextSecondary, bg), ContrastRatio(p.TextMuted, bg)
		if text <= secondary || secondary <= muted || muted < ContrastText {
			t.Errorf("%s: text %.3f:1, secondary %.3f:1, muted %.3f:1, want distinct levels at or above %.1f:1", name, text, secondary, muted, ContrastText)
		}
	}
}

func TestMountedButtonContrast(t *testing.T) {
	for label, variant := range map[string]ButtonVariant{"Remove": ButtonDangerFilled, "Cancel": ButtonSecondary} {
		t.Run(label, func(t *testing.T) {
			tt := ui.NewTester(func() {
				ApplySystemTheme(Overrides{})
				SurfaceColumn(Roles.Popover).Style(style.Padding(12)).Children(func() {
					Button("action", ButtonSpec{Variant: variant, Label: label}).OnClick(func() {})
				})
			}, 160, 72)
			defer tt.Close()
			const scale = 3 // Sample solid pixels inside the label strokes.
			tt.SetScale(scale)
			tt.SetDark(false)
			r, ok := tt.Find(label)
			if !ok {
				t.Fatalf("missing %s button", label)
			}
			check := func(dark bool, pressed bool) {
				t.Helper()
				tt.SetDark(dark)
				tt.Advance(time.Second)
				p := PaletteFor(dark, Overrides{})
				f := buttonFaceOf(p, variant, false, p.Popover)
				state, fill, fg := "hover", f.hover, f.fgHover
				if pressed {
					state, fill, fg = "pressed", f.pressed, f.fgPressed
				}
				img := tt.Image()
				px := img.RGBAAt(int((r.X+6)*scale), int(r.Center().Y*scale))
				if got := style.RGB(px.R, px.G, px.B); got != fill {
					t.Errorf("dark=%v %s: fill %v, want %v", dark, state, got, fill)
				}
				ink := color.RGBA{R: fg.R, G: fg.G, B: fg.B, A: 255}
				for y := int((r.Y + 4) * scale); y < int((r.Y+r.H-4)*scale); y++ {
					for x := int((r.X + 8) * scale); x < int((r.X+r.W-8)*scale); x++ {
						if img.RGBAAt(x, y) == ink {
							return
						}
					}
				}
				t.Errorf("dark=%v %s: no label pixels in %v", dark, state, ink)
			}
			tt.MoveTo(r.Center())
			check(false, false)
			check(true, false) // Same pointer, switched to Dark while hovered.
			tt.Press(r.Center(), 0)
			check(true, true)
			check(false, true) // Switch back to Light before releasing.
			tt.Release(r.Center())
		})
	}
}
