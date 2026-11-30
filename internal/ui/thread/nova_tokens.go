package thread

import (
	"sync"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// novaTokens holds Nova 0.10.0 exact sRGB sub-surface, hairline, foreground,
// semantic, and diff tokens derived from the active Light/Dark theme.Palette.
type novaTokens struct {
	Dark bool

	// Surfaces
	Card           ui.Color
	CardHover      ui.Color
	Secondary      ui.Color
	SecondaryHover ui.Color
	Section        ui.Color
	ComposerGround ui.Color

	// Hairline borders
	Border1    ui.Color
	Border2    ui.Color
	Border3    ui.Color
	CardBorder ui.Color

	// Muted foreground ramp
	Muted1 ui.Color
	Muted2 ui.Color
	Muted3 ui.Color

	// Accent & semantic
	PrimaryInk         ui.Color
	PrimarySolidBorder ui.Color
	PrimarySolidHover  ui.Color
	Destructive        ui.Color
	WarningFg          ui.Color
	Success            ui.Color
	Info               ui.Color
	Complete           ui.Color
	Progress           ui.Color

	// Diff tokens
	DiffAdd     ui.Color
	DiffDel     ui.Color
	DiffAddWash ui.Color
	DiffDelWash ui.Color
}

const (
	novaRadiusControl float32 = 6
	novaRadiusCard    float32 = 8
	novaRadiusPanel   float32 = 12
)

func novaStyle(p theme.Palette) novaTokens {
	if p.Dark {
		return novaTokens{
			Dark: true,

			Card:           ui.Hex("#1A1A1B"),
			CardHover:      ui.Hex("#1F1F20"),
			Secondary:      ui.RGBA(255, 255, 255, 0.08),
			SecondaryHover: ui.RGBA(255, 255, 255, 0.11),
			Section:        ui.RGBA(255, 255, 255, 0.035),
			ComposerGround: ui.Hex("#222223"),

			Border1:    ui.RGBA(255, 255, 255, 0.08),
			Border2:    ui.RGBA(255, 255, 255, 0.12),
			Border3:    ui.RGBA(255, 255, 255, 0.16),
			CardBorder: ui.RGBA(255, 255, 255, 0.08),

			Muted1: ui.Hex("#99999A"),
			Muted2: ui.Hex("#737374"),
			Muted3: ui.Hex("#535355"),

			PrimaryInk:         ui.Hex("#7699FB"),
			PrimarySolidBorder: p.Accent.Mix(ui.Hex("#000000"), 0.20),
			PrimarySolidHover:  p.Accent.Mix(ui.Hex("#000000"), 0.08),
			Destructive:        ui.Hex("#C7332F"),
			WarningFg:          ui.Hex("#F1D357"),
			Success:            ui.Hex("#68BD64"),
			Info:               ui.Hex("#0081F1"),
			Complete:           ui.Hex("#935EDF"),
			Progress:           ui.Hex("#EACC56"),

			DiffAdd:     ui.Hex("#60AE5C"),
			DiffDel:     ui.Hex("#DB6C66"),
			DiffAddWash: ui.Hex("#212721"),
			DiffDelWash: ui.Hex("#2B2222"),
		}
	}
	return novaTokens{
		Dark: false,

		Card:           ui.Hex("#FFFFFF"),
		CardHover:      ui.Hex("#F8F7F9"),
		Secondary:      ui.RGBA(0, 0, 0, 0.05),
		SecondaryHover: ui.RGBA(0, 0, 0, 0.08),
		Section:        ui.RGBA(0, 0, 0, 0.04),
		ComposerGround: ui.Hex("#F2F2F2"),

		Border1:    ui.RGBA(0, 0, 0, 0.08),
		Border2:    ui.RGBA(0, 0, 0, 0.11),
		Border3:    ui.RGBA(0, 0, 0, 0.15),
		CardBorder: ui.RGBA(0, 0, 0, 0.11),

		Muted1: ui.Hex("#666668"),
		Muted2: ui.Hex("#848486"),
		Muted3: ui.Hex("#9E9EA0"),

		PrimaryInk:         p.Accent,
		PrimarySolidBorder: p.Accent.Mix(ui.Hex("#000000"), 0.20),
		PrimarySolidHover:  p.Accent.Mix(ui.Hex("#000000"), 0.08),
		Destructive:        ui.Hex("#C7332F"),
		WarningFg:          ui.Hex("#A87F09"),
		Success:            ui.Hex("#00A20A"),
		Info:               ui.Hex("#0081F1"),
		Complete:           ui.Hex("#935EDF"),
		Progress:           ui.Hex("#F0BF00"),

		DiffAdd:     ui.Hex("#338A31"),
		DiffDel:     ui.Hex("#B9463F"),
		DiffAddWash: ui.Hex("#F3F8F2"),
		DiffDelWash: ui.Hex("#FCF4F2"),
	}
}

func applyCardChrome(el ui.Element, tk novaTokens) ui.Element {
	el.Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.CardBorder)
	if tk.Dark {
		el.Shadow(0, 0, 0, 1, ui.RGBA(0, 0, 0, 0.30))
	} else {
		el.Shadow(0, 1, 2, 0, ui.RGBA(0, 0, 0, 0.04))
	}
	return el
}

func applyComposerElevation(el ui.Element, tk novaTokens) ui.Element {
	if tk.Dark {
		return el.Shadow(0, 3, 10, 0, ui.RGBA(0, 0, 0, 0.18))
	}
	return el.Shadow(0, 4, 12, 0, ui.RGBA(0, 0, 0, 0.04))
}

func hairlineDivider(c *ui.Context, tk novaTokens) ui.Element {
	return ui.Box(c).FillWidth().Height(0.5).Background(tk.Border1).Shrink(0)
}

var (
	arrowUpOnce sync.Once
	arrowUpSVG  *ui.SVG
)

func sendArrowIcon(c *ui.Context, color ui.Color) ui.Element {
	arrowUpOnce.Do(func() {
		arrowUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><line x1="8" y1="12.5" x2="8" y2="3.5"/><polyline points="4 7.5 8 3.5 12 7.5"/></svg>`))
	})
	return ui.Icon(c, arrowUpSVG).Size(14, 14).TextColor(color)
}
