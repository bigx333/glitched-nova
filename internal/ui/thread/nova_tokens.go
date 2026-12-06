package thread

import (
	"sync"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// novaTokens holds the thread view's surface and hairline tokens derived
// from the active theme.Palette.
type novaTokens struct {
	Secondary ui.Color
	Border1   ui.Color
	Border2   ui.Color
}

const (
	heroComposerMinH float32 = 156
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
		Secondary: p.SurfaceHover,
		Border1:   p.BorderSubtle,
		Border2:   p.Border,
	}
}

func hairlineDivider(c *ui.Context, tk novaTokens) ui.Element {
	return ui.Box(c).FillWidth().Height(theme.HairlineWidth).Background(tk.Border1).Shrink(0)
}

var (
	threadSVGsOnce sync.Once
	arrowUpSVG     *ui.SVG
	paperclipSVG   *ui.SVG
	clockSVG       *ui.SVG
	refreshSVG     *ui.SVG
)

func initThreadSVGs() {
	threadSVGsOnce.Do(func() {
		parse := func(body string) *ui.SVG {
			return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
		}
		arrowUpSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><line x1="8" y1="12.5" x2="8" y2="3.5"/><polyline points="4 7.5 8 3.5 12 7.5"/></svg>`))
		paperclipSVG = parse(`<path d="M12.2 7.2L6.8 12.6a3 3 0 0 1-4.2-4.2l6.1-6.1a2 2 0 0 1 2.8 2.8L5.4 11.2a1 1 0 0 1-1.4-1.4l5.4-5.4"/>`)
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
