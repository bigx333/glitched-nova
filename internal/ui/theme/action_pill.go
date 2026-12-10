package theme

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ActionGlyph is the leading mark of an action pill.
type ActionGlyph uint8

const (
	ActionGlyphPlay ActionGlyph = iota
	ActionGlyphSubagent
	ActionGlyphSpinner
	ActionGlyphCheck
	ActionGlyphDot
	ActionGlyphAlert
)

// ActionPillSpec is what an action pill shows: its label and tooltip, its
// tone (ToneNeutral reads as muted and in flight), and its leading glyph.
type ActionPillSpec struct {
	Label, Tooltip string
	Tone           Tone
	Glyph          ActionGlyph
	Disabled       bool
}

// Action pill geometry: compact enough to sit inline in a line of prose.
const (
	actionPillHeight = 22
	actionPillRadius = actionPillHeight / 2
)

// ActionPill builds a compact, rounded, tone-colored button for an action an
// agent offered, inline in prose or in a row. Attach OnClick on the result.
// Build it inside a view that tracks the theme: its colors are read once.
func ActionPill(key any, spec ActionPillSpec) ui.Element {
	colors := func(p Palette) (bg, border, ink, solid style.Color) {
		tone := p.Tone(spec.Tone)
		if spec.Tone == ToneNeutral {
			return p.Hover, p.Border, p.TextMuted, tone.Solid
		}
		return tone.Soft, tone.Solid.Alpha(0.38), tone.Ink, tone.Solid
	}
	b := ui.ButtonBase()
	if key != nil {
		b.Key(key)
	}
	b.Label(spec.Label)
	if spec.Tooltip != "" {
		b.Tooltip(spec.Tooltip)
	}
	if spec.Disabled {
		b.Disabled(true)
	}
	attrs := []style.Attr{
		style.Height(actionPillHeight),
		style.Padding(0, Space8),
		style.Gap(5),
		style.Radius(actionPillRadius),
		style.Align(style.Center),
		style.NoShrink(true),
		style.BorderWidth(1),
		style.BorderColor(func() style.Color { _, border, _, _ := colors(Current()); return border }),
		style.Background(func() style.Color { bg, _, _, _ := colors(Current()); return bg }),
		style.TextColor(func() style.Color { _, _, ink, _ := colors(Current()); return ink }),
		SmallStrong.StyleAttr(),
		PressFade,
	}
	if !spec.Disabled {
		attrs = append(attrs, style.Cursor(style.CursorPointer),
			style.Dynamic(func() style.Attr {
				_, _, _, solid := colors(Current())
				return style.Of(
					style.Hover(style.Background(solid.Alpha(0.2))),
					style.Pressed(style.Background(solid.Alpha(0.28))),
				)
			}))
	}
	b.Style(attrs...)
	_, _, ink, solid := colors(ui.Untrack(Current))
	b.Children(func() {
		actionGlyph(spec.Glyph, solid, ink)
		ui.Text(spec.Label).Style(style.SingleLine(true), style.Shrink(1))
	})
	return b
}

func actionGlyph(g ActionGlyph, solid, ink style.Color) {
	switch g {
	case ActionGlyphPlay:
		IconFilled("play.fill", 9, ink).Style(style.NoShrink(true))
	case ActionGlyphSubagent:
		Icon("arrow.turn.down.right", 11, ink).Style(style.NoShrink(true))
	case ActionGlyphSpinner:
		Spinner(10, ink).Style(style.NoShrink(true))
	case ActionGlyphCheck:
		Icon("checkmark", 10, ink).Style(style.NoShrink(true))
	case ActionGlyphDot:
		Dot(solid)
	case ActionGlyphAlert:
		ui.Text("!").Style(style.FontWeight(700), style.TextColor(ink), style.NoShrink(true))
	}
}
