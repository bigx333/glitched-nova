package theme

import (
	"strconv"

	"github.com/egoist/mygo/ui"
)

// ChipKind is the closed set of chip looks.
type ChipKind uint8

const (
	// ChipTonal is a 12% tint fill with tint ink. Status.
	ChipTonal ChipKind = iota
	// ChipNeutral is a hover-fill background with secondary text. Counts
	// and plain properties.
	ChipNeutral
	// ChipDot is a 6px colored dot with neutral text. Labels and tags.
	ChipDot
)

// ChipSpec describes a chip. Hue, when set, replaces Tone with an arbitrary
// color, such as a user-chosen label color.
type ChipSpec struct {
	Kind  ChipKind
	Tone  Tone
	Hue   ui.Color
	Icon  string // SF Symbol name; not drawn on a dot chip
	Label string
}

const (
	chipHeight float32 = 20
	dotSize    float32 = 6
)

// Chip builds a chip from spec.
func Chip(c *ui.Context, spec ChipSpec) ui.Element {
	p := Current(c)
	tone := p.Tone(spec.Tone)
	if spec.Hue != (ui.Color{}) {
		tone = p.Tint(spec.Hue)
	}
	switch spec.Kind {
	case ChipNeutral:
		return chip(c, spec.Icon, spec.Label, p.TextSecondary, p.Hover, ui.Color{})
	case ChipDot:
		return chip(c, "", spec.Label, p.TextSecondary, ui.Color{}, tone.Solid)
	}
	return chip(c, spec.Icon, spec.Label, tone.Ink, tone.Soft, ui.Color{})
}

// TonalChip builds a status chip in tone.
func TonalChip(c *ui.Context, tone Tone, label string) ui.Element {
	return Chip(c, ChipSpec{Kind: ChipTonal, Tone: tone, Label: label})
}

// NeutralChip builds a quiet chip for a count or a plain property.
func NeutralChip(c *ui.Context, label string) ui.Element {
	return Chip(c, ChipSpec{Kind: ChipNeutral, Label: label})
}

// DotChip builds a label or tag: a dot in hue and neutral text.
func DotChip(c *ui.Context, hue ui.Color, label string) ui.Element {
	return Chip(c, ChipSpec{Kind: ChipDot, Hue: hue, Label: label})
}

// CountChip builds a neutral chip showing n in tabular figures.
func CountChip(c *ui.Context, n int) ui.Element {
	return NeutralChip(c, strconv.Itoa(n))
}

// Dot builds a 6px status dot.
func Dot(c *ui.Context, col ui.Color) ui.Element {
	return ui.Box(c).Size(dotSize, dotSize).Radius(dotSize / 2).Background(col).Shrink(0)
}

// chip is the one chip layout. A zero fill draws no background and takes no
// side padding; a non-zero dot draws a leading dot.
func chip(c *ui.Context, icon, label string, ink, fill, dot ui.Color) ui.Element {
	row := ui.Row(c).
		AlignItems(ui.Center).
		Justify(ui.Center).
		Gap(5).
		Height(chipHeight).
		MinWidth(chipHeight).
		Radius(PillRadius).
		Shrink(0)
	if fill.A > 0 {
		row.Background(fill).Padding(0, Space8)
	}
	return row.Children(func() {
		if dot.A > 0 {
			Dot(c, dot)
		}
		if icon != "" {
			Icon(c, icon, 12, ink)
		}
		if label != "" {
			Tabular(SmallStrong.Apply(ui.Text(c, label))).TextColor(ink).SingleLine()
		}
	})
}

// isSurface reports whether col is one of the palette's own surface or state
// fills, which a legacy caller passes to ask for a neutral chip.
func (p Palette) isSurface(col ui.Color) bool {
	for _, s := range []ui.Color{
		p.Chrome, p.Panel, p.Card, p.SurfaceElevated, p.CardHover, p.Popover, p.CodeBg,
		p.Hover, p.Active, p.SurfacePressed, p.Section,
	} {
		if col == s {
			return true
		}
	}
	return false
}

// legacyChipColors maps the free fg and bg a Badge or Pill caller passes
// onto the chip vocabulary: a hue on either side becomes a tonal chip in
// that hue, and anything else becomes a neutral chip.
func legacyChipColors(p Palette, fg, bg ui.Color) (ink, fill ui.Color) {
	switch {
	case bg.A > 0 && chromatic(bg) && !p.isSurface(bg):
		t := p.Tint(bg)
		return t.Ink, t.Soft
	case fg.A > 0 && chromatic(fg):
		t := p.Tint(fg)
		return t.Ink, t.Soft
	}
	if fg.A == 0 {
		fg = p.TextSecondary
	}
	return ensureContrast(fg, Over(p.Hover, p.inkSurface()), ContrastText), p.Hover
}

// Badge builds a compact chip from a free text and background color, kept
// for existing callers. New code uses TonalChip, NeutralChip, DotChip or
// CountChip.
func Badge(c *ui.Context, text string, fg, bg ui.Color) ui.Element {
	ink, fill := legacyChipColors(Current(c), fg, bg)
	return chip(c, "", text, ink, fill, ui.Color{})
}

// Pill builds a chip with an optional icon from a free text and background
// color, kept for existing callers. New code uses Chip.
func Pill(c *ui.Context, iconName, text string, fg, bg ui.Color) ui.Element {
	ink, fill := legacyChipColors(Current(c), fg, bg)
	return chip(c, iconName, text, ink, fill, ui.Color{})
}
