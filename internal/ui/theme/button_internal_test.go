package theme

import (
	"testing"

	"github.com/egoist/mygo/style"
)

func TestButtonAndToastContrast(t *testing.T) {
	for _, preset := range BuiltInPresets {
		accent, _ := ParseHex(preset.AccentHex)
		bg, _ := ParseHex(preset.BgHex)
		card, _ := ParseHex(preset.SurfaceHex)
		base, p := buildMyGoTheme(preset.Appearance == "dark", Overrides{Accent: accent, Background: bg, Surface: card}, nil)

		// The desktop toast uses MyGo's TextMuted token on PopoverSurface.
		if got := ContrastRatio(base.TextMuted, p.Popover); got < ContrastText {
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
				f := buttonFaceOf(p, variant)
				check(kind, "rest", f.fg, f.bg)
				check(kind, "hover", f.fgHover, f.hover)
				check(kind, "pressed", f.fgHover, f.pressed)
			}
			check("ghost", "active", p.Text, p.Active)
			check("all", "disabled", p.DisabledButtonInk, p.Hover)
		}
	}
}
