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
	// MaxLabel, when set, is the widest the label gets before it ellipsizes.
	MaxLabel float32
}

const (
	chipHeight float32 = 20
	dotSize    float32 = 6
)

// Chip builds a chip from spec.
func Chip(spec ChipSpec) ui.Element {
	toneOf := func(p Palette) ToneColors {
		if spec.Hue != (style.Color{}) {
			return p.Tint(spec.Hue)
		}
		return p.Tone(spec.Tone)
	}
	switch spec.Kind {
	case ChipNeutral:
		return liveChip(spec.Icon, spec.Label, spec.MaxLabel, style.Palette.TextMuted,
			func() style.Color { return Current().TextSecondary },
			func() style.Color { return Current().Hover },
			nil,
		)
	case ChipDot:
		return liveChip("", spec.Label, spec.MaxLabel, style.Palette.TextMuted,
			func() style.Color { return Current().TextSecondary },
			nil,
			func() style.Color { return toneOf(Current()).Solid },
		)
	}
	iconTok := style.Palette.Accent
	switch spec.Tone {
	case ToneSuccess:
		iconTok = style.Palette.Success
	case ToneWarning:
		iconTok = style.Palette.Warning
	case ToneDanger:
		iconTok = style.Palette.Danger
	case ToneNeutral:
		iconTok = style.Palette.TextMuted
	}
	if spec.Hue != (style.Color{}) {
		iconTok = spec.Hue
	}
	return liveChip(spec.Icon, spec.Label, spec.MaxLabel, iconTok,
		func() style.Color { return toneOf(Current()).Ink },
		func() style.Color { return toneOf(Current()).Soft },
		nil,
	)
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

// DotChips builds at most two dot chips with chip, then a neutral "+n" chip.
func DotChips(names []string, hues []style.Color, chip func(ChipSpec) ui.Element) {
	for i, n := range names {
		if i == 2 {
			chip(ChipSpec{Kind: ChipNeutral, Label: "+" + strconv.Itoa(len(names)-2)})
			return
		}
		chip(ChipSpec{Kind: ChipDot, Hue: hues[i], Label: n})
	}
}

// CountChip builds a neutral chip showing n in tabular figures.
func CountChip(n int) ui.Element {
	return NeutralChip(strconv.Itoa(n))
}

// Dot builds a 6px status dot.
func Dot[C ColorOrRole](col C) ui.Element {
	fill, color := Follow(col)
	background := style.Background(color)
	if fill != nil {
		background = style.Background(fill)
	}
	return ui.Box().Style(style.Width(dotSize), style.Height(dotSize), style.Radius(dotSize/2), background, style.NoShrink(true))
}

func liveChip(icon, label string, maxLabel float32, iconCol style.Color, ink, fill, dot func() style.Color) ui.Element {
	attrs := []style.Attr{
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Gap(5),
		style.Height(chipHeight),
		style.MinWidth(chipHeight),
		style.Radius(KbdRadius + 1),
		style.NoShrink(true),
	}
	if fill != nil {
		attrs = append(attrs, style.Background(fill), style.Padding(0, Space6))
	}
	return ui.Row().
		Style(attrs...).
		Children(func() {
			if dot != nil {
				ui.Box().Style(style.Width(dotSize), style.Height(dotSize), style.Radius(dotSize/2), style.Background(dot), style.NoShrink(true))
			}
			if icon != "" {
				Icon(icon, 12, iconCol)
			}
			if label != "" {
				text := Tabular(SmallStrong.Apply(ui.Text(label))).Style(style.TextColor(ink), style.SingleLine(true))
				if maxLabel > 0 {
					text.Style(style.MaxWidth(maxLabel), style.MinWidth(0), style.Shrink(1))
				}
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
	ink, _ := legacyChipColors(ui.Untrack(Current), fg, bg)
	return liveChip("", text, 0, ink,
		func() style.Color { c, _ := legacyChipColors(Current(), fg, bg); return c },
		func() style.Color { _, fill := legacyChipColors(Current(), fg, bg); return fill },
		nil,
	)
}

// Pill builds a chip with an optional icon from a free text and background
// color, kept for existing callers. New code uses Chip.
func Pill(iconName, text string, fg, bg style.Color) ui.Element {
	ink, _ := legacyChipColors(ui.Untrack(Current), fg, bg)
	return liveChip(iconName, text, 0, ink,
		func() style.Color { c, _ := legacyChipColors(Current(), fg, bg); return c },
		func() style.Color { _, fill := legacyChipColors(Current(), fg, bg); return fill },
		nil,
	)
}
