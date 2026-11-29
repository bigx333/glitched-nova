// Package theme provides Capy's native macOS light and dark palettes,
// typography and geometry tokens, SF Symbol and loading-spinner helpers,
// reusable pure-Go UI primitives, and procedural completion audio cues.
package theme

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Exact Capy shell & layout geometry constants (DIPs).
const (
	TabStripHeight        float32 = 40
	TrafficLightInset     float32 = 76
	HeaderHeight          float32 = 44
	SidebarDefaultWidth   float32 = 240
	SidebarMinWidth       float32 = 224
	SidebarMaxWidth       float32 = 330
	SidebarSnapCloseWidth float32 = 112
	PanelRadius           float32 = 10
	ControlRadius         float32 = 7
	PillRadius            float32 = 999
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

	// Borders and hairlines.
	Border       ui.Color
	BorderSubtle ui.Color
	BorderStrong ui.Color
	Hairline     ui.Color

	// Typography hierarchy.
	Text          ui.Color
	TextSecondary ui.Color
	TextMuted     ui.Color
	TextFaint     ui.Color

	// Accent and focus colors.
	Accent        ui.Color
	AccentHover   ui.Color
	AccentPressed ui.Color
	AccentSoft    ui.Color
	AccentText    ui.Color
	FocusRing     ui.Color

	// Semantic status colors.
	Success     ui.Color
	SuccessSoft ui.Color
	Warning     ui.Color
	WarningSoft ui.Color
	Danger      ui.Color
	DangerSoft  ui.Color
	Info        ui.Color
	InfoSoft    ui.Color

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

// DefaultLightAccent is Capy's crisp cobalt-indigo accent for Light mode.
var DefaultLightAccent = ui.Hex("#3563EB")

// DefaultDarkAccent is Capy's vibrant periwinkle-indigo accent for Dark mode.
var DefaultDarkAccent = ui.Hex("#5E86FF")

// LightPalette builds Capy's refined macOS Light palette with an optional accent override.
func LightPalette(accent ui.Color) Palette {
	if accent == (ui.Color{}) {
		accent = DefaultLightAccent
	}
	return Palette{
		Dark: false,

		Chrome:          ui.Hex("#F1F2F5"),
		Sidebar:         ui.Hex("#F5F6F8"),
		Panel:           ui.Hex("#FFFFFF"),
		Surface:         ui.Hex("#F7F8FA"),
		SurfaceElevated: ui.Hex("#FFFFFF"),
		SurfaceHover:    ui.Hex("#ECEEF3"),
		SurfacePressed:  ui.Hex("#E2E5EC"),
		SurfaceActive:   ui.Hex("#E8ECF6"),

		Border:       ui.Hex("#E2E4EA"),
		BorderSubtle: ui.Hex("#ECEEF2"),
		BorderStrong: ui.Hex("#CFD4DF"),
		Hairline:     ui.RGBA(17, 24, 39, 0.08),

		Text:          ui.Hex("#14161B"),
		TextSecondary: ui.Hex("#3B404D"),
		TextMuted:     ui.Hex("#687082"),
		TextFaint:     ui.Hex("#939BAD"),

		Accent:        accent,
		AccentHover:   accent.Mix(ui.Hex("#000000"), 0.10),
		AccentPressed: accent.Mix(ui.Hex("#000000"), 0.20),
		AccentSoft:    accent.Alpha(0.11),
		AccentText:    ui.Hex("#FFFFFF"),
		FocusRing:     accent.Alpha(0.65),

		Success:     ui.Hex("#15803D"),
		SuccessSoft: ui.RGBA(22, 163, 74, 0.12),
		Warning:     ui.Hex("#B45309"),
		WarningSoft: ui.RGBA(217, 119, 6, 0.13),
		Danger:      ui.Hex("#DC2626"),
		DangerSoft:  ui.RGBA(220, 38, 38, 0.12),
		Info:        ui.Hex("#0369A1"),
		InfoSoft:    ui.RGBA(2, 132, 199, 0.12),

		CodeBg:    ui.Hex("#F4F5F8"),
		DiffAdd:   ui.Hex("#15803D"),
		DiffAddBg: ui.RGBA(22, 163, 74, 0.12),
		DiffDel:   ui.Hex("#DC2626"),
		DiffDelBg: ui.RGBA(220, 38, 38, 0.11),

		Selection:   accent.Alpha(0.18),
		Inverse:     ui.Hex("#171920"),
		InverseText: ui.Hex("#F8F9FB"),
	}
}

// DarkPalette builds Capy's refined macOS Dark palette with an optional accent override.
func DarkPalette(accent ui.Color) Palette {
	if accent == (ui.Color{}) {
		accent = DefaultDarkAccent
	}
	return Palette{
		Dark: true,

		Chrome:          ui.Hex("#101115"),
		Sidebar:         ui.Hex("#13151A"),
		Panel:           ui.Hex("#181A20"),
		Surface:         ui.Hex("#1F222A"),
		SurfaceElevated: ui.Hex("#252934"),
		SurfaceHover:    ui.Hex("#282C37"),
		SurfacePressed:  ui.Hex("#313644"),
		SurfaceActive:   ui.Hex("#262D42"),

		Border:       ui.Hex("#2A2E3A"),
		BorderSubtle: ui.Hex("#21242E"),
		BorderStrong: ui.Hex("#3B4152"),
		Hairline:     ui.RGBA(255, 255, 255, 0.08),

		Text:          ui.Hex("#EFF1F6"),
		TextSecondary: ui.Hex("#C3C8D4"),
		TextMuted:     ui.Hex("#8890A4"),
		TextFaint:     ui.Hex("#5F667A"),

		Accent:        accent,
		AccentHover:   accent.Mix(ui.Hex("#FFFFFF"), 0.12),
		AccentPressed: accent.Mix(ui.Hex("#000000"), 0.14),
		AccentSoft:    accent.Alpha(0.18),
		AccentText:    ui.Hex("#FFFFFF"),
		FocusRing:     accent.Alpha(0.75),

		Success:     ui.Hex("#4ADE80"),
		SuccessSoft: ui.RGBA(74, 222, 128, 0.16),
		Warning:     ui.Hex("#FBBF24"),
		WarningSoft: ui.RGBA(251, 191, 36, 0.16),
		Danger:      ui.Hex("#F87171"),
		DangerSoft:  ui.RGBA(248, 113, 113, 0.16),
		Info:        ui.Hex("#38BDF8"),
		InfoSoft:    ui.RGBA(56, 189, 248, 0.16),

		CodeBg:    ui.Hex("#14161C"),
		DiffAdd:   ui.Hex("#4ADE80"),
		DiffAddBg: ui.RGBA(74, 222, 128, 0.14),
		DiffDel:   ui.Hex("#F87171"),
		DiffDelBg: ui.RGBA(248, 113, 113, 0.14),

		Selection:   accent.Alpha(0.28),
		Inverse:     ui.Hex("#F1F3F8"),
		InverseText: ui.Hex("#14161B"),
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
	base.FocusRingWidth = 2
	base.FocusRingOffset = 1
	base.Inverse = p.Inverse
	base.InverseText = p.InverseText
	base.Scrollbar = p.TextMuted.Alpha(0.35)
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
