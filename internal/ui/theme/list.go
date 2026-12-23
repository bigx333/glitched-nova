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
// and an optional accent bar. Lay out its children and attach OnClick on the
// result. A nil key keeps the positional identity.
func ListRow(key any, spec ListRowSpec) ui.Element {
	row := ui.ButtonBase()
	if key != nil {
		row.Key(key)
	}
	row.Style(s.Width(s.Fill), s.Padding(0, Space8), s.Gap(Space8), s.Align(s.Center), s.Justify(s.Start), s.Cursor(s.CursorPointer), s.NoShrink(true))
	return StyleListRow(row, Palette{}, spec)
}

// StyleListRow gives the row look to an element the caller built itself, as
// a row that is a drag source or a tree item.
func StyleListRow(el ui.Element, p Palette, spec ListRowSpec) ui.Element {
	live := p == (Palette{}) || p == ui.Untrack(Current)
	h := spec.Height
	if h <= 0 {
		h = RowHeight
	}
	attrs := []s.Attr{
		s.Height(h),
		s.Radius(RowRadius),
		HoverFade,
	}
	if spec.Selected {
		if live {
			attrs = append(attrs, s.Background(func() s.Color { return Current().Active }))
		} else {
			attrs = append(attrs, s.Background(p.Active))
		}
	} else if live {
		attrs = append(attrs,
			s.Background(s.Transparent),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
			s.Pressed(s.Background(s.Palette.SurfacePressed)),
		)
	} else {
		attrs = append(attrs,
			s.Background(s.Transparent),
			s.Hover(s.Background(p.Hover)),
			s.Pressed(s.Background(p.Active)),
		)
	}
	el.Style(attrs...)
	if spec.Selected && spec.AccentBar {
		accent := p.Accent
		el.Draw(func(pt *ui.Painter, r ui.Rect) {
			col := accent
			if live {
				col = pt.Theme().Accent
			}
			barH := max(r.H-16, min(r.H, 12))
			pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, col, 1)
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
	return ui.Row().
		Style(s.Width(s.Fill), s.Height(28), s.Align(s.Center), s.Padding(0, Space8), s.Gap(Space6), s.NoShrink(true)).
		Children(func() {
			if spec.Dot.A > 0 {
				Dot(spec.Dot)
			}
			SmallStrong.Apply(ui.Text(spec.Title)).Style(s.TextColor(func() s.Color { return Current().TextSecondary }), s.SingleLine(true))
			if spec.Count != "" {
				Tabular(Readout.Apply(ui.Text(spec.Count))).Style(s.TextColor(func() s.Color { return Current().TextFaint }), s.SingleLine(true))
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
