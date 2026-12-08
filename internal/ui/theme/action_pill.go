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
	p := Current()
	tone := p.Tone(spec.Tone)
	bg, border, ink := tone.Soft, tone.Solid.Alpha(0.38), tone.Ink
	if spec.Tone == ToneNeutral {
		bg, border, ink = p.Hover, p.Border, p.TextMuted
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
		style.BorderColor(border),
		style.Background(bg),
		style.TextColor(ink),
		SmallStrong.StyleAttr(),
		PressFade,
	}
	if !spec.Disabled {
		attrs = append(attrs, style.Cursor(style.CursorPointer),
			style.Hover(style.Background(tone.Solid.Alpha(0.2))),
			style.Pressed(style.Background(tone.Solid.Alpha(0.28))))
	}
	b.Style(attrs...)
	b.Children(func() {
		actionGlyph(spec.Glyph, tone.Solid, ink)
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
