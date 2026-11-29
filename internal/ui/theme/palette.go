// Package theme provides Capy's native macOS light and dark palettes,
// typography and geometry tokens, SF Symbol and loading-spinner helpers,
// reusable pure-Go UI primitives, and procedural completion audio cues.
package theme

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Exact Capy 0.10.0 shell & layout geometry constants (DIPs).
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
	ControlRadius         float32 = 6
	KbdRadius             float32 = 3
	InnerRadius           float32 = 2
	PillRadius            float32 = 999
	HairlineWidth         float32 = 0.5
)

// Palette defines Capy's semantic color tokens for both Light and Dark modes.
type Palette struct {
	Dark bool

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

// DefaultLightAccent is Capy 0.10.0's electric indigo-blue accent for Light mode (--primary).
var DefaultLightAccent = ui.Hex("#3B5DE8")

// DefaultDarkAccent is Capy 0.10.0's electric indigo-blue accent for Dark mode (--primary).
var DefaultDarkAccent = ui.Hex("#456AF6")

// LightPalette builds Capy 0.10.0's exact Light sRGB palette with an optional accent override.
func LightPalette(accent ui.Color) Palette {
	if accent == (ui.Color{}) {
		accent = DefaultLightAccent
	}
	return Palette{
		Dark: false,

		Chrome:          ui.Hex("#F2F2F4"),
		Sidebar:         ui.Hex("#F2F2F4"),
		Panel:           ui.Hex("#FAFAFB"),
		Surface:         ui.Hex("#FFFFFF"),
		SurfaceElevated: ui.Hex("#FFFFFF"),
		SurfaceHover:    ui.RGBA(0, 0, 0, 0.05),
		SurfacePressed:  ui.RGBA(0, 0, 0, 0.08),
		SurfaceActive:   ui.RGBA(0, 0, 0, 0.08),
		Card:            ui.Hex("#FFFFFF"),
		CardHover:       ui.Hex("#F8F7F9"),
		Popover:         ui.Hex("#FFFFFF"),
		Section:         ui.RGBA(0, 0, 0, 0.04),

		Border:       ui.RGBA(0, 0, 0, 0.11),
		BorderSubtle: ui.RGBA(0, 0, 0, 0.08),
		BorderStrong: ui.RGBA(0, 0, 0, 0.15),
		Hairline:     ui.RGBA(0, 0, 0, 0.08),
		CardHairline: ui.RGBA(0, 0, 0, 0.11),
		CardShadow:   ui.RGBA(0, 0, 0, 0.05),

		Text:            ui.Hex("#1E1E20"),
		TextSecondary:   ui.Hex("#666668"),
		TextMuted:       ui.Hex("#848486"),
		TextFaint:       ui.Hex("#9E9EA0"),
		TabInactiveText: ui.Hex("#5A5A5C"),
		TabHoverText:    ui.Hex("#424244"),
		IconMuted:       ui.Hex("#919193"),

		Accent:        accent,
		AccentHover:   accent.Mix(ui.Hex("#000000"), 0.08),
		AccentPressed: accent.Mix(ui.Hex("#000000"), 0.18),
		AccentSoft:    accent.Alpha(0.08),
		AccentInk:     accent,
		AccentText:    ui.Hex("#FFFFFF"),
		FocusRing:     accent.Mix(ui.Hex("#000000"), 0.08),
		TextLink:      accent.Mix(ui.Hex("#000000"), 0.19),

		Success:     ui.Hex("#00A20A"),
		SuccessSoft: ui.RGBA(0, 162, 10, 0.12),
		Warning:     ui.Hex("#A87F09"),
		WarningSoft: ui.RGBA(236, 205, 64, 0.14),
		Danger:      ui.Hex("#C7332F"),
		DangerSoft:  ui.RGBA(199, 51, 47, 0.16),
		Info:        ui.Hex("#0081F1"),
		InfoSoft:    ui.RGBA(0, 129, 241, 0.12),
		Complete:    ui.Hex("#935EDF"),
		Progress:    ui.Hex("#F0BF00"),

		CodeBg:    ui.Hex("#FAFAFB"),
		DiffAdd:   ui.Hex("#338A31"),
		DiffAddBg: ui.Hex("#F3F8F2"),
		DiffDel:   ui.Hex("#B9463F"),
		DiffDelBg: ui.Hex("#FCF4F2"),

		Selection:   accent.Alpha(0.20),
		Inverse:     ui.Hex("#1E1E20"),
		InverseText: ui.Hex("#F2F2F4"),
	}
}

// DarkPalette builds Capy 0.10.0's exact Dark sRGB palette with an optional accent override.
func DarkPalette(accent ui.Color) Palette {
	accentInk := ui.Hex("#7699FB")
	if accent == (ui.Color{}) {
		accent = DefaultDarkAccent
	} else if accent != DefaultDarkAccent {
		accentInk = accent.Mix(ui.Hex("#FFFFFF"), 0.28)
	}
	return Palette{
		Dark: true,

		Chrome:          ui.Hex("#09090A"),
		Sidebar:         ui.Hex("#09090A"),
		Panel:           ui.Hex("#121213"),
		Surface:         ui.Hex("#1A1A1B"),
		SurfaceElevated: ui.Hex("#222223"),
		SurfaceHover:    ui.RGBA(255, 255, 255, 0.08),
		SurfacePressed:  ui.RGBA(255, 255, 255, 0.11),
		SurfaceActive:   ui.RGBA(255, 255, 255, 0.12),
		Card:            ui.Hex("#1A1A1B"),
		CardHover:       ui.Hex("#1F1F20"),
		Popover:         ui.Hex("#222223"),
		Section:         ui.RGBA(255, 255, 255, 0.035),

		Border:       ui.RGBA(255, 255, 255, 0.12),
		BorderSubtle: ui.RGBA(255, 255, 255, 0.08),
		BorderStrong: ui.RGBA(255, 255, 255, 0.16),
		Hairline:     ui.RGBA(255, 255, 255, 0.08),
		CardHairline: ui.RGBA(255, 255, 255, 0.08),
		CardShadow:   ui.RGBA(0, 0, 0, 0.30),

		Text:            ui.Hex("#EBEBEC"),
		TextSecondary:   ui.Hex("#99999A"),
		TextMuted:       ui.Hex("#737374"),
		TextFaint:       ui.Hex("#535355"),
		TabInactiveText: ui.Hex("#949496"),
		TabHoverText:    ui.Hex("#BCBCBD"),
		IconMuted:       ui.Hex("#585859"),

		Accent:        accent,
		AccentHover:   accent.Mix(ui.Hex("#000000"), 0.08),
		AccentPressed: accent.Mix(ui.Hex("#000000"), 0.18),
		AccentSoft:    accent.Alpha(0.20),
		AccentInk:     accentInk,
		AccentText:    ui.Hex("#FFFFFF"),
		FocusRing:     accent,
		TextLink:      accentInk,

		Success:     ui.Hex("#00A20A"),
		SuccessSoft: ui.RGBA(0, 162, 10, 0.18),
		Warning:     ui.Hex("#F1D357"),
		WarningSoft: ui.RGBA(236, 205, 64, 0.14),
		Danger:      ui.Hex("#C7332F"),
		DangerSoft:  ui.RGBA(199, 51, 47, 0.22),
		Info:        ui.Hex("#0081F1"),
		InfoSoft:    ui.RGBA(0, 129, 241, 0.18),
		Complete:    ui.Hex("#935EDF"),
		Progress:    ui.Hex("#EACC56"),

		CodeBg:    ui.Hex("#121213"),
		DiffAdd:   ui.Hex("#60AE5C"),
		DiffAddBg: ui.Hex("#212721"),
		DiffDel:   ui.Hex("#DB6C66"),
		DiffDelBg: ui.Hex("#2B2222"),

		Selection:   accent.Alpha(0.20),
		Inverse:     ui.Hex("#EBEBEC"),
		InverseText: ui.Hex("#09090A"),
	}
}

// Current derives Capy's Palette from the active ui.Context theme.
func Current(c *ui.Context) Palette {
	if c == nil {
		return LightPalette(ui.Color{})
	}
	t := c.Theme()
	if t == nil {
		return LightPalette(ui.Color{})
	}
	if t.Dark {
		return DarkPalette(t.Accent)
	}
	return LightPalette(t.Accent)
}

// ApplyTheme configures MyGo v0.10.0's ui.Theme on c for the requested mode and
// accent, enables themed popover menus, and returns the resulting Capy Palette.
func ApplyTheme(c *ui.Context, dark bool, accent ui.Color) Palette {
	var p Palette
	if dark {
		p = DarkPalette(accent)
	} else {
		p = LightPalette(accent)
	}
	if c == nil {
		return p
	}
	var base ui.Theme
	if existing := c.Theme(); existing != nil {
		base = *existing
	}
	base.Dark = p.Dark
	base.Background = p.Chrome
	base.Surface = p.Surface
	base.SurfaceHover = p.SurfaceHover
	base.SurfacePressed = p.SurfacePressed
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
	base.Scrollbar = p.TextMuted.Alpha(0.32)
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
