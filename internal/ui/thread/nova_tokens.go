package thread

import (
	"sync"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// novaTokens holds Glitched Nova's semantic surface, hairline, foreground,
// accent, and diff tokens derived directly from the active theme.Palette.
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
	novaRadiusControl float32 = theme.ControlRadius
	novaRadiusCard    float32 = theme.CardRadius
	novaRadiusPanel   float32 = theme.PanelRadius
	composerRadius    float32 = 20
	popoverRadius     float32 = 16
	heroComposerMinH  float32 = 156
)

// threadPalette resolves the active Glitched Light/Dark Palette from
// theme.Current(c) and merges any compatible accent, background, and surface
// overrides from st so surfaces, borders, text, accent, and status colors stay
// aligned across standalone views and the full desktop shell.
func threadPalette(c *ui.Context, st *state.AppState) theme.Palette {
	p := theme.Current(c)
	if st == nil {
		return p
	}
	ov := theme.Overrides{
		Accent: st.ResolvedAccentColor(),
	}
	if st.BackgroundColor != (ui.Color{}) && theme.IsColorDark(st.BackgroundColor) == p.Dark {
		ov.Background = st.BackgroundColor
	}
	if st.SurfaceColor != (ui.Color{}) && theme.IsColorDark(st.SurfaceColor) == p.Dark {
		ov.Surface = st.SurfaceColor
	}
	return theme.ApplyPaletteOverrides(p, ov)
}

func novaStyle(p theme.Palette) novaTokens {
	return novaTokens{
		Dark: p.Dark,

		Card:           p.Card,
		CardHover:      p.CardHover,
		Secondary:      p.SurfaceHover,
		SecondaryHover: p.SurfaceActive,
		Section:        p.Section,
		ComposerGround: p.Surface,

		Border1:    p.BorderSubtle,
		Border2:    p.Border,
		Border3:    p.BorderStrong,
		CardBorder: p.CardHairline,

		Muted1: p.TextSecondary,
		Muted2: p.TextMuted,
		Muted3: p.TextFaint,

		PrimaryInk:         p.AccentInk,
		PrimarySolidBorder: p.Accent.Mix(ui.Hex("#000000"), 0.20),
		PrimarySolidHover:  p.AccentHover,
		Destructive:        p.Red,
		WarningFg:          p.Amber,
		Success:            p.Green,
		Info:               p.Blue,
		Complete:           p.Complete,
		Progress:           p.Progress,

		DiffAdd:     p.DiffAdd,
		DiffDel:     p.DiffDel,
		DiffAddWash: p.DiffAddBg,
		DiffDelWash: p.DiffDelBg,
	}
}

func composerShadowColor(p theme.Palette) ui.Color {
	if p.Dark {
		return ui.RGBA(0, 0, 0, 0.28)
	}
	return ui.RGBA(0, 0, 0, 0.08)
}

func popoverShadowColor(p theme.Palette) ui.Color {
	if p.Dark {
		return ui.RGBA(0, 0, 0, 0.35)
	}
	return ui.RGBA(0, 0, 0, 0.14)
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
		return el.Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.28))
	}
	return el.Shadow(0, 12, 32, 0, ui.RGBA(0, 0, 0, 0.08))
}

func hairlineDivider(c *ui.Context, tk novaTokens) ui.Element {
	return ui.Box(c).FillWidth().Height(0.5).Background(tk.Border1).Shrink(0)
}

var (
	threadSVGsOnce     sync.Once
	arrowUpSVG         *ui.SVG
	paperclipSVG       *ui.SVG
	handSVG            *ui.SVG
	shieldTerminalSVG  *ui.SVG
	shieldAlertSVG     *ui.SVG
	planChecklistSVG   *ui.SVG
	clockSVG           *ui.SVG
	refreshSVG         *ui.SVG
)

func initThreadSVGs() {
	threadSVGsOnce.Do(func() {
		parse := func(body string) *ui.SVG {
			return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
		}
		arrowUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><line x1="8" y1="12.5" x2="8" y2="3.5"/><polyline points="4 7.5 8 3.5 12 7.5"/></svg>`))
		paperclipSVG = parse(`<path d="M12.2 7.2L6.8 12.6a3 3 0 0 1-4.2-4.2l6.1-6.1a2 2 0 0 1 2.8 2.8L5.4 11.2a1 1 0 0 1-1.4-1.4l5.4-5.4"/>`)
		handSVG = parse(`<path d="M11 8V4.2a1 1 0 0 0-2 0V7"/><path d="M9 7V3.2a1 1 0 0 0-2 0V7"/><path d="M7 7.5V4.5a1 1 0 0 0-2 0V10"/><path d="M5 10l-1.2-1.4a1 1 0 0 0-1.5 1.3l2.4 3.1A3.5 3.5 0 0 0 7.5 14.3H9a4 4 0 0 0 4-4V6a1 1 0 0 0-2 0v2"/>`)
		shieldTerminalSVG = parse(`<path d="M8 2.2l5 2v3.6c0 3.1-2 4.9-5 6-3-1.1-5-2.9-5-6V4.2l5-2z"/><polyline points="5.8 7 7.4 8.3 5.8 9.6"/><line x1="8.4" y1="9.6" x2="10.4" y2="9.6"/>`)
		shieldAlertSVG = parse(`<path d="M8 2.2l5 2v3.6c0 3.1-2 4.9-5 6-3-1.1-5-2.9-5-6V4.2l5-2z"/><line x1="8" y1="5.8" x2="8" y2="8.8"/><circle cx="8" cy="11.1" r="0.6" fill="currentColor" stroke="none"/>`)
		planChecklistSVG = parse(`<rect x="2.5" y="2.5" width="11" height="11" rx="2"/><polyline points="5 6 6.2 7.2 8.2 5.2"/><line x1="9.5" y1="6.2" x2="11.2" y2="6.2"/><line x1="5" y1="10" x2="11.2" y2="10"/>`)
		clockSVG = parse(`<circle cx="8" cy="8" r="5.5"/><polyline points="8 5 8 8 10.3 9.3"/>`)
		refreshSVG = parse(`<path d="M13 8a5 5 0 1 1-1.3-3.4"/><polyline points="13 2.8 13 5.8 10 5.8"/>`)
	})
}

func sendArrowIcon(c *ui.Context, color ui.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(c, arrowUpSVG).Size(15, 15).TextColor(color)
}

func paperclipIcon(c *ui.Context, size float32, color ui.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(c, paperclipSVG).Size(size, size).TextColor(color)
}

func clockIcon(c *ui.Context, size float32, color ui.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(c, clockSVG).Size(size, size).TextColor(color)
}

func refreshIcon(c *ui.Context, size float32, color ui.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(c, refreshSVG).Size(size, size).TextColor(color)
}

func accessSVG(mode protocolPermissionIconKind) *ui.SVG {
	initThreadSVGs()
	switch mode {
	case permIconAsk:
		return handSVG
	case permIconAuto:
		return shieldTerminalSVG
	case permIconFull:
		return shieldAlertSVG
	default:
		return planChecklistSVG
	}
}

type protocolPermissionIconKind uint8

const (
	permIconAsk protocolPermissionIconKind = iota
	permIconAuto
	permIconFull
	permIconPlan
)
