// Package theme provides Glitched Nova's native macOS light and dark palettes,
// Glitched visual primitives (ambient glow, frosted surfaces, working conic
// glow, shimmer shader text, keycaps, ghost buttons, provider tiles),
// typography and geometry tokens, SF Symbol and loading-spinner helpers,
// reusable pure-Go UI primitives, and procedural completion audio cues.
package theme

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Exact shell & layout geometry constants (DIPs).
const (
	TabStripHeight        float32 = 40
	TrafficLightInset     float32 = 76
	HeaderHeight          float32 = 44
	SidebarDefaultWidth   float32 = 240
	SidebarMinWidth       float32 = 224
	SidebarMaxWidth       float32 = 330
	SidebarSnapCloseWidth float32 = 112
	PanelRadius           float32 = 12
	CardRadius            float32 = 8
	SidebarRowRadius      float32 = 7
	ControlRadius         float32 = 6
	KbdRadius             float32 = 4
	InnerRadius           float32 = 2
	PillRadius            float32 = 999
	HairlineWidth         float32 = 0.5
)

// AccentOption describes one of Glitched's curated accent swatches.
type AccentOption struct {
	Name  string
	Hex   string
	Color ui.Color
}

// DefaultAccentName is Glitched's signature Violet accent.
const DefaultAccentName = "Violet"

// Accents lists Glitched's 5 curated accent colors.
var Accents = []AccentOption{
	{Name: "Violet", Hex: "#8b7cf6", Color: ui.Hex("#8b7cf6")},
	{Name: "Blue", Hex: "#3b82f6", Color: ui.Hex("#3b82f6")},
	{Name: "Teal", Hex: "#14b8a6", Color: ui.Hex("#14b8a6")},
	{Name: "Orange", Hex: "#f97316", Color: ui.Hex("#f97316")},
	{Name: "Pink", Hex: "#ec4899", Color: ui.Hex("#ec4899")},
}

// DefaultLightAccent is Glitched's signature Violet accent for Light mode.
var DefaultLightAccent = ui.Hex("#8b7cf6")

// DefaultDarkAccent is Glitched's signature Violet accent for Dark mode.
var DefaultDarkAccent = ui.Hex("#8b7cf6")

// Preset describes a built-in Glitched Nova color theme preset.
type Preset struct {
	ID         string
	Name       string
	Appearance string // "light" | "dark"
	AccentHex  string
	SurfaceHex string
	BgHex      string
	Tagline    string
}

// BuiltInPresets lists Glitched Nova's curated built-in color theme presets.
var BuiltInPresets = []Preset{
	{ID: "glitched-dark", Name: "Glitched Dark", Appearance: "dark", AccentHex: "#8b7cf6", SurfaceHex: "#18181b", BgHex: "#0c0c0e", Tagline: "Glitched's default graphite canvas with signature violet accent"},
	{ID: "glitched-light", Name: "Glitched Light", Appearance: "light", AccentHex: "#8b7cf6", SurfaceHex: "#f6f6f7", BgHex: "#ffffff", Tagline: "Glitched's crisp daylight canvas with signature violet accent"},
	{ID: "nova-light", Name: "Nova Daylight", Appearance: "light", AccentHex: "#3B5DE8", SurfaceHex: "#FAFAFB", BgHex: "#F2F2F4", Tagline: "Nova's neutral light ladder with crisp cobalt accent"},
	{ID: "nova-dark", Name: "Nova Midnight", Appearance: "dark", AccentHex: "#456AF6", SurfaceHex: "#121213", BgHex: "#09090A", Tagline: "Nova's neutral graphite dark workspace"},
	{ID: "emerald-pine", Name: "Forest Pine", Appearance: "dark", AccentHex: "#10B981", SurfaceHex: "#18221F", BgHex: "#111917", Tagline: "Calm emerald focus for long coding sessions"},
	{ID: "amber-studio", Name: "Ember Studio", Appearance: "dark", AccentHex: "#F59E0B", SurfaceHex: "#24201A", BgHex: "#1B1814", Tagline: "Warm amber contrast with muted graphite"},
	{ID: "rose-quartz", Name: "Rose Quartz", Appearance: "light", AccentHex: "#E11D48", SurfaceHex: "#FFF5F7", BgHex: "#FFFFFF", Tagline: "Vibrant crimson highlight on clean ivory"},
	{ID: "violet-dusk", Name: "Violet Dusk", Appearance: "dark", AccentHex: "#8B5CF6", SurfaceHex: "#211E2D", BgHex: "#171521", Tagline: "Deep amethyst palette inspired by Linear"},
}

// FindBuiltInPreset looks up a built-in theme preset by ID (case-insensitive).
func FindBuiltInPreset(id string) (Preset, bool) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return Preset{}, false
	}
	for _, p := range BuiltInPresets {
		if strings.EqualFold(p.ID, trimmed) {
			return p, true
		}
	}
	return Preset{}, false
}

// Overrides carries optional theme color overrides applied on top of a base
// Light or Dark Palette.
type Overrides struct {
	Accent     ui.Color
	Background ui.Color
	Surface    ui.Color
}

// IsColorDark reports whether col has dark perceived luminance in sRGB space.
func IsColorDark(col ui.Color) bool {
	lum := 0.2126*float64(col.R) + 0.7152*float64(col.G) + 0.0722*float64(col.B)
	return lum < 128.0
}

// FormatHex formats a non-zero ui.Color as a lowercase #rrggbb hex string.
func FormatHex(col ui.Color) string {
	if col == (ui.Color{}) {
		return ""
	}
	return fmt.Sprintf("#%02x%02x%02x", col.R, col.G, col.B)
}

// AccentByName resolves one of Glitched's named accents (case-insensitive,
// accepting optional "accent-" prefix), defaulting to Violet (#8b7cf6).
func AccentByName(name string) ui.Color {
	trimmed := strings.TrimSpace(name)
	trimmed = strings.TrimPrefix(strings.ToLower(trimmed), "accent-")
	for _, a := range Accents {
		if strings.ToLower(a.Name) == trimmed {
			return a.Color
		}
	}
	return DefaultDarkAccent
}

// AccentNameForColor returns the curated Glitched accent name matching col,
// or "" if col is a custom accent color.
func AccentNameForColor(col ui.Color) string {
	for _, a := range Accents {
		if a.Color == col {
			return a.Name
		}
	}
	return ""
}

// NormalizeAccentName returns the canonical Glitched accent name (e.g. "Violet")
// if name matches one of Accents (case-insensitive, optional "accent-" prefix),
// or "" if unrecognized.
func NormalizeAccentName(name string) string {
	trimmed := strings.TrimSpace(name)
	trimmed = strings.TrimPrefix(strings.ToLower(trimmed), "accent-")
	for _, a := range Accents {
		if strings.ToLower(a.Name) == trimmed {
			return a.Name
		}
	}
	return ""
}

// Palette defines Glitched Nova's semantic color tokens for both Light and Dark modes.
type Palette struct {
	Dark bool

	// Glitched core surfaces & states.
	Canvas ui.Color
	Hover  ui.Color
	Active ui.Color

	// Window chrome, sidebar, inset panel, and elevated surfaces.
	Chrome          ui.Color
	Sidebar         ui.Color
	Panel           ui.Color
	Surface         ui.Color
	SurfaceElevated ui.Color
	SurfaceHover    ui.Color
	SurfacePressed  ui.Color
	SurfaceActive   ui.Color
	Card            ui.Color
	CardHover       ui.Color
	Popover         ui.Color
	Section         ui.Color

	// Borders, hairlines, and subtle elevation rings.
	Border       ui.Color
	BorderSubtle ui.Color
	BorderStrong ui.Color
	Hairline     ui.Color
	CardHairline ui.Color
	CardShadow   ui.Color

	// Typography hierarchy.
	Text            ui.Color
	TextSecondary   ui.Color
	TextMuted       ui.Color
	TextFaint       ui.Color
	TabInactiveText ui.Color
	TabHoverText    ui.Color
	IconMuted       ui.Color

	// Accent and focus colors.
	Accent        ui.Color
	AccentHover   ui.Color
	AccentPressed ui.Color
	AccentSoft    ui.Color
	AccentInk     ui.Color
	AccentText    ui.Color
	FocusRing     ui.Color
	TextLink      ui.Color

	// Glitched semantic color tokens.
	Green      ui.Color
	Red        ui.Color
	Amber      ui.Color
	Blue       ui.Color
	DangerDeep ui.Color

	// Semantic status colors.
	Success     ui.Color
	SuccessSoft ui.Color
	Warning     ui.Color
	WarningSoft ui.Color
	Danger      ui.Color
	DangerSoft  ui.Color
	Info        ui.Color
	InfoSoft    ui.Color
	Complete    ui.Color
	Progress    ui.Color

	// Code & diff tokens.
	CodeBg    ui.Color
	DiffAdd   ui.Color
	DiffAddBg ui.Color
	DiffDel   ui.Color
	DiffDelBg ui.Color

	// Selection & inverse overlays.
	Selection   ui.Color
	Inverse     ui.Color
	InverseText ui.Color
}

func applyPaletteAccent(p Palette, accent ui.Color) Palette {
	if accent == (ui.Color{}) {
		if p.Dark {
			accent = DefaultDarkAccent
		} else {
			accent = DefaultLightAccent
		}
	}
	p.Accent = accent
	p.AccentHover = accent.Mix(ui.Hex("#ffffff"), 0.12)
	p.AccentPressed = accent.Mix(ui.Hex("#000000"), 0.12)
	p.AccentText = ui.Hex("#ffffff")
	p.Selection = accent.Alpha(0.35)
	p.FocusRing = accent.Alpha(0.6)
	if p.Dark {
		p.AccentSoft = accent.Alpha(0.16)
		p.AccentInk = accent.Mix(ui.Hex("#ffffff"), 0.22)
		p.TextLink = p.AccentInk
	} else {
		p.AccentSoft = accent.Alpha(0.10)
		p.AccentInk = accent
		p.TextLink = accent.Mix(ui.Hex("#000000"), 0.14)
	}
	return p
}

// WithAccent returns a copy of p with its accent tokens recomputed for the named
// Glitched accent (defaulting to Violet #8b7cf6 when name is empty or unknown).
func WithAccent(p Palette, name string) Palette {
	return applyPaletteAccent(p, AccentByName(name))
}

// LightPalette builds Glitched's exact Light sRGB palette with an optional accent override.
func LightPalette(accent ui.Color) Palette {
	canvas := ui.Hex("#ffffff")
	sidebar := ui.Hex("#f6f6f7")
	surface := ui.Hex("#ffffff")
	hover := ui.RGBA(0, 0, 0, 0.04)
	active := ui.RGBA(0, 0, 0, 0.07)
	border := ui.RGBA(0, 0, 0, 0.09)
	text := ui.Hex("#18181b")
	muted := ui.Hex("#64646d")
	faint := ui.Hex("#6f6f78")
	green := ui.Hex("#16a34a")
	red := ui.Hex("#dc2626")
	amber := ui.Hex("#d97706")
	blue := ui.Hex("#2563eb")
	danger := ui.Hex("#f97316")
	dangerDeep := ui.Hex("#dc2626")

	p := Palette{
		Dark: false,

		Canvas: canvas,
		Hover:  hover,
		Active: active,

		Chrome:          sidebar,
		Sidebar:         sidebar,
		Panel:           canvas,
		Surface:         surface,
		SurfaceElevated: surface,
		SurfaceHover:    hover,
		SurfacePressed:  ui.RGBA(0, 0, 0, 0.10),
		SurfaceActive:   active,
		Card:            surface,
		CardHover:       ui.Hex("#f6f6f7"),
		Popover:         surface,
		Section:         ui.RGBA(0, 0, 0, 0.035),

		Border:       border,
		BorderSubtle: border,
		BorderStrong: ui.RGBA(0, 0, 0, 0.15),
		Hairline:     border,
		CardHairline: border,
		CardShadow:   ui.RGBA(0, 0, 0, 0.05),

		Text:            text,
		TextSecondary:   ui.Hex("#4a4a52"),
		TextMuted:       muted,
		TextFaint:       faint,
		TabInactiveText: muted,
		TabHoverText:    text,
		IconMuted:       faint,

		Green:      green,
		Red:        red,
		Amber:      amber,
		Blue:       blue,
		DangerDeep: dangerDeep,

		Success:     green,
		SuccessSoft: green.Alpha(0.12),
		Warning:     amber,
		WarningSoft: amber.Alpha(0.14),
		Danger:      danger,
		DangerSoft:  danger.Alpha(0.14),
		Info:        blue,
		InfoSoft:    blue.Alpha(0.12),
		Complete:    ui.Hex("#8b7cf6"),
		Progress:    amber,

		CodeBg:    ui.Hex("#f6f6f7"),
		DiffAdd:   green,
		DiffAddBg: ui.Hex("#f0fdf4"),
		DiffDel:   red,
		DiffDelBg: ui.Hex("#fef2f2"),

		Inverse:     surface.Mix(text, 0.1),
		InverseText: text,
	}
	return applyPaletteAccent(p, accent)
}

// DarkPalette builds Glitched's exact Dark sRGB palette with an optional accent override.
func DarkPalette(accent ui.Color) Palette {
	canvas := ui.Hex("#0c0c0e")
	sidebar := ui.Hex("#111113")
	surface := ui.Hex("#18181b")
	hover := ui.RGBA(255, 255, 255, 0.05)
	active := ui.RGBA(255, 255, 255, 0.09)
	border := ui.RGBA(255, 255, 255, 0.08)
	text := ui.Hex("#ececf0")
	muted := ui.Hex("#8e8e98")
	faint := ui.Hex("#85858d")
	green := ui.Hex("#4ade80")
	red := ui.Hex("#f87171")
	amber := ui.Hex("#fbbf24")
	blue := ui.Hex("#60a5fa")
	danger := ui.Hex("#f97316")
	dangerDeep := ui.Hex("#dc2626")

	p := Palette{
		Dark: true,

		Canvas: canvas,
		Hover:  hover,
		Active: active,

		Chrome:          sidebar,
		Sidebar:         sidebar,
		Panel:           canvas,
		Surface:         surface,
		SurfaceElevated: ui.Hex("#1f1f24"),
		SurfaceHover:    hover,
		SurfacePressed:  ui.RGBA(255, 255, 255, 0.12),
		SurfaceActive:   active,
		Card:            surface,
		CardHover:       surface.Mix(text, 0.04),
		Popover:         ui.Hex("#1e1e23"),
		Section:         ui.RGBA(255, 255, 255, 0.035),

		Border:       border,
		BorderSubtle: border,
		BorderStrong: ui.RGBA(255, 255, 255, 0.14),
		Hairline:     border,
		CardHairline: border,
		CardShadow:   ui.RGBA(0, 0, 0, 0.36),

		Text:            text,
		TextSecondary:   ui.Hex("#b4b4be"),
		TextMuted:       muted,
		TextFaint:       faint,
		TabInactiveText: muted,
		TabHoverText:    text,
		IconMuted:       faint,

		Green:      green,
		Red:        red,
		Amber:      amber,
		Blue:       blue,
		DangerDeep: dangerDeep,

		Success:     green,
		SuccessSoft: green.Alpha(0.16),
		Warning:     amber,
		WarningSoft: amber.Alpha(0.16),
		Danger:      danger,
		DangerSoft:  danger.Alpha(0.18),
		Info:        blue,
		InfoSoft:    blue.Alpha(0.16),
		Complete:    ui.Hex("#8b7cf6"),
		Progress:    amber,

		CodeBg:    ui.Hex("#111113"),
		DiffAdd:   green,
		DiffAddBg: ui.Hex("#132318"),
		DiffDel:   red,
		DiffDelBg: ui.Hex("#2a1618"),

		Inverse:     surface.Mix(text, 0.1),
		InverseText: text,
	}
	return applyPaletteAccent(p, accent)
}

// ApplyPaletteOverrides applies optional background, surface, and accent color
// overrides onto p, deriving harmonious chrome, sidebar, elevated surface,
// hover, popover, and code block tokens.
func ApplyPaletteOverrides(p Palette, ov Overrides) Palette {
	bgOverride := ov.Background != (ui.Color{}) && ov.Background != p.Canvas
	surfOverride := ov.Surface != (ui.Color{}) && ov.Surface != p.Surface
	if bgOverride {
		p.Canvas = ov.Background
		p.Panel = ov.Background
		var chrome ui.Color
		if surfOverride && ov.Surface != ov.Background {
			chrome = ov.Background.Mix(ov.Surface, 0.40)
		} else {
			chrome = ov.Background.Mix(p.Text, 0.03)
		}
		p.Sidebar = chrome
		p.Chrome = chrome
		p.CodeBg = ov.Background.Mix(p.Text, 0.04)
	} else if surfOverride {
		chrome := p.Canvas.Mix(ov.Surface, 0.40)
		p.Sidebar = chrome
		p.Chrome = chrome
	}
	if surfOverride {
		p.Surface = ov.Surface
		p.Card = ov.Surface
		p.SurfaceElevated = ov.Surface.Mix(p.Text, 0.04)
		p.CardHover = ov.Surface.Mix(p.Text, 0.04)
		p.Popover = ov.Surface.Mix(p.Text, 0.05)
		p.Inverse = ov.Surface.Mix(p.Text, 0.10)
	}
	if ov.Accent != (ui.Color{}) {
		p = applyPaletteAccent(p, ov.Accent)
	}
	return p
}

// Current derives Glitched Nova's Palette from the active ui.Context theme,
// preserving any active background and surface overrides stored on c.Theme().
func Current(c *ui.Context) Palette {
	if c == nil {
		return LightPalette(ui.Color{})
	}
	t := c.Theme()
	if t == nil {
		return LightPalette(ui.Color{})
	}
	var base Palette
	if t.Dark {
		base = DarkPalette(t.Accent)
	} else {
		base = LightPalette(t.Accent)
	}
	var ov Overrides
	if t.Background != (ui.Color{}) && t.Background != base.Canvas {
		ov.Background = t.Background
	}
	if t.Surface != (ui.Color{}) && t.Surface != base.Surface {
		ov.Surface = t.Surface
	}
	if ov.Background != (ui.Color{}) || ov.Surface != (ui.Color{}) {
		return ApplyPaletteOverrides(base, ov)
	}
	return base
}

// ApplyTheme configures MyGo v0.10.0's ui.Theme on c for the requested mode and
// accent, enables themed popover menus, and returns the resulting Palette.
func ApplyTheme(c *ui.Context, dark bool, accent ui.Color) Palette {
	return ApplyThemeWithOverrides(c, dark, Overrides{Accent: accent})
}

// ApplyThemeWithOverrides configures MyGo v0.10.0's ui.Theme on c for the
// requested mode and color overrides (accent, background, surface), enables
// themed popover menus, and returns the resulting Palette.
func ApplyThemeWithOverrides(c *ui.Context, dark bool, ov Overrides) Palette {
	var p Palette
	if dark {
		p = DarkPalette(ov.Accent)
	} else {
		p = LightPalette(ov.Accent)
	}
	p = ApplyPaletteOverrides(p, ov)
	if c == nil {
		return p
	}
	var base ui.Theme
	if existing := c.Theme(); existing != nil {
		base = *existing
	}
	base.Dark = p.Dark
	base.Background = p.Canvas
	base.Surface = p.Surface
	base.SurfaceHover = p.Surface.Mix(p.Text, 0.06)
	base.SurfacePressed = p.Surface.Mix(p.Text, 0.10)
	base.Border = p.Border
	base.Text = p.Text
	base.TextMuted = p.TextMuted
	base.Accent = p.Accent
	base.AccentHover = p.AccentHover
	base.AccentPressed = p.AccentPressed
	base.AccentText = p.AccentText
	base.InactiveAccent = p.TextMuted.Alpha(0.55)
	base.Danger = p.Danger
	base.Warning = p.Warning
	base.Success = p.Success
	base.Selection = p.Selection
	base.Focus = p.FocusRing
	base.FocusRingWidth = 1.5
	base.FocusRingOffset = 1
	base.Inverse = p.Inverse
	base.InverseText = p.InverseText
	base.Scrollbar = p.Text.Alpha(0.18)
	base.ScrollbarWidth = 6
	base.Radius = CardRadius
	base.Spacing = 4
	if base.FontSize <= 0 {
		base.FontSize = 13
	}
	c.SetTheme(&base)
	c.SetMenuPresentation(ui.PopoverMenus)
	return p
}

// ParseHex parses a #RGB, #RRGGBB, or #RRGGBBAA hex string into a ui.Color.
func ParseHex(hex string) (ui.Color, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(hex, "#"))
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 && len(s) != 8 {
		return ui.Color{}, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return ui.Color{}, false
	}
	if len(s) == 6 {
		r := uint8((v >> 16) & 0xff)
		g := uint8((v >> 8) & 0xff)
		b := uint8(v & 0xff)
		return ui.RGB(r, g, b), true
	}
	r := uint8((v >> 24) & 0xff)
	g := uint8((v >> 16) & 0xff)
	b := uint8((v >> 8) & 0xff)
	a := float32(v&0xff) / 255.0
	return ui.RGBA(r, g, b, a), true
}
