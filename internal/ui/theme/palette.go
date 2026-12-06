package theme

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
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

// DefaultThemePresetID is the canonical built-in default theme preset ID.
const DefaultThemePresetID = "glitched"

// BuiltInPresets lists Glitched Nova's curated built-in color theme presets.
var BuiltInPresets = []Preset{
	{ID: DefaultThemePresetID, Name: "Glitched", Appearance: "dark", AccentHex: "#8B7CF6", SurfaceHex: "#17171B", BgHex: "#111114", Tagline: "Pure obsidian dark with Glitched violet accent"},
	{ID: "glitched-dark", Name: "Glitched Dark", Appearance: "dark", AccentHex: "#8b7cf6", SurfaceHex: "#17171b", BgHex: "#111114", Tagline: "Glitched's default graphite canvas with signature violet accent"},
	{ID: "glitched-light", Name: "Glitched Light", Appearance: "light", AccentHex: "#8b7cf6", SurfaceHex: "#fafafb", BgHex: "#ffffff", Tagline: "Glitched's crisp daylight canvas with signature violet accent"},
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

// Palette is the set of semantic color tokens every view draws from. Views
// take it from Current and never hard-code a hex.
type Palette struct {
	Dark bool

	// Surface ladder, lowest to highest. Each step sits above the one before.
	Chrome          ui.Color // 0: window background, sidebar, tab strip
	Sidebar         ui.Color // 0: same as Chrome
	Panel           ui.Color // 1: the content panel
	Canvas          ui.Color // 1: same as Panel
	Card            ui.Color // 2: cards, inputs, the user bubble
	Surface         ui.Color // 2: same as Card
	SurfaceElevated ui.Color // 3: segmented thumb, raised controls
	CardHover       ui.Color // 3: a hovered card
	Popover         ui.Color // 4: menus, palette, modals

	// Translucent state fills. They read on any step of the ladder.
	Hover          ui.Color // hovered row or ghost control; also the segmented track
	Active         ui.Color // selected row, active ghost control
	SurfaceHover   ui.Color // same as Hover
	SurfaceActive  ui.Color // same as Active
	SurfacePressed ui.Color
	Thumb          ui.Color // segmented thumb, lifted above the track it sits on
	Section        ui.Color // legacy filled group bar; new code uses SectionLabel
	Scrim          ui.Color // behind a modal

	// Borders. One token per job; never stack a border and a filled bar.
	Hairline       ui.Color // separators inside a surface
	BorderSubtle   ui.Color // same as Hairline
	Border         ui.Color // surface edges: cards, inputs, secondary buttons
	CardHairline   ui.Color // same as Border
	BorderStrong   ui.Color // hovered or focused input edge, before the ring
	PanelBorder    ui.Color // edge of the content panel
	PanelHighlight ui.Color // top inner edge of the panel (dark only)
	PopoverBorder  ui.Color // edge of menus, palette and modals

	// Shadows. PopoverSurface, ModalSurface and PanelSurface apply them.
	CardShadow    ui.Color
	PanelShadow   ui.Color
	ShadowKey     ui.Color // tight contact shadow under a floating surface
	ShadowAmbient ui.Color // wide soft shadow under a floating surface

	// Text ranks. A row has one Text string; the rest step down.
	Text            ui.Color // the one thing a row is about
	TextSecondary   ui.Color // body copy and descriptions
	TextMuted       ui.Color // meta
	TextFaint       ui.Color // timestamps, disabled, placeholders in dense rows
	TabInactiveText ui.Color
	TabHoverText    ui.Color
	IconMuted       ui.Color

	// Accent: the primary action, the selection, live agent activity.
	Accent        ui.Color
	AccentHover   ui.Color
	AccentPressed ui.Color
	AccentSoft    ui.Color // tonal fill
	AccentInk     ui.Color // accent-colored text that meets AA on a surface
	AccentText    ui.Color // text on an accent fill
	AccentGlow    ui.Color // soft shadow under a hovered primary button
	FocusRing     ui.Color
	TextLink      ui.Color

	// Status hues. Solid is for dots, icons and bars; Ink is for text; Soft
	// is the tonal fill behind Ink.
	Success     ui.Color
	SuccessInk  ui.Color
	SuccessSoft ui.Color
	Warning     ui.Color
	WarningInk  ui.Color
	WarningSoft ui.Color
	Danger      ui.Color
	DangerInk   ui.Color
	DangerSoft  ui.Color
	DangerDeep  ui.Color // fill of a final destructive confirm
	Info        ui.Color
	InfoInk     ui.Color
	InfoSoft    ui.Color
	Complete    ui.Color
	Progress    ui.Color

	// Raw hues, kept for charts and existing callers.
	Green ui.Color
	Red   ui.Color
	Amber ui.Color
	Blue  ui.Color

	// Code and diff.
	CodeBg      ui.Color // one step below the panel
	DiffAdd     ui.Color
	DiffAddBg   ui.Color
	DiffAddWord ui.Color // inline word highlight on an added line
	DiffDel     ui.Color
	DiffDelBg   ui.Color
	DiffDelWord ui.Color

	// Selection and tooltip surfaces.
	Selection   ui.Color
	Inverse     ui.Color
	InverseText ui.Color
}

// Tone is the closed set of meanings a chip, dot or banner can carry.
type Tone uint8

const (
	ToneNeutral Tone = iota
	ToneAccent
	ToneSuccess
	ToneWarning
	ToneDanger
	ToneInfo
)

// ToneColors are the three colors of one tone: Solid for dots, icons and
// bars, Ink for text, Soft for the tonal fill behind Ink.
type ToneColors struct {
	Solid, Ink, Soft ui.Color
}

// softAlpha is the strength of every tonal fill.
const softAlpha = 0.12

// Tone returns the colors of t in this palette.
func (p Palette) Tone(t Tone) ToneColors {
	switch t {
	case ToneAccent:
		return ToneColors{p.Accent, p.AccentInk, p.AccentSoft}
	case ToneSuccess:
		return ToneColors{p.Success, p.SuccessInk, p.SuccessSoft}
	case ToneWarning:
		return ToneColors{p.Warning, p.WarningInk, p.WarningSoft}
	case ToneDanger:
		return ToneColors{p.Danger, p.DangerInk, p.DangerSoft}
	case ToneInfo:
		return ToneColors{p.Info, p.InfoInk, p.InfoSoft}
	}
	return ToneColors{p.TextMuted, p.TextSecondary, p.Hover}
}

// Tint returns tone colors for an arbitrary hue, as a user-chosen label
// color: the hue as Solid, a 12% fill, and an ink that meets AA on it.
func (p Palette) Tint(hue ui.Color) ToneColors {
	hue = opaque(hue)
	soft := hue.Alpha(softAlpha)
	return ToneColors{Solid: hue, Ink: ensureContrast(hue, Over(soft, p.inkSurface()), ContrastText), Soft: soft}
}

// inkSurface is the surface on which text contrast is hardest to reach: the
// lightest of the ladder in dark mode, the darkest in light mode.
func (p Palette) inkSurface() ui.Color {
	worst := p.Panel
	for _, s := range []ui.Color{p.Card, p.Chrome} {
		if (Luminance(s) > Luminance(worst)) == p.Dark {
			worst = s
		}
	}
	return worst
}

// ladder is the five-step surface stack a palette is built from.
type ladder struct {
	chrome, panel, card, elevated, cardHover, popover, code ui.Color
}

var (
	darkLadder = ladder{
		chrome:    ui.Hex("#0a0a0c"),
		panel:     ui.Hex("#111114"),
		card:      ui.Hex("#17171b"),
		elevated:  ui.Hex("#1d1d22"),
		cardHover: ui.Hex("#1d1d22"),
		popover:   ui.Hex("#202026"),
		code:      ui.Hex("#0c0c0f"),
	}
	lightLadder = ladder{
		chrome:    ui.Hex("#f3f3f5"),
		panel:     ui.Hex("#ffffff"),
		card:      ui.Hex("#fafafb"),
		elevated:  ui.Hex("#ffffff"),
		cardHover: ui.Hex("#f4f4f6"),
		popover:   ui.Hex("#ffffff"),
		code:      ui.Hex("#f6f6f8"),
	}
)

func defaultLadder(dark bool) ladder {
	if dark {
		return darkLadder
	}
	return lightLadder
}

// deriveLadder builds the whole stack from a custom panel and card color,
// keeping the built-in proportions: chrome below the panel, elevated and
// popover above the card.
func deriveLadder(dark bool, panel, card ui.Color) ladder {
	def := defaultLadder(dark)
	if panel == def.panel && card == def.card {
		return def
	}
	white, black := ui.Hex("#ffffff"), ui.Hex("#000000")
	if dark {
		return ladder{
			chrome:    panel.Mix(black, 0.40),
			panel:     panel,
			card:      card,
			elevated:  card.Mix(white, 0.03),
			cardHover: card.Mix(white, 0.03),
			popover:   card.Mix(white, 0.045),
			code:      panel.Mix(black, 0.28),
		}
	}
	top := panel
	if Luminance(card) > Luminance(panel) {
		top = card
	}
	return ladder{
		chrome:    panel.Mix(card, 0.5).Mix(black, 0.045),
		panel:     panel,
		card:      card,
		elevated:  top,
		cardHover: card.Mix(black, 0.025),
		popover:   top,
		code:      panel.Mix(black, 0.035),
	}
}

// cardFor derives a card color for a custom panel when a theme sets only its
// background.
func cardFor(dark bool, panel ui.Color) ui.Color {
	if dark {
		return panel.Mix(ui.Hex("#ffffff"), 0.026)
	}
	return panel.Mix(ui.Hex("#000000"), 0.02)
}

// newPalette builds every token from a surface ladder and an accent, so the
// built-in themes and custom ones share one derivation.
func newPalette(dark bool, l ladder, accent ui.Color) Palette {
	p := Palette{
		Dark: dark,

		Chrome:          l.chrome,
		Sidebar:         l.chrome,
		Panel:           l.panel,
		Canvas:          l.panel,
		Card:            l.card,
		Surface:         l.card,
		SurfaceElevated: l.elevated,
		CardHover:       l.cardHover,
		Popover:         l.popover,
		CodeBg:          l.code,
	}

	var ink ui.Color // the pole borders and state fills are tinted with
	if dark {
		ink = ui.Hex("#ffffff")
		p.Hover = ink.Alpha(0.05)
		p.Active = ink.Alpha(0.085)
		p.SurfacePressed = ink.Alpha(0.12)
		p.Thumb = ink.Alpha(0.09)
		p.Section = ink.Alpha(0.03)
		p.Scrim = ui.RGBA(0, 0, 0, 0.55)

		p.Hairline = ink.Alpha(0.06)
		p.Border = ink.Alpha(0.09)
		p.BorderStrong = ink.Alpha(0.15)
		p.PanelBorder = ink.Alpha(0.07)
		p.PanelHighlight = ink.Alpha(0.09)
		p.PopoverBorder = ink.Alpha(0.10)

		p.CardShadow = ui.RGBA(0, 0, 0, 0.30)
		p.PanelShadow = ui.Color{}
		p.ShadowKey = ui.RGBA(0, 0, 0, 0.35)
		p.ShadowAmbient = ui.RGBA(0, 0, 0, 0.55)

		p.Text = ui.Hex("#ededf0")
		p.TextSecondary = ui.Hex("#adadb8")
		p.TextMuted = ui.Hex("#878792")
		p.TextFaint = ui.Hex("#6c6c76")

		p.Green = ui.Hex("#4ade80")
		p.Red = ui.Hex("#f87171")
		p.Amber = ui.Hex("#fbbf24")
		p.Blue = ui.Hex("#60a5fa")

		p.Inverse = ui.Hex("#2b2b33")
		p.InverseText = p.Text
	} else {
		ink = ui.Hex("#000000")
		p.Hover = ink.Alpha(0.04)
		p.Active = ink.Alpha(0.07)
		p.SurfacePressed = ink.Alpha(0.10)
		p.Thumb = l.elevated
		p.Section = ink.Alpha(0.03)
		p.Scrim = ui.RGBA(0, 0, 0, 0.28)

		p.Hairline = ink.Alpha(0.06)
		p.Border = ink.Alpha(0.09)
		p.BorderStrong = ink.Alpha(0.16)
		p.PanelBorder = ink.Alpha(0.08)
		p.PanelHighlight = ui.Color{}
		p.PopoverBorder = ink.Alpha(0.10)

		p.CardShadow = ui.RGBA(0, 0, 0, 0.05)
		p.PanelShadow = ui.RGBA(0, 0, 0, 0.05)
		p.ShadowKey = ui.RGBA(0, 0, 0, 0.06)
		p.ShadowAmbient = ui.RGBA(0, 0, 0, 0.14)

		p.Text = ui.Hex("#18181b")
		p.TextSecondary = ui.Hex("#4b4b55")
		p.TextMuted = ui.Hex("#686872")
		p.TextFaint = ui.Hex("#878791")

		p.Green = ui.Hex("#16a34a")
		p.Red = ui.Hex("#dc2626")
		p.Amber = ui.Hex("#d97706")
		p.Blue = ui.Hex("#2563eb")

		p.Inverse = ui.Hex("#232329")
		p.InverseText = ui.Hex("#f4f4f6")
	}
	p.SurfaceHover = p.Hover
	p.SurfaceActive = p.Active
	p.BorderSubtle = p.Hairline
	p.CardHairline = p.Border

	// A custom surface can be lighter (dark) or darker (light) than the
	// built-in one, so the ranks are lifted until they hold on it.
	worst := p.inkSurface()
	p.Text = ensureContrast(p.Text, worst, 7)
	p.TextSecondary = ensureContrast(p.TextSecondary, worst, ContrastText)
	p.TextMuted = ensureContrast(p.TextMuted, worst, ContrastText)
	p.TextFaint = ensureContrast(p.TextFaint, worst, ContrastFaint)
	p.TabInactiveText = p.TextMuted
	p.TabHoverText = p.Text
	p.IconMuted = p.TextMuted

	tone := func(hue ui.Color) (solid, inkCol, soft ui.Color) {
		t := p.Tint(hue)
		return t.Solid, t.Ink, t.Soft
	}
	p.Success, p.SuccessInk, p.SuccessSoft = tone(p.Green)
	p.Warning, p.WarningInk, p.WarningSoft = tone(p.Amber)
	p.Danger, p.DangerInk, p.DangerSoft = tone(p.Red)
	p.Info, p.InfoInk, p.InfoSoft = tone(p.Blue)
	p.DangerDeep = ui.Hex("#dc2626")
	p.Complete = ui.Hex("#8b7cf6")
	p.Progress = p.Amber

	p.DiffAdd = p.SuccessInk
	p.DiffDel = p.DangerInk
	p.DiffAddBg = p.Panel.Mix(p.Green, 0.09)
	p.DiffDelBg = p.Panel.Mix(p.Red, 0.09)
	p.DiffAddWord = p.Green.Alpha(0.26)
	p.DiffDelWord = p.Red.Alpha(0.26)

	return applyPaletteAccent(p, accent)
}

func applyPaletteAccent(p Palette, accent ui.Color) Palette {
	if accent == (ui.Color{}) {
		if p.Dark {
			accent = DefaultDarkAccent
		} else {
			accent = DefaultLightAccent
		}
	}
	white, black := ui.Hex("#ffffff"), ui.Hex("#000000")
	p.Accent = accent
	p.AccentHover = accent.Mix(white, 0.10)
	p.AccentPressed = accent.Mix(black, 0.12)
	p.AccentText = white
	if ContrastRatio(white, accent) < 2 {
		p.AccentText = ui.Hex("#111114")
	}
	p.AccentGlow = accent.Alpha(0.30)
	p.Selection = accent.Alpha(0.35)
	p.FocusRing = accent.Alpha(0.7)
	t := p.Tint(accent)
	p.AccentSoft = t.Soft
	p.AccentInk = t.Ink
	p.TextLink = t.Ink
	return p
}

// WithAccent returns a copy of p with its accent tokens recomputed for the named
// Glitched accent (defaulting to Violet #8b7cf6 when name is empty or unknown).
func WithAccent(p Palette, name string) Palette {
	return applyPaletteAccent(p, AccentByName(name))
}

// LightPalette builds the built-in light palette with an optional accent.
func LightPalette(accent ui.Color) Palette {
	return newPalette(false, lightLadder, accent)
}

// DarkPalette builds the built-in dark palette with an optional accent.
func DarkPalette(accent ui.Color) Palette {
	return newPalette(true, darkLadder, accent)
}

// ApplyPaletteOverrides rebuilds p around a custom background, surface or
// accent. The background becomes the panel and the surface becomes the card;
// chrome, elevated, popover, code, text ranks and tone inks are derived from
// them, so a custom theme keeps the same depth order and contrast as the
// built-in ones. Applying the same overrides twice changes nothing.
func ApplyPaletteOverrides(p Palette, ov Overrides) Palette {
	panel, card := p.Panel, p.Card
	rebuilt := false
	if ov.Background != (ui.Color{}) && ov.Background != p.Panel {
		panel = ov.Background
		card = cardFor(p.Dark, panel)
		rebuilt = true
	}
	if ov.Surface != (ui.Color{}) && ov.Surface != card {
		card = ov.Surface
		rebuilt = true
	}
	accent := p.Accent
	if ov.Accent != (ui.Color{}) {
		accent = ov.Accent
	}
	if rebuilt {
		return newPalette(p.Dark, deriveLadder(p.Dark, panel, card), accent)
	}
	if accent != p.Accent {
		return applyPaletteAccent(p, accent)
	}
	return p
}

// Current returns the palette of the active theme on c, including a custom
// background, surface or accent applied with ApplyThemeWithOverrides.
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
	// The theme carries the panel as Background and the card as Surface, so
	// the two are enough to rebuild a custom ladder.
	var ov Overrides
	if t.Background != (ui.Color{}) && t.Background != base.Panel {
		ov.Background, ov.Surface = t.Background, t.Surface
	} else if t.Surface != (ui.Color{}) && t.Surface != base.Card {
		ov.Surface = t.Surface
	}
	return ApplyPaletteOverrides(base, ov)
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
	base.SurfaceHover = p.CardHover
	base.SurfacePressed = Over(p.SurfacePressed, p.Card)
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
	base.Scrollbar = p.Text.Alpha(0.16)
	base.ScrollbarWidth = 6
	base.Radius = ControlRadius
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
