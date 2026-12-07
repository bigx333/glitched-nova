package thread

import (
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// novaTokens holds the thread view's surface and hairline tokens derived
// from the active theme.Palette.
type novaTokens struct {
	Secondary s.Color
	Border1   s.Color
	Border2   s.Color
}

const (
	heroComposerMinH float32 = 156
)

// threadPalette resolves the active Glitched Light/Dark Palette from
// theme.Current(c) and merges any compatible accent, background, and surface
// overrides from st so surfaces, borders, text, accent, and status colors stay
// aligned across standalone views and the full desktop shell.
func threadPalette(st *state.AppState) theme.Palette {
	p := theme.Current()
	if st == nil {
		return p
	}
	ov := theme.Overrides{
		Accent: st.ResolvedAccentColor(),
	}
	if st.BackgroundColor != (s.Color{}) && theme.IsColorDark(st.BackgroundColor) == p.Dark {
		ov.Background = st.BackgroundColor
	}
	if st.SurfaceColor != (s.Color{}) && theme.IsColorDark(st.SurfaceColor) == p.Dark {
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

func hairlineDivider(tk novaTokens) ui.Element {
	// TODO(mygo 1.0): .Background(tk.Border1) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Box().Style(s.Width(s.Fill), s.Height(theme.HairlineWidth), s.Background(tk.Border1), s.NoShrink(true))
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

func sendArrowIcon(color s.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(arrowUpSVG).Size(15, 15).Style(s.TextColor(color))
}

func paperclipIcon(size float32, color s.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(paperclipSVG).Size(size, size).Style(s.TextColor(color))
}

func clockIcon(size float32, color s.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(clockSVG).Size(size, size).Style(s.TextColor(color))
}

func refreshIcon(size float32, color s.Color) ui.Element {
	initThreadSVGs()
	return ui.Icon(refreshSVG).Size(size, size).Style(s.TextColor(color))
}
