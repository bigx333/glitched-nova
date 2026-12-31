package theme

import (
	_ "embed"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

//go:embed fonts/SpaceGrotesk-Medium.ttf
var spaceGrotesk []byte

// A failed registration leaves text on the system face, including on
// platforms where the system shaper cannot load application fonts.
var displayAvailable = ui.RegisterFont(spaceGrotesk, "Space Grotesk") == nil

// DisplayFace is shared by the desktop and phone title scales.
func DisplayFace() style.Attr {
	if displayAvailable {
		return style.Font("Space Grotesk")
	}
	return style.Attr{}
}

// Shell and layout geometry (DIPs).

const (
	TabStripHeight        float32 = 40
	TrafficLightInset     float32 = 76
	HeaderHeight          float32 = 44
	PageBarHeight         float32 = 48
	SidebarDefaultWidth   float32 = 264
	SidebarMinWidth       float32 = 224
	SidebarMaxWidth       float32 = 330
	SidebarSnapCloseWidth float32 = 112
	ReadingWidth          float32 = 760
)

// Radii. Views use these, never a literal.
const (
	KbdRadius        float32 = 4
	ControlRadius    float32 = 7
	RowRadius        float32 = 8
	CardRadius       float32 = 10
	PanelRadius      float32 = 12
	ModalRadius      float32 = 14
	PillRadius       float32 = 999
	InnerRadius      float32 = 2
	SidebarRowRadius float32 = RowRadius
)

// HairlineWidth is the width of every separator and surface edge. The border
// tokens carry the weight through alpha, so the line stays one DIP.
const HairlineWidth float32 = 1

// Spacing steps. Paddings and gaps come from this set.
const (
	Space2  float32 = 2
	Space4  float32 = 4
	Space6  float32 = 6
	Space8  float32 = 8
	Space12 float32 = 12
	Space16 float32 = 16
	Space20 float32 = 20
	Space24 float32 = 24
	Space32 float32 = 32
)

// Row heights and icon sizes.
const (
	RowHeight        float32 = 32 // single-line list row
	RowHeightTwoLine float32 = 44
	RowHeightPage    float32 = 40 // rows on full pages
	RowHeightTree    float32 = 26

	IconControl float32 = 14 // inside buttons, chips, fields
	IconRow     float32 = 16 // rows and navigation
	IconEmpty   float32 = 20 // empty states
)

// Size is the closed set of control heights.
type Size uint8

const (
	SizeDefault Size = iota // 28
	SizeCompact             // 24
	SizeLarge               // 32
)

// Height returns the control height of s in DIPs.
func (s Size) Height() float32 { return sizeTable[s].height }

type sizeSpec struct {
	height float32
	padX   float32
	gap    float32
	icon   float32
	text   TextStyle
}

var sizeTable = [...]sizeSpec{
	SizeDefault: {height: 28, padX: 10, gap: 6, icon: IconControl, text: BodyStrong},
	SizeCompact: {height: 24, padX: 8, gap: 5, icon: 12, text: SmallStrong},
	SizeLarge:   {height: 32, padX: 14, gap: 7, icon: IconControl, text: BodyStrong},
}

// TextStyle is the closed type scale. Views pick a token and never pass a
// literal size or weight.
//
// The system font draws only its named faces: MyGo renders 550 as semibold
// and 650 as bold. The strong styles are therefore medium (500), which keeps
// 600 for Title, Heading and Display alone.
type TextStyle uint8

const (
	Body        TextStyle = iota // 13 / 400: running text and descriptions
	BodyStrong                   // 13 / 500: row titles, button labels
	Small                        // 12 / 400: meta lines, secondary rows
	SmallStrong                  // 12 / 500: chips, tab labels, compact buttons
	Caption                      // 11 / 500 / +0.3: section labels, column headers, keycaps
	Title                        // 15 / 600 / -0.1: card, empty-state and thread titles
	Heading                      // 20 / 600 / -0.5: page, settings and modal titles
	Display                      // 36 / 600 / -1.5: Home hero only
	Mono                         // 12.5 / 400 monospace: code, paths, branches, commands
	Prose                        // 14 / 400 / line height 1.55: chat message prose
	Readout                      // 11 / 500 mono: short IDs, state, times, counts
)

// TypeSpec is one row of the type scale.
type TypeSpec struct {
	Size       float32
	Weight     int
	Tracking   float32
	LineHeight float32 // multiple of the font size; 0 keeps the toolkit default
	Mono       bool
}

var typeScale = [...]TypeSpec{
	Body:        {Size: 13, Weight: 400},
	BodyStrong:  {Size: 13, Weight: 500},
	Small:       {Size: 12, Weight: 400},
	SmallStrong: {Size: 12, Weight: 500},
	Caption:     {Size: 11, Weight: 500, Tracking: 0.3},
	Title:       {Size: 15, Weight: 600, Tracking: -0.1},
	Heading:     {Size: 20, Weight: 600, Tracking: -0.5},
	Display:     {Size: 36, Weight: 600, Tracking: -1.5},
	Mono:        {Size: 12.5, Weight: 400, Mono: true},
	Prose:       {Size: 14, Weight: 400, LineHeight: 1.55},
	Readout:     {Size: 11, Weight: 500, Mono: true, Tracking: -0.15},
}

// Spec returns the size, weight and tracking of s.
func (s TextStyle) Spec() TypeSpec { return typeScale[s] }

// StyleAttr returns the style attributes for s.
func (s TextStyle) StyleAttr() style.Attr {
	t := typeScale[s]
	attrs := make([]style.Attr, 0, 5)
	attrs = append(attrs,
		style.FontSize(t.Size),
		style.FontWeight(style.Weight(t.Weight)),
		style.LetterSpacing(t.Tracking),
	)
	if t.LineHeight > 0 {
		attrs = append(attrs, style.LineHeight(t.LineHeight))
	}
	if s == Display || s == Heading || s == Title {
		attrs = append(attrs, DisplayFace())
	}
	if t.Mono {
		attrs = append(attrs, style.Font("monospace"))
	}
	return style.Of(attrs...)
}

// Apply sets the size, weight, tracking and family of s on el, which is a
// text element or a container whose texts inherit them.
func (s TextStyle) Apply(el ui.Element) ui.Element {
	return el.Style(s.StyleAttr())
}

// Label builds a text in style s and color col. A zero col takes the rank
// the style reads at by default: Text for strong styles and titles,
// TextSecondary for running text, TextMuted for small and caption text.
func Label[C ColorOrRole](s TextStyle, text string, col C) ui.Element {
	ink, color := Follow(col)
	if ink == nil && color == (style.Color{}) {
		ink = func() style.Color { return s.defaultColor(Current()) }
	}
	colorAttr := style.TextColor(color)
	if ink != nil {
		colorAttr = style.TextColor(ink)
	}
	return ui.Text(text).Style(s.StyleAttr(), colorAttr)
}

func (s TextStyle) defaultColor(p Palette) style.Color {
	switch s {
	case Body, Prose:
		return p.TextSecondary
	case Small, SmallStrong, Caption, Mono, Readout:
		return p.TextMuted
	}
	return p.Text
}

// Tabular gives el digits of one width, for numbers that line up in a column
// or change in place.
func Tabular(el ui.Element) ui.Element { return el.Style(style.FontFeatures("tnum")) }
