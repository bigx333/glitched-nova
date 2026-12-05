package theme

import (
	"sync"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/plugins/loading"
	"github.com/egoist/mygo/plugins/sfsymbols"
	"github.com/egoist/mygo/ui"
)

// Minimal geometric SVG fallbacks for environments without macOS SF Symbols.
var (
	fallbackOnce sync.Once
	fallbackMap  map[string]*ui.SVG
	defaultIcon  *ui.SVG
)

func initFallbacks() {
	fallbackOnce.Do(func() {
		parse := func(path string) *ui.SVG {
			return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">` + path + `</svg>`))
		}
		defaultIcon = parse(`<circle cx="8" cy="8" r="5"/>`)
		fallbackMap = map[string]*ui.SVG{
			"sidebar.left":                parse(`<rect x="2" y="2.5" width="12" height="11" rx="2"/><line x1="6" y1="2.5" x2="6" y2="13.5"/>`),
			"chevron.left":                parse(`<polyline points="10 3.5 5.5 8 10 12.5"/>`),
			"chevron.right":               parse(`<polyline points="6 3.5 10.5 8 6 12.5"/>`),
			"chevron.down":                parse(`<polyline points="3.5 6 8 10.5 12.5 6"/>`),
			"plus":                        parse(`<line x1="8" y1="3" x2="8" y2="13"/><line x1="3" y1="8" x2="13" y2="8"/>`),
			"xmark":                       parse(`<line x1="4" y1="4" x2="12" y2="12"/><line x1="12" y1="4" x2="4" y2="12"/>`),
			"magnifyingglass":             parse(`<circle cx="7" cy="7" r="4.5"/><line x1="10.5" y1="10.5" x2="13.5" y2="13.5"/>`),
			"square.and.pencil":           parse(`<path d="M11.5 2.5l2 2-7 7H4.5v-2l7-7z"/><path d="M3 13.5h10"/>`),
			"pin":                         parse(`<path d="M5.5 3h5l-1 4 2 2H4.5l2-2-1-4z"/><line x1="8" y1="9" x2="8" y2="13.5"/>`),
			"bubble.left.and.bubble.right": parse(`<rect x="2" y="3" width="8" height="6.5" rx="1.5"/><path d="M6 11h6.5a1.5 1.5 0 0 0 1.5-1.5V6"/>`),
			"folder":                      parse(`<path d="M2 4.5a1.5 1.5 0 0 1 1.5-1.5h3l1.5 1.5h4.5A1.5 1.5 0 0 1 14 6v6a1.5 1.5 0 0 1-1.5 1.5h-9A1.5 1.5 0 0 1 2 12V4.5z"/>`),
			"doc.text":                    parse(`<path d="M4 2.5h5.5L13 6v7.5H4z"/><line x1="6" y1="8" x2="11" y2="8"/><line x1="6" y1="10.5" x2="9.5" y2="10.5"/>`),
			"terminal":                    parse(`<rect x="2" y="3" width="12" height="10" rx="2"/><polyline points="4.5 6.5 7 8.5 4.5 10.5"/><line x1="8.5" y1="10.5" x2="11.5" y2="10.5"/>`),
			"gearshape":                   parse(`<circle cx="8" cy="8" r="2.5"/><circle cx="8" cy="8" r="5.5"/>`),
			"arrow.up.left.and.arrow.down.right": parse(`<polyline points="9.5 3 13 3 13 6.5"/><line x1="8.5" y1="7.5" x2="13" y2="3"/><polyline points="6.5 13 3 13 3 9.5"/><line x1="7.5" y1="8.5" x2="3" y2="13"/>`),
			"arrow.down.right.and.arrow.up.left": parse(`<polyline points="12.5 6.5 9 6.5 9 3"/><line x1="13" y1="2.5" x2="9" y2="6.5"/><polyline points="3.5 9.5 7 9.5 7 13"/><line x1="3" y1="13.5" x2="7" y2="9.5"/>`),
			"sparkles":                    parse(`<path d="M8 2l1.4 4.2L13.5 8l-4.1 1.8L8 14l-1.4-4.2L2.5 8l4.1-1.8L8 2z"/>`),
			"bolt":                        parse(`<polygon points="9 2 4 9 8 9 7 14 12 7 8 7 9 2"/>`),
			"externaldrive":               parse(`<rect x="2" y="4" width="12" height="8" rx="2"/><line x1="2" y1="9.5" x2="14" y2="9.5"/>`),
			"brain":                       parse(`<circle cx="6" cy="7" r="3.5"/><circle cx="10" cy="7" r="3.5"/><circle cx="8" cy="10" r="3"/>`),
			"compass":                     parse(`<circle cx="8" cy="8" r="5.5"/><polygon points="6.5 6.5 10.5 5.5 9.5 9.5 5.5 10.5"/>`),
			"circle.inset.filled":         parse(`<circle cx="8" cy="8" r="5.5"/><circle cx="8" cy="8" r="2"/>`),
			"arrow.triangle.pull":         parse(`<circle cx="4.5" cy="4" r="1.5"/><circle cx="4.5" cy="12" r="1.5"/><circle cx="11.5" cy="12" r="1.5"/><line x1="4.5" y1="5.5" x2="4.5" y2="10.5"/><path d="M11.5 10.5V6.5a2 2 0 0 0-2-2H8"/>`),
			"arrow.triangle.branch":       parse(`<circle cx="4.5" cy="3.5" r="1.5"/><circle cx="4.5" cy="12.5" r="1.5"/><circle cx="11.5" cy="5.5" r="1.5"/><line x1="4.5" y1="5" x2="4.5" y2="11"/><path d="M11.5 7c0 2.5-2 3.5-7 4"/>`),
			"ellipsis":                    parse(`<circle cx="4" cy="8" r="1"/><circle cx="8" cy="8" r="1"/><circle cx="12" cy="8" r="1"/>`),
			"checkmark":                   parse(`<polyline points="3.5 8.5 6.5 11.5 12.5 4.5"/>`),
			"exclamationmark.triangle":    parse(`<polygon points="8 2.5 14 13 2 13"/><line x1="8" y1="6.5" x2="8" y2="9.5"/>`),
			"rectangle.split.2x1":         parse(`<rect x="2" y="3" width="12" height="10" rx="2"/><line x1="8" y1="3" x2="8" y2="13"/>`),
			"rectangle.split.1x2":         parse(`<rect x="2" y="3" width="12" height="10" rx="2"/><line x1="2" y1="8" x2="14" y2="8"/>`),
			"globe":                       parse(`<circle cx="8" cy="8" r="5.5"/><line x1="2.5" y1="8" x2="13.5" y2="8"/><ellipse cx="8" cy="8" rx="2.5" ry="5.5"/>`),
			"person.crop.circle":          parse(`<circle cx="8" cy="8" r="5.5"/><circle cx="8" cy="6.5" r="1.8"/><path d="M4.5 12a4 4 0 0 1 7 0"/>`),
			"shield":                      parse(`<path d="M8 2.5l5 2v3.5c0 3-2 4.8-5 5.8-3-1-5-2.8-5-5.8V4.5l5-2z"/>`),
			"doc.on.doc":                  parse(`<rect x="5" y="4.5" width="7.5" height="9" rx="1.5"/><path d="M3.5 11.5V3.5A1.5 1.5 0 0 1 5 2h5.5"/>`),
		}
	})
}

func fallbackFor(name string) *ui.SVG {
	initFallbacks()
	if svg, ok := fallbackMap[name]; ok {
		return svg
	}
	return defaultIcon
}

// Icon renders a crisp macOS SF Symbol via plugins/sfsymbols with a geometric
// SVG fallback when running on non-macOS systems or for unmapped names.
func Icon(c *ui.Context, sfName string, size float32, color ui.Color) ui.Element {
	if size <= 0 {
		size = 14
	}
	if color == (ui.Color{}) {
		color = Current(c).TextMuted
	}
	return sfsymbols.Symbol(c, sfName).
		Size(size).
		Color(color).
		Weight(sfsymbols.Medium).
		Fallback(fallbackFor(sfName)).Element
}

// IconFilled renders the filled SF Symbol variant when available.
func IconFilled(c *ui.Context, sfName string, size float32, color ui.Color) ui.Element {
	if size <= 0 {
		size = 14
	}
	if color == (ui.Color{}) {
		color = Current(c).Accent
	}
	return sfsymbols.Symbol(c, sfName).
		Size(size).
		Color(color).
		Weight(sfsymbols.Medium).
		Fill().
		Fallback(fallbackFor(sfName)).Element
}

// Spinner renders an animated native loading indicator via plugins/loading.
func Spinner(c *ui.Context, size float32, color ui.Color) ui.Element {
	if size <= 0 {
		size = 14
	}
	if color == (ui.Color{}) {
		color = Current(c).Accent
	}
	return loading.Arc(c, loading.Options{
		Size:   size,
		Color:  color,
		Easing: loading.EaseInOut,
	})
}

// ThinkingDots renders a subtle three-dot agent thinking indicator.
func ThinkingDots(c *ui.Context, size float32, color ui.Color) ui.Element {
	if size <= 0 {
		size = 10
	}
	if color == (ui.Color{}) {
		color = Current(c).Accent
	}
	return loading.BouncingDots(c, loading.Options{
		Size:  size,
		Color: color,
	})
}

// Badge renders a compact tabular-number badge (counts, unread indicators, tags).
func Badge(c *ui.Context, text string, fg, bg ui.Color) ui.Element {
	p := Current(c)
	if fg == (ui.Color{}) {
		fg = p.TextSecondary
	}
	if bg == (ui.Color{}) {
		bg = p.SurfaceHover
	}
	return ui.Row(c).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Padding(1, 6).
		MinHeight(18).
		Radius(PillRadius).
		Background(bg).
		Shrink(0).
		Children(func() {
			ui.Text(c, text).
				FontSize(11).
				FontWeight(700).
				TextColor(fg).
				FontFeatures("tnum").
				SingleLine()
		})
}

// Pill renders a capsule status chip with an optional SF Symbol icon.
func Pill(c *ui.Context, iconName, text string, fg, bg ui.Color) ui.Element {
	p := Current(c)
	if fg == (ui.Color{}) {
		fg = p.TextSecondary
	}
	if bg == (ui.Color{}) {
		bg = p.Surface
	}
	return ui.Row(c).
		AlignItems(ui.Center).
		Gap(5).
		Padding(2, 8).
		MinHeight(20).
		Radius(PillRadius).
		Background(bg).
		Border(HairlineWidth, p.Border).
		Shrink(0).
		Children(func() {
			if iconName != "" {
				Icon(c, iconName, 12, fg)
			}
			ui.Text(c, text).
				FontSize(12).
				FontWeight(450).
				TextColor(fg).
				SingleLine()
		})
}

// Divider renders a crisp 0.5px horizontal hairline divider (border-border-1).
func Divider(c *ui.Context) ui.Element {
	return ui.Box(c).
		FillWidth().
		Height(1).
		BorderWidth(0, 0, HairlineWidth, 0).
		BorderColor(Current(c).Hairline).
		Shrink(0)
}

// VerticalDivider renders a crisp 0.5px vertical hairline divider (border-border-1).
func VerticalDivider(c *ui.Context) ui.Element {
	return ui.Box(c).
		Width(1).
		FillHeight().
		BorderWidth(0, HairlineWidth, 0, 0).
		BorderColor(Current(c).Hairline).
		Shrink(0)
}

// EmptyState renders a centered placeholder with icon badge, heading, subtitle,
// and an optional action widget builder.
func EmptyState(c *ui.Context, iconName, title, subtitle string, action func()) ui.Element {
	p := Current(c)
	return ui.Column(c).
		Grow(1).
		FillWidth().
		Center().
		Padding(28).
		Gap(10).
		Children(func() {
			if iconName != "" {
				ui.Row(c).
					Size(44, 44).
					Center().
					Radius(PanelRadius).
					Background(p.Card).
					Border(HairlineWidth, p.CardHairline).
					Children(func() {
						Icon(c, iconName, 18, p.TextMuted)
					})
			}
			if title != "" {
				ui.Text(c, title).
					FontSize(14).
					FontWeight(500).
					TextColor(p.Text)
			}
			if subtitle != "" {
				ui.Text(c, subtitle).
					FontSize(13).
					FontWeight(450).
					TextColor(p.TextSecondary).
					MaxWidth(380)
			}
			if action != nil {
				ui.Row(c).Margin(6, 0, 0, 0).Children(action)
			}
		})
}

// SectionHeader renders Glitched Nova's quiet muted section heading with an
// optional right-side slot.
func SectionHeader(c *ui.Context, title string, trailing func()) ui.Element {
	p := Current(c)
	return ui.Row(c).
		FillWidth().
		Height(26).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Padding(0, 8).
		Gap(6).
		Shrink(0).
		Children(func() {
			ui.Text(c, title).
				FontSize(11).
				FontWeight(600).
				LetterSpacing(0.4).
				TextColor(p.TextFaint).
				SingleLine()
			if trailing != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(trailing)
			}
		})
}

// Keycap renders a subtle macOS keyboard shortcut cap (e.g. "⌘K").
func Keycap(c *ui.Context, label string) ui.Element {
	p := Current(c)
	return ui.Row(c).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Padding(1, 5).
		MinHeight(18).
		Radius(KbdRadius).
		Background(p.SurfaceHover).
		Border(1, p.Border).
		Shrink(0).
		Children(func() {
			ui.Text(c, label).
				FontSize(10.5).
				FontWeight(450).
				TextColor(p.TextMuted).
				Font("monospace").
				SingleLine()
		})
}

// IconButton creates a 28x28 ghost icon button with smooth hover fade and active state.
func IconButton(c *ui.Context, sfName, tooltip string, active bool) ui.Element {
	p := Current(c)
	btn := ui.ButtonBase(c).
		Size(28, 28).
		Center().
		Radius(ControlRadius).
		Cursor(ui.CursorPointer).
		Shrink(0)
	if tooltip != "" {
		btn.Tooltip(tooltip).Label(tooltip)
	}
	iconColor := p.TextMuted
	switch {
	case active:
		btn.Background(p.SurfaceActive)
		iconColor = p.Text
	case btn.Pressed():
		btn.Background(p.SurfacePressed)
		iconColor = p.Text
	case btn.Hovered():
		btn.Background(p.SurfaceHover).Transition(HoverFade)
		iconColor = p.Text
	default:
		btn.Background(ui.Transparent).Transition(HoverFade)
	}
	btn.Children(func() {
		Icon(c, sfName, 14, iconColor)
	})
	return btn
}

// GlassPanel builds a Liquid Glass container using plugins/glass with a subtle hairline border.
func GlassPanel(c *ui.Context, radius float32) ui.Element {
	p := Current(c)
	if radius <= 0 {
		radius = PanelRadius
	}
	return ui.Column(c).
		Radius(radius).
		Material(glass.Glass{Style: glass.Regular, Clarity: 0.35}).
		Border(HairlineWidth, p.Border).
		Clip()
}
