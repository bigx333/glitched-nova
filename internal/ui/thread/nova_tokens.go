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

// threadPaletteCtx resolves the active Glitched Light/Dark Palette from c and
// merges any compatible accent, background, and surface overrides from st.
func threadPaletteCtx(c *ui.Context, st *state.AppState) theme.Palette {
	p := theme.PaletteFromContext(c)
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

// threadPalette resolves the active Glitched Light/Dark Palette from
// theme.Current() and merges any compatible accent, background, and surface
// overrides from st so surfaces, borders, text, accent, and status colors stay
// aligned across standalone views and the full desktop shell.
func threadPalette(st *state.AppState) theme.Palette {
	return threadPaletteCtx(ui.Current(), st)
}

func novaStyle(p theme.Palette) novaTokens {
	return novaTokens{
		Secondary: p.SurfaceHover,
		Border1:   p.BorderSubtle,
		Border2:   p.Border,
	}
}

func hairlineDivider(st *state.AppState) ui.Element {
	c := ui.Current()
	return ui.Box().Style(
		s.Width(s.Fill),
		s.Height(theme.HairlineWidth),
		s.Background(func() s.Color {
			if st != nil {
				_ = st.Track(state.DomainTheme)
			}
			return novaStyle(threadPaletteCtx(c, st)).Border1
		}),
		s.NoShrink(true),
	)
}

var (
	threadSVGsOnce sync.Once
	refreshSVG     *ui.SVG
)

func initThreadSVGs() {
	threadSVGsOnce.Do(func() {
		parse := func(body string) *ui.SVG {
			return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
		}
		refreshSVG = parse(`<path d="M13 8a5 5 0 1 1-1.3-3.4"/><polyline points="13 2.8 13 5.8 10 5.8"/>`)
	})
}

func refreshIcon[V s.ColorValue](size float32, color V) ui.Element {
	initThreadSVGs()
	return ui.Icon(refreshSVG).Style(s.Width(size), s.Height(size), s.TextColor(color))
}
