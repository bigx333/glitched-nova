package theme

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// AccentOption describes one of Glitched's curated accent swatches.
type AccentOption struct {
	Name  string
	Hex   string
	Color style.Color
}

// DefaultAccentName is Glitched's signature Violet accent.
const DefaultAccentName = "Violet"

// Accents lists Glitched's 5 curated accent colors.
var Accents = []AccentOption{
	{Name: "Violet", Hex: "#8b7cf6", Color: style.Hex("#8b7cf6")},
	{Name: "Blue", Hex: "#3b82f6", Color: style.Hex("#3b82f6")},
	{Name: "Teal", Hex: "#14b8a6", Color: style.Hex("#14b8a6")},
	{Name: "Orange", Hex: "#f97316", Color: style.Hex("#f97316")},
	{Name: "Pink", Hex: "#ec4899", Color: style.Hex("#ec4899")},
}

// DefaultLightAccent is Glitched's signature Violet accent for Light mode.
var DefaultLightAccent = style.Hex("#8b7cf6")

// DefaultDarkAccent is Glitched's signature Violet accent for Dark mode.
var DefaultDarkAccent = style.Hex("#8b7cf6")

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

// DefaultThemePresetID is the canonical built-in default Dark theme preset ID.
const DefaultThemePresetID = "glitched-dark"

// DefaultLightThemePresetID is the canonical built-in default Light theme preset ID.
const DefaultLightThemePresetID = "glitched-light"

// legacyDefaultThemePresetID is the pre-consolidation ID of the default Dark
// preset, still found in saved preferences.
const legacyDefaultThemePresetID = "glitched"

// BuiltInPresets lists Glitched Nova's curated built-in color theme presets.
var BuiltInPresets = []Preset{
	{ID: DefaultThemePresetID, Name: "Glitched Dark", Appearance: "dark", AccentHex: "#8B7CF6", SurfaceHex: "#17171B", BgHex: "#111114", Tagline: "Glitched's default graphite canvas with signature violet accent"},
	{ID: DefaultLightThemePresetID, Name: "Glitched Light", Appearance: "light", AccentHex: "#8B7CF6", SurfaceHex: "#FAFAFB", BgHex: "#FFFFFF", Tagline: "Glitched's crisp daylight canvas with signature violet accent"},
	{ID: "emerald-pine", Name: "Forest Pine", Appearance: "dark", AccentHex: "#10B981", SurfaceHex: "#18221F", BgHex: "#111917", Tagline: "Calm emerald focus for long coding sessions"},
	{ID: "amber-studio", Name: "Ember Studio", Appearance: "dark", AccentHex: "#F59E0B", SurfaceHex: "#24201A", BgHex: "#1B1814", Tagline: "Warm amber contrast with muted graphite"},
	{ID: "rose-quartz", Name: "Rose Quartz", Appearance: "light", AccentHex: "#E11D48", SurfaceHex: "#FFF5F7", BgHex: "#FFFFFF", Tagline: "Vibrant crimson highlight on clean ivory"},
	{ID: "violet-dusk", Name: "Violet Dusk", Appearance: "dark", AccentHex: "#8B5CF6", SurfaceHex: "#211E2D", BgHex: "#171521", Tagline: "Deep amethyst palette inspired by Linear"},
}

// DefaultPresetID returns the default built-in preset ID for dark or light appearance.
func DefaultPresetID(dark bool) string {
	if dark {
		return DefaultThemePresetID
	}
	return DefaultLightThemePresetID
}

// CanonicalPresetID trims id and maps the legacy "glitched" ID
// (case-insensitive) to DefaultThemePresetID. Other IDs pass through.
func CanonicalPresetID(id string) string {
	trimmed := strings.TrimSpace(id)
	if strings.EqualFold(trimmed, legacyDefaultThemePresetID) {
		return DefaultThemePresetID
	}
	return trimmed
}

// FindBuiltInPreset looks up a built-in theme preset by ID (case-insensitive),
// accepting the legacy "glitched" ID.
func FindBuiltInPreset(id string) (Preset, bool) {
	canonical := CanonicalPresetID(id)
	if canonical == "" {
		return Preset{}, false
	}
	for _, p := range BuiltInPresets {
		if strings.EqualFold(p.ID, canonical) {
			return p, true
		}
	}
	return Preset{}, false
}

// Overrides carries optional theme color overrides applied on top of a base
// Light or Dark Palette.
type Overrides struct {
	Accent     style.Color
	Background style.Color
	Surface    style.Color
}

// IsColorDark reports whether col has dark perceived luminance in sRGB space.
func IsColorDark(col style.Color) bool {
	lum := 0.2126*float64(col.R) + 0.7152*float64(col.G) + 0.0722*float64(col.B)
	return lum < 128.0
}

// FormatHex formats a non-zero ui.Color as a lowercase #rrggbb hex string.
func FormatHex(col style.Color) string {
	if col == (style.Color{}) {
		return ""
	}
	return fmt.Sprintf("#%02x%02x%02x", col.R, col.G, col.B)
}

// AccentByName resolves one of Glitched's named accents (case-insensitive,
// accepting optional "accent-" prefix), defaulting to Violet (#8b7cf6).
func AccentByName(name string) style.Color {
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
func AccentNameForColor(col style.Color) string {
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
	Chrome          style.Color // 0: window background, sidebar, tab strip
	Sidebar         style.Color // 0: same as Chrome
	Panel           style.Color // 1: the content panel
	Canvas          style.Color // 1: same as Panel
	Card            style.Color // 2: cards, inputs, the user bubble
	Surface         style.Color // 2: same as Card
	SurfaceElevated style.Color // 3: segmented thumb, raised controls
	CardHover       style.Color // 3: a hovered card
	Popover         style.Color // 4: menus, palette, modals

	// Translucent state fills. They read on any step of the ladder.
	Hover          style.Color // hovered row or ghost control; also the segmented track
	Active         style.Color // selected row, active ghost control
	SurfaceHover   style.Color // same as Hover
	SurfaceActive  style.Color // same as Active
	SurfacePressed style.Color
	Thumb          style.Color // segmented thumb, lifted above the track it sits on
	Section        style.Color // legacy filled group bar; new code uses SectionLabel
	Scrim          style.Color // behind a modal

	// Borders. One token per job; never stack a border and a filled bar.
	Hairline       style.Color // separators inside a surface
	BorderSubtle   style.Color // same as Hairline
	Border         style.Color // surface edges: cards, inputs, secondary buttons
	CardHairline   style.Color // same as Border
	BorderStrong   style.Color // hovered or focused input edge, before the ring
	PanelBorder    style.Color // edge of the content panel
	PanelHighlight style.Color // top inner edge of the panel (dark only)
	PopoverBorder  style.Color // edge of menus, palette and modals

	// Shadows. PopoverSurface, ModalSurface and PanelSurface apply them.
	CardShadow    style.Color
	PanelShadow   style.Color
	ShadowKey     style.Color // tight contact shadow under a floating surface
	ShadowAmbient style.Color // wide soft shadow under a floating surface

	// Text ranks. A row has one Text string; the rest step down.
	Text              style.Color // the one thing a row is about
	TextSecondary     style.Color // body copy and descriptions
	TextMuted         style.Color // meta
	TextFaint         style.Color // timestamps, disabled, placeholders in dense rows
	TabInactiveText   style.Color
	TabHoverText      style.Color
	IconMuted         style.Color
	DisabledButtonInk style.Color // neutral label on Hover, without opacity dimming

	// Accent: the primary action, the selection, live agent activity.
	Accent        style.Color
	AccentHover   style.Color
	AccentPressed style.Color
	AccentSoft    style.Color // tonal fill
	AccentInk     style.Color // accent-colored text that meets AA on a surface
	AccentText    style.Color // text on an accent fill
	AccentGlow    style.Color // soft shadow under a hovered primary button
	FocusRing     style.Color
	TextLink      style.Color

	// Status hues. Solid is for dots, icons and bars; Ink is for text; Soft
	// is the tonal fill behind Ink.
	Success     style.Color
	SuccessInk  style.Color
	SuccessSoft style.Color
	Warning     style.Color
	WarningInk  style.Color
	WarningSoft style.Color
	Danger      style.Color
	DangerInk   style.Color
	DangerSoft  style.Color
	DangerDeep  style.Color // fill of a final destructive confirm
	Info        style.Color
	InfoInk     style.Color
	InfoSoft    style.Color
	Complete    style.Color
	Progress    style.Color

	// Raw hues, kept for charts and existing callers.
	Green style.Color
	Red   style.Color
	Amber style.Color
	Blue  style.Color

	// Code and diff.
	CodeBg      style.Color // one step below the panel
	DiffAdd     style.Color
	DiffAddBg   style.Color
	DiffAddWord style.Color // inline word highlight on an added line
	DiffDel     style.Color
	DiffDelBg   style.Color
	DiffDelWord style.Color

	// Selection and tooltip surfaces.
	Selection   style.Color
	Inverse     style.Color
	InverseText style.Color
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
	Solid, Ink, Soft style.Color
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
func (p Palette) Tint(hue style.Color) ToneColors {
	hue = opaque(hue)
	soft := hue.Alpha(softAlpha)
	return ToneColors{Solid: hue, Ink: ensureContrast(hue, Over(soft, p.inkSurface()), ContrastText), Soft: soft}
}

// ContextSegmentColor returns the color of a context-window category in the
// composer's context breakdown, keyed by protocol.ContextSegment ID, plus
// "free_space" for the unused track.
func (p Palette) ContextSegmentColor(id string) style.Color {
	pick := func(dark, light string) style.Color {
		if p.Dark {
			return style.Hex(dark)
		}
		return style.Hex(light)
	}
	switch id {
	case "system_prompt":
		return p.Blue
	case "tools":
		return pick("#a78bfa", "#7c3aed")
	case "memory":
		return pick("#f472b6", "#db2777")
	case "skills":
		return pick("#2dd4bf", "#0d9488")
	case "tool_calls":
		return pick("#f97316", "#ea580c")
	case "messages":
		if p.Dark {
			return p.Text.Alpha(0.88)
		}
		return p.TextSecondary
	case "free_space":
		if p.Dark {
			return style.Hex("#ffffff").Alpha(0.11)
		}
		return style.Hex("#000000").Alpha(0.09)
	}
	return p.TextFaint
}

// InkOn adjusts ink to meet ContrastText on a fill, including a translucent
// fill drawn over any step of the surface ladder.
func (p Palette) InkOn(ink, fill style.Color) style.Color {
	surface := p.inkSurface()
	if p.Dark && Luminance(p.Popover) > Luminance(surface) {
		surface = p.Popover
	}
	return ensureContrast(ink, Over(fill, surface), ContrastText)
}

// inkSurface sets the shared text ranks on the main surfaces. A popover
// can need the opposite ink in a custom theme, so it resolves its own text.
func (p Palette) inkSurface() style.Color {
	worst := p.Panel
	for _, s := range []style.Color{p.Card, p.Chrome} {
		if (Luminance(s) > Luminance(worst)) == p.Dark {
			worst = s
		}
	}
	return worst
}

// ladder is the five-step surface stack a palette is built from.
type ladder struct {
	chrome, panel, card, elevated, cardHover, popover, code style.Color
}

var (
	darkLadder = ladder{
		chrome:    style.Hex("#0a0a0c"),
		panel:     style.Hex("#111114"),
		card:      style.Hex("#17171b"),
		elevated:  style.Hex("#1d1d22"),
		cardHover: style.Hex("#1d1d22"),
		popover:   style.Hex("#202026"),
		code:      style.Hex("#0c0c0f"),
	}
	lightLadder = ladder{
		chrome:    style.Hex("#f3f3f5"),
		panel:     style.Hex("#ffffff"),
		card:      style.Hex("#fafafb"),
		elevated:  style.Hex("#ffffff"),
		cardHover: style.Hex("#f4f4f6"),
		popover:   style.Hex("#ffffff"),
		code:      style.Hex("#f6f6f8"),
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
func deriveLadder(dark bool, panel, card style.Color) ladder {
	def := defaultLadder(dark)
	if panel == def.panel && card == def.card {
		return def
	}
	white, black := style.Hex("#ffffff"), style.Hex("#000000")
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
func cardFor(dark bool, panel style.Color) style.Color {
	if dark {
		return panel.Mix(style.Hex("#ffffff"), 0.026)
	}
	return panel.Mix(style.Hex("#000000"), 0.02)
}

// newPalette builds every token from a surface ladder and an accent, so the
// built-in themes and custom ones share one derivation.
func newPalette(dark bool, l ladder, accent style.Color) Palette {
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

	var ink style.Color // the pole borders and state fills are tinted with
	if dark {
		ink = style.Hex("#ffffff")
		p.Hover = ink.Alpha(0.05)
		p.Active = ink.Alpha(0.085)
		p.SurfacePressed = ink.Alpha(0.12)
		p.Thumb = ink.Alpha(0.09)
		p.Section = ink.Alpha(0.03)
		p.Scrim = style.RGBA(0, 0, 0, 0.55)

		p.Hairline = ink.Alpha(0.06)
		p.Border = ink.Alpha(0.11)
		p.BorderStrong = ink.Alpha(0.21)
		p.PanelBorder = ink.Alpha(0.095)
		p.PanelHighlight = ink.Alpha(0.06)
		p.PopoverBorder = ink.Alpha(0.10)

		p.CardShadow = style.RGBA(0, 0, 0, 0.30)
		p.PanelShadow = style.Color{}
		p.ShadowKey = style.RGBA(0, 0, 0, 0.35)
		p.ShadowAmbient = style.RGBA(0, 0, 0, 0.55)

		p.Text = style.Hex("#ededf0")
		p.TextSecondary = style.Hex("#adadb8")
		p.TextMuted = style.Hex("#878792")
		p.TextFaint = style.Hex("#6c6c76")

		p.Green = style.Hex("#4ade80")
		p.Red = style.Hex("#f87171")
		p.Amber = style.Hex("#fbbf24")
		p.Blue = style.Hex("#60a5fa")

		p.Inverse = style.Hex("#2b2b33")
		p.InverseText = p.Text
	} else {
		ink = style.Hex("#000000")
		p.Hover = ink.Alpha(0.04)
		p.Active = ink.Alpha(0.07)
		p.SurfacePressed = ink.Alpha(0.10)
		p.Thumb = l.elevated
		p.Section = ink.Alpha(0.03)
		p.Scrim = style.RGBA(0, 0, 0, 0.28)

		p.Hairline = ink.Alpha(0.06)
		p.Border = ink.Alpha(0.11)
		p.BorderStrong = ink.Alpha(0.16)
		p.PanelBorder = ink.Alpha(0.08)
		p.PanelHighlight = style.Color{}
		p.PopoverBorder = ink.Alpha(0.10)

		p.CardShadow = style.RGBA(0, 0, 0, 0.05)
		p.PanelShadow = style.RGBA(0, 0, 0, 0.05)
		p.ShadowKey = style.RGBA(0, 0, 0, 0.06)
		p.ShadowAmbient = style.RGBA(0, 0, 0, 0.14)

		p.Text = style.Hex("#18181b")
		p.TextSecondary = style.Hex("#4b4b55")
		p.TextMuted = style.Hex("#686872")
		p.TextFaint = style.Hex("#878791")

		p.Green = style.Hex("#16a34a")
		p.Red = style.Hex("#dc2626")
		p.Amber = style.Hex("#d97706")
		p.Blue = style.Hex("#2563eb")

		p.Inverse = style.Hex("#232329")
		p.InverseText = style.Hex("#f4f4f6")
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
	// On a mid-tone surface the contrast steps can land on the same gray.
	if ContrastRatio(p.TextSecondary, worst) <= ContrastRatio(p.TextMuted, worst) {
		p.TextSecondary = p.TextMuted.Mix(p.Text, 0.5)
	}
	p.TextFaint = ensureContrast(p.TextFaint, worst, ContrastFaint)
	p.TabInactiveText = p.TextMuted
	p.TabHoverText = p.Text
	p.IconMuted = p.TextMuted
	p.DisabledButtonInk = p.InkOn(p.TextMuted, p.Hover)

	tone := func(hue style.Color) (solid, inkCol, soft style.Color) {
		t := p.Tint(hue)
		return t.Solid, t.Ink, t.Soft
	}
	p.Success, p.SuccessInk, p.SuccessSoft = tone(p.Green)
	p.Warning, p.WarningInk, p.WarningSoft = tone(p.Amber)
	p.Danger, p.DangerInk, p.DangerSoft = tone(p.Red)
	p.Info, p.InfoInk, p.InfoSoft = tone(p.Blue)
	p.DangerDeep = style.Hex("#dc2626")
	p.Complete = style.Hex("#8b7cf6")
	p.Progress = p.Amber

	p.DiffAdd = p.SuccessInk
	p.DiffDel = p.DangerInk
	p.DiffAddBg = p.Panel.Mix(p.Green, 0.09)
	p.DiffDelBg = p.Panel.Mix(p.Red, 0.09)
	p.DiffAddWord = p.Green.Alpha(0.26)
	p.DiffDelWord = p.Red.Alpha(0.26)

	return applyPaletteAccent(p, accent)
}

func applyPaletteAccent(p Palette, accent style.Color) Palette {
	if accent == (style.Color{}) {
		if p.Dark {
			accent = DefaultDarkAccent
		} else {
			accent = DefaultLightAccent
		}
	}
	white, black := style.Hex("#ffffff"), style.Hex("#000000")
	p.Accent = accent
	// The primary controls keep their ink legible through the whole press.
	// In particular the signature violet is too bright for white lettering.
	p.AccentText = white
	if ContrastRatio(white, accent) < ContrastText {
		p.AccentText = ensureContrast(darkLadder.chrome, accent, ContrastText)
	}
	p.AccentHover = ensureContrast(accent.Mix(white, 0.09), p.AccentText, ContrastText)
	p.AccentPressed = ensureContrast(accent.Mix(black, 0.09), p.AccentText, ContrastText)
	p.Active = accent.Alpha(0.13)
	p.SurfaceActive = p.Active
	p.Thumb = Over(accent.Alpha(0.08), p.SurfaceElevated)
	if p.Dark {
		p.Thumb = Over(accent.Alpha(0.14), p.SurfaceElevated)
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
func LightPalette(accent style.Color) Palette {
	return newPalette(false, lightLadder, accent)
}

// DarkPalette builds the built-in dark palette with an optional accent.
func DarkPalette(accent style.Color) Palette {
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
	if ov.Background != (style.Color{}) && ov.Background != p.Panel {
		panel = ov.Background
		card = cardFor(p.Dark, panel)
		rebuilt = true
	}
	if ov.Surface != (style.Color{}) && ov.Surface != card {
		card = ov.Surface
		rebuilt = true
	}
	accent := p.Accent
	if ov.Accent != (style.Color{}) {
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

// PaletteFor returns the Light or Dark palette with ov's accent, and with
// its custom background and surface where they are as dark as that
// appearance: a dark background is no Light canvas.
func PaletteFor(dark bool, ov Overrides) Palette {
	base := LightPalette(ov.Accent)
	if dark {
		base = DarkPalette(ov.Accent)
	}
	if ov.Background != (style.Color{}) && IsColorDark(ov.Background) != dark {
		ov.Background = style.Color{}
	}
	if ov.Surface != (style.Color{}) && IsColorDark(ov.Surface) != dark {
		ov.Surface = style.Color{}
	}
	return ApplyPaletteOverrides(base, ov)
}

// Current returns the palette of the active theme on the current context,
// including a custom background, surface or accent applied with
// ApplyThemeWithOverrides or ApplySystemTheme.
func Current() Palette {
	return PaletteFromContext(ui.Current())
}

// PaletteFromContext resolves the active Palette from c.Theme() without
// calling ui.Current(), so reactive style bindings can evaluate safely. A nil
// context or theme resolves to the default Light palette.
func PaletteFromContext(c *ui.Context) Palette {
	if c == nil {
		return LightPalette(style.Color{})
	}
	t := c.Theme()
	if t == nil {
		return LightPalette(style.Color{})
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
	if t.Background != (style.Color{}) && t.Background != base.Panel {
		ov.Background, ov.Surface = t.Background, t.Surface
	} else if t.Surface != (style.Color{}) && t.Surface != base.Card {
		ov.Surface = t.Surface
	}
	return ApplyPaletteOverrides(base, ov)
}

func buildMyGoTheme(dark bool, ov Overrides, existing *ui.Theme) (ui.Theme, Palette) {
	var p Palette
	if dark {
		p = DarkPalette(ov.Accent)
	} else {
		p = LightPalette(ov.Accent)
	}
	p = ApplyPaletteOverrides(p, ov)
	var base ui.Theme
	if existing != nil {
		base = *existing
	}
	base.Dark = p.Dark
	base.Background = p.Canvas
	base.Surface = p.Surface
	base.SurfaceHover = p.CardHover
	base.SurfacePressed = Over(p.SurfacePressed, p.Card)
	base.Border = p.Border
	base.BorderStrong = p.BorderStrong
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
	return base, p
}

// ApplyTheme configures MyGo 1.0's ui.Theme on the current context for the
// requested mode and accent, enables themed popover menus, and returns the
// resulting Palette.
func ApplyTheme(dark bool, accent style.Color) Palette {
	return ApplyThemeWithOverrides(dark, Overrides{Accent: accent})
}

// ApplyThemeWithOverrides configures MyGo 1.0's ui.Theme on the current context
// for the requested mode and color overrides (accent, background, surface),
// enables themed popover menus, and returns the resulting Palette.
func ApplyThemeWithOverrides(dark bool, ov Overrides) Palette {
	c := ui.Current()
	var existing *ui.Theme
	if c != nil {
		existing = ui.Untrack(c.Theme)
	}
	base, p := buildMyGoTheme(dark, ov, existing)
	if c == nil {
		return p
	}
	c.SetTheme(&base)
	c.SetMenuPresentation(ui.PopoverMenus)
	return p
}

// ApplySystemTheme configures the current context to follow the system light/dark
// appearance using Glitched's light and dark palettes with ov applied, and
// returns the palette for the current appearance.
func ApplySystemTheme(ov Overrides) Palette {
	c := ui.Current()
	var existing *ui.Theme
	if c != nil {
		existing = ui.Untrack(c.Theme)
	}
	lightT, lightP := buildMyGoTheme(false, ov, existing)
	darkT, darkP := buildMyGoTheme(true, ov, existing)
	if c == nil {
		return lightP
	}
	// SetThemes picks the theme for the system's appearance, which may
	// differ from the explicit mode set before it.
	c.SetThemes(&lightT, &darkT)
	c.SetMenuPresentation(ui.PopoverMenus)
	if ui.Untrack(c.Theme).Dark {
		return darkP
	}
	return lightP
}

// ParseHex parses a #RGB, #RRGGBB, or #RRGGBBAA hex string into a ui.Color.
func ParseHex(hex string) (style.Color, bool) {
	s := strings.TrimSpace(strings.TrimPrefix(hex, "#"))
	if len(s) == 3 {
		s = string([]byte{s[0], s[0], s[1], s[1], s[2], s[2]})
	}
	if len(s) != 6 && len(s) != 8 {
		return style.Color{}, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return style.Color{}, false
	}
	if len(s) == 6 {
		r := uint8((v >> 16) & 0xff)
		g := uint8((v >> 8) & 0xff)
		b := uint8(v & 0xff)
		return style.RGB(r, g, b), true
	}
	r := uint8((v >> 24) & 0xff)
	g := uint8((v >> 16) & 0xff)
	b := uint8((v >> 8) & 0xff)
	a := float32(v&0xff) / 255.0
	return style.RGBA(r, g, b, a), true
}
