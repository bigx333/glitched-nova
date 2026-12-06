package theme

import "github.com/egoist/mygo/ui"

// ListRowSpec describes the state of a list row.
type ListRowSpec struct {
	Height    float32 // 0 is RowHeight
	Selected  bool
	AccentBar bool // a 2px accent bar on a selected row
}

// ListRow builds a clickable row: hover fill with radius 8, selected fill,
// and an optional accent bar. Lay out its children and ask Clicked on the
// result. A nil key keeps the positional identity.
func ListRow(c *ui.Context, key any, spec ListRowSpec) ui.Element {
	if key != nil {
		c = c.Key(key)
	}
	row := ui.ButtonBase(c).
		FillWidth().
		Padding(0, Space8).
		Gap(Space8).
		AlignItems(ui.Center).
		Justify(ui.Start).
		Cursor(ui.CursorPointer).
		Shrink(0)
	return StyleListRow(row, Current(c), spec)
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
		el.Background(ui.Transparent)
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
	Count    string   // shown after the title in tabular figures; "" hides it
	Dot      ui.Color // a leading status dot; zero hides it
	Trailing func()   // actions at the right edge
}

// SectionLabel builds a quiet heading for a group of rows: caption text on
// the surface it sits on, with no filled bar.
func SectionLabel(c *ui.Context, spec SectionLabelSpec) ui.Element {
	p := Current(c)
	return ui.Row(c).
		FillWidth().
		Height(28).
		AlignItems(ui.Center).
		Padding(0, Space8).
		Gap(Space6).
		Shrink(0).
		Children(func() {
			if spec.Dot.A > 0 {
				Dot(c, spec.Dot)
			}
			Caption.Apply(ui.Text(c, spec.Title)).TextColor(p.TextMuted).SingleLine()
			if spec.Count != "" {
				Tabular(Caption.Apply(ui.Text(c, spec.Count))).TextColor(p.TextFaint).SingleLine()
			}
			if spec.Trailing != nil {
				ui.Box(c).Grow(1)
				ui.Row(c).AlignItems(ui.Center).Gap(Space4).Shrink(0).Children(spec.Trailing)
			}
		})
}

// SectionHeader builds a section heading with an optional right-side slot,
// kept for existing callers. New code uses SectionLabel.
func SectionHeader(c *ui.Context, title string, trailing func()) ui.Element {
	return SectionLabel(c, SectionLabelSpec{Title: title, Trailing: trailing})
}
