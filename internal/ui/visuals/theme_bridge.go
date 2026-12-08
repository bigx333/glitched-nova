package visuals

import (
	"context"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

var fallbackUIMu sync.Mutex

// dispatchUI runs fn on the caller-supplied UI dispatcher when present, or
// serializes direct signal writes when running headless without a window loop.
func dispatchUI(onUI func(func()), fn func()) {
	if fn == nil {
		return
	}
	if onUI != nil {
		onUI(fn)
		return
	}
	fallbackUIMu.Lock()
	defer fallbackUIMu.Unlock()
	fn()
}

// ArtifactFetcher loads persisted visual content and saves interactive UI state
// without coupling package visuals to daemon or app state implementations.
type ArtifactFetcher interface {
	FetchContent(ctx context.Context, id string, version int, fallbackPath string) (data []byte, contentType string, err error)
	SaveUIState(ctx context.Context, id string, uiStateJSON string) error
}

// HostActions carries host callbacks invoked by interactive widgets and HTML
// visuals. Nil callbacks are ignored safely.
type HostActions struct {
	SendPrompt   func(threadID, prompt string)
	OpenFile     func(threadID, path string, line int)
	OpenURL      func(rawURL string)
	CopyText     func(text string)
	OpenSidePane func(threadID, visualID, title, url string)
	NotifyToast  func(title, body string)
}

func rgbFromStyle(c style.Color) visual.RGB {
	return visual.RGB{R: c.R, G: c.G, B: c.B}
}

func styleFromRGB(c visual.RGB) style.Color {
	return style.RGB(c.R, c.G, c.B)
}

// ThemeTokensFromPalette converts a Nova UI Palette into framework-agnostic
// visual.ThemeTokens shared by native widgets and embedded HTML CSS variables.
func ThemeTokensFromPalette(p theme.Palette) visual.ThemeTokens {
	if p == (theme.Palette{}) {
		p = theme.DarkPalette(style.Color{})
	}
	surfaceSubtle := theme.Over(p.Hover, p.Canvas)
	border := theme.Over(p.Border, p.Canvas)
	return visual.ThemeTokens{
		Dark:          p.Dark,
		Background:    rgbFromStyle(p.Canvas),
		Surface:       rgbFromStyle(p.Surface),
		SurfaceSubtle: rgbFromStyle(surfaceSubtle),
		Text:          rgbFromStyle(p.Text),
		TextMuted:     rgbFromStyle(p.TextMuted),
		TextFaint:     rgbFromStyle(p.TextFaint),
		Border:        rgbFromStyle(border),
		Accent:        rgbFromStyle(p.Accent),
		AccentInk:     rgbFromStyle(p.AccentText),
		Success:       rgbFromStyle(p.Success),
		Warning:       rgbFromStyle(p.Warning),
		Danger:        rgbFromStyle(p.Danger),
		RadiusPx:      int(theme.CardRadius),
	}
}

// PaletteForAppearance resolves a dark or light palette preserving base's
// accent when appearance explicitly requests "dark" or "light".
func PaletteForAppearance(appearance string, base theme.Palette) theme.Palette {
	if base == (theme.Palette{}) {
		base = theme.DarkPalette(style.Color{})
	}
	switch strings.ToLower(strings.TrimSpace(appearance)) {
	case "dark":
		if base.Dark {
			return base
		}
		return theme.PaletteFor(true, theme.Overrides{Accent: base.Accent})
	case "light":
		if !base.Dark {
			return base
		}
		return theme.PaletteFor(false, theme.Overrides{Accent: base.Accent})
	default:
		return base
	}
}

// ChartColors returns the accent-aware 6-color chart series palette matching
// visual.ChartPalette so native charts and sandboxed HTML visuals share one palette.
func ChartColors(p theme.Palette) [6]style.Color {
	if p == (theme.Palette{}) {
		p = theme.DarkPalette(style.Color{})
	}
	raw := visual.ChartPalette(rgbFromStyle(p.Accent), rgbFromStyle(p.Canvas), p.Dark)
	var out [6]style.Color
	for i, c := range raw {
		out[i] = styleFromRGB(c)
	}
	return out
}

// ToneColor maps a declarative widget semantic tone token to its solid color in p.
func ToneColor(p theme.Palette, tone string) style.Color {
	if p == (theme.Palette{}) {
		p = theme.DarkPalette(style.Color{})
	}
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "", "default", "text":
		return p.Text
	case "muted":
		return p.TextMuted
	case "faint":
		return p.TextFaint
	case "accent":
		return p.Accent
	case "success":
		return p.Success
	case "warning":
		return p.Warning
	case "danger":
		return p.Danger
	case "chart1":
		return ChartColors(p)[0]
	case "chart2":
		return ChartColors(p)[1]
	case "chart3":
		return ChartColors(p)[2]
	case "chart4":
		return ChartColors(p)[3]
	case "chart5":
		return ChartColors(p)[4]
	case "chart6":
		return ChartColors(p)[5]
	default:
		return p.Text
	}
}

// toneColors returns solid, readable ink, and soft tint colors for a semantic tone.
func toneColors(p theme.Palette, tone string) theme.ToneColors {
	if p == (theme.Palette{}) {
		p = theme.DarkPalette(style.Color{})
	}
	switch strings.ToLower(strings.TrimSpace(tone)) {
	case "", "default", "text":
		return theme.ToneColors{Solid: p.TextMuted, Ink: p.Text, Soft: p.Hover}
	case "muted":
		return theme.ToneColors{Solid: p.TextMuted, Ink: p.TextMuted, Soft: p.Hover}
	case "faint":
		return theme.ToneColors{Solid: p.TextFaint, Ink: p.TextFaint, Soft: p.Hover}
	case "accent":
		return p.Tone(theme.ToneAccent)
	case "success":
		return p.Tone(theme.ToneSuccess)
	case "warning":
		return p.Tone(theme.ToneWarning)
	case "danger":
		return p.Tone(theme.ToneDanger)
	case "chart1", "chart2", "chart3", "chart4", "chart5", "chart6":
		return p.Tint(ToneColor(p, tone))
	default:
		return theme.ToneColors{Solid: p.TextMuted, Ink: p.Text, Soft: p.Hover}
	}
}
