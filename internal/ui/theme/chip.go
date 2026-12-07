package theme

import (
	"strconv"

	"github.com/egoist/mygo/style"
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
	Hue   style.Color
	Icon  string // SF Symbol name; not drawn on a dot chip
	Label string
}

const (
	chipHeight float32 = 20
	dotSize    float32 = 6
)

// Chip builds a chip from spec.
func Chip(spec ChipSpec) ui.Element {
	p := Current()
	tone := p.Tone(spec.Tone)
	if spec.Hue != (style.Color{}) {
		tone = p.Tint(spec.Hue)
	}
	switch spec.Kind {
	case ChipNeutral:
		return chip(spec.Icon, spec.Label, p.TextSecondary, p.Hover, style.Color{})
	case ChipDot:
		return chip("", spec.Label, p.TextSecondary, style.Color{}, tone.Solid)
	}
	return chip(spec.Icon, spec.Label, tone.Ink, tone.Soft, style.Color{})
}

// TonalChip builds a status chip in tone.
func TonalChip(tone Tone, label string) ui.Element {
	return Chip(ChipSpec{Kind: ChipTonal, Tone: tone, Label: label})
}

// NeutralChip builds a quiet chip for a count or a plain property.
func NeutralChip(label string) ui.Element {
	return Chip(ChipSpec{Kind: ChipNeutral, Label: label})
}

// DotChip builds a label or tag: a dot in hue and neutral text.
func DotChip(hue style.Color, label string) ui.Element {
	return Chip(ChipSpec{Kind: ChipDot, Hue: hue, Label: label})
}

// CountChip builds a neutral chip showing n in tabular figures.
func CountChip(n int) ui.Element {
	return NeutralChip(strconv.Itoa(n))
}

// Dot builds a 6px status dot.
func Dot(col style.Color) ui.Element {
	return ui.Box().Size(dotSize, dotSize).Style(style.Radius(dotSize/2), style.Background(col), style.NoShrink(true))
}

// chip is the one chip layout. A zero fill draws no background and takes no
// side padding; a non-zero dot draws a leading dot.
func chip(icon, label string, ink, fill, dot style.Color) ui.Element {
	row := ui.Row().
		Style(style.Align(style.Center), style.Justify(style.Center), style.Gap(5), style.Height(chipHeight), style.MinWidth(chipHeight), style.Radius(PillRadius), style.NoShrink(true))
	if fill.A > 0 {
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		row.Background(fill).Padding(0, Space8)
	}
	return row.Children(func() {
		if dot.A > 0 {
			Dot(dot)
		}
		if icon != "" {
			Icon(icon, 12, ink)
		}
		if label != "" {
			Tabular(SmallStrong.Apply(ui.Text(label))).Style(style.TextColor(ink), style.SingleLine(true))
		}
	})
}

// isSurface reports whether col is one of the palette's own surface or state
// fills, which a legacy caller passes to ask for a neutral chip.
func (p Palette) isSurface(col style.Color) bool {
	for _, s := range []style.Color{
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
func legacyChipColors(p Palette, fg, bg style.Color) (ink, fill style.Color) {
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
func Badge(text string, fg, bg style.Color) ui.Element {
	ink, fill := legacyChipColors(Current(), fg, bg)
	return chip("", text, ink, fill, style.Color{})
}

// Pill builds a chip with an optional icon from a free text and background
// color, kept for existing callers. New code uses Chip.
func Pill(iconName, text string, fg, bg style.Color) ui.Element {
	ink, fill := legacyChipColors(Current(), fg, bg)
	return chip(iconName, text, ink, fill, style.Color{})
}
