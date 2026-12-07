package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// ListRowSpec describes the state of a list row.
)

type ListRowSpec struct {
	Height    float32 // 0 is RowHeight
	Selected  bool
	AccentBar bool // a 2px accent bar on a selected row
}

// ListRow builds a clickable row: hover fill with radius 8, selected fill,
// and an optional accent bar. Lay out its children and ask Clicked on the
// result. A nil key keeps the positional identity.
func ListRow(key any, spec ListRowSpec) ui.Element {
	c := ui.Current()
	if key != nil {
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		c = c.Key(key)
	}
	row := ui.ButtonBase().
		Style(s.Width(s.Fill), s.Padding(0, Space8), s.Gap(Space8), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer), s.NoShrink(true))
	return StyleListRow(row, Current(), spec)
}

// StyleListRow gives the row look to an element the caller built itself, as
// a row that is a drag source or a tree item.
func StyleListRow(el ui.Element, p Palette, spec ListRowSpec) ui.Element {
	h := spec.Height
	if h <= 0 {
		h = RowHeight
	}
	el.Height(h).Radius(RowRadius).Transition(HoverFade)
	switch {
	case spec.Selected:
		el.Background(p.Active)
	case el.Pressed():
		el.Background(p.Active)
	case el.Hovered():
		el.Background(p.Hover)
	default:
		el.Background(s.Transparent)
	}
	if spec.Selected && spec.AccentBar {
		accent := p.Accent
		el.Draw(func(pt *ui.Painter, r ui.Rect) {
			barH := max(r.H-16, min(r.H, 12))
			pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, accent, 1)
		})
	}
	return el
}

// SectionLabelSpec describes a section or group heading.
type SectionLabelSpec struct {
	Title    string
	Count    string  // shown after the title in tabular figures; "" hides it
	Dot      s.Color // a leading status dot; zero hides it
	Trailing func()  // actions at the right edge
}

// SectionLabel builds a quiet heading for a group of rows: caption text on
// the surface it sits on, with no filled bar.
func SectionLabel(spec SectionLabelSpec) ui.Element {
	p := Current()
	return ui.Row().
		Style(s.Width(s.Fill), s.Height(28), s.Align(s.Center), s.Padding(0, Space8), s.Gap(Space6), s.NoShrink(true)).
		Children(func() {
			if spec.Dot.A > 0 {
				Dot(spec.Dot)
			}
			// TODO(mygo 1.0): .TextColor(p.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			Caption.Apply(ui.Text(spec.Title)).Style(s.TextColor(p.TextMuted), s.SingleLine(true))
			if spec.Count != "" {
				// TODO(mygo 1.0): .TextColor(p.TextFaint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				Tabular(Caption.Apply(ui.Text(spec.Count))).Style(s.TextColor(p.TextFaint), s.SingleLine(true))
			}
			if spec.Trailing != nil {
				ui.Box().Style(s.Grow(1))
				ui.Row().Style(s.Align(s.Center), s.Gap(Space4), s.NoShrink(true)).Children(spec.Trailing)
			}
		})
}

// SectionHeader builds a section heading with an optional right-side slot,
// kept for existing callers. New code uses SectionLabel.
func SectionHeader(title string, trailing func()) ui.Element {
	return SectionLabel(SectionLabelSpec{Title: title, Trailing: trailing})
}
