package markdown

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/ui/theme"
)

// tableState keeps a table's column widths, which only grow while the
// table is being written, so that its columns do not jump as its cells
// fill.
type tableState struct {
	widths []float32
	seen   bool
}

// table builds a table: rows of cells as wide as their column's widest,
// up to Theme.TableMaxColumn, which wrap beyond, scrolling sideways when
// wider than the view.
func (st *viewState) table(i int, base spanStyle) ui.Element {
	c := ui.Current()
	d := st.doc
	th := &st.th
	b := d.Block(i)
	if st.tables == nil {
		st.tables = map[int]*tableState{}
	}
	ts := st.tables[b.Start]
	if ts == nil {
		ts = &tableState{}
		st.tables[b.Start] = ts
	}
	ts.seen = true
	cols := len(b.Align)
	padX, padY := th.em(th.TableCellPadding[0]), th.em(th.TableCellPadding[1])
	maxW := th.em(th.TableMaxColumn)
	// The widths of the columns, from their cells' text.
	widths := make([]float32, cols)
	if b.Open {
		copy(widths, ts.widths)
	}
	for r := i + 1; r < d.Block(i).Next; r = d.Block(r).Next {
		row := d.Block(r)
		k := 0
		for cell := r + 1; cell < d.Block(r).Next; cell = d.Block(cell).Next {
			if k >= cols {
				break
			}
			s := base
			if row.Header {
				s = th.tableHeader(s)
			}
			p := st.para(cell, s)
			if !p.measured {
				p.width, p.measured = 0, true
				for _, pc := range p.pieces {
					// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
					pw, _ := c.MeasureText(0, pc.spans...)
					p.width += pw
				}
			}
			widths[k] = max(widths[k], min(p.width, maxW)+2*padX+1)
			k++
		}
	}
	ts.widths = append(ts.widths[:0], widths...)
	scroll := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.AlignSelf(style.Stretch))
	return scroll.Children(func() {
		// No outer box: a hairline under each row, numbers in tabular
		// figures, the header in the caption style.
		grid := ui.Column().Style(style.NoShrink(true), style.FontFeatures("tnum")).Role(ui.RoleTable)
		grid.Children(func() {
			n := 0
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for r := i + 1; r < d.Block(i).Next; r = d.Block(r).Next {
				row := d.Block(r)
				rowEl := ui.Row().Role(ui.RoleRow).Style(style.Align(style.Stretch))
				if n%2 == 1 && th.TableStripe.A > 0 {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					rowEl.Background(th.TableStripe)
				}
				if n > 0 {
					// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
					rowEl.BorderWidth(theme.HairlineWidth, 0, 0, 0).BorderColor(th.TableBorder)
				}
				if st.fade != nil && b.Open {
					if a := st.fade(row.Start); a < 1 {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						rowEl.Style(ui.LiveOpacity(a))
					}
				}
				header := row.Header
				rowEl.Children(func() {
					k := 0
					for cell := r + 1; cell < d.Block(r).Next; cell = d.Block(cell).Next {
						if k >= cols {
							break
						}
						s := base
						role := ui.RoleCell
						if header {
							s = th.tableHeader(s)
							role = ui.RoleColumnHeader
						}
						// TODO(mygo 1.0): .Width(widths[k]) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						// TODO(mygo 1.0): .Padding(padY) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						box := ui.Column().Style(style.Width(widths[k]), style.Padding(padY, padX)).Role(role)
						if k == 0 {
							// TODO(mygo 1.0): .PaddingStart is an attribute now: put s.PaddingStart(…) in the element's Style, given a signal or a function of the state
							box.PaddingStart(0)
						}
						align := style.Start
						switch b.Align[k] {
						case parser.AlignCenter:
							align = style.Center
						case parser.AlignRight:
							align = style.End
						}
						box.Children(func() {
							el := st.paragraph(cell, s).Style(style.TextAlign(align))
							if header {
								// TODO(mygo 1.0): .LetterSpacing is an attribute now: put s.LetterSpacing(…) in the element's Style, given a signal or a function of the state
								el.LetterSpacing(theme.Caption.Spec().Tracking)
							}
						})
						k++
					}
				})
				n++
			}
		})
	})
}

// tableHeader is the style of a table's header cells: the caption step of
// the type scale, in the muted color.
func (th *Theme) tableHeader(s spanStyle) spanStyle {
	cap := theme.Caption.Spec()
	s.weight, s.size, s.color = cap.Weight, cap.Size, th.Muted
	return s
}
