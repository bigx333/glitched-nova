package visuals

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

func renderTableNode(key string, node visual.Node, ws *WidgetState, pal theme.Palette) ui.Element {
	cols := node.TableColumns
	if len(cols) == 0 {
		return ui.Box().Key(key)
	}

	sortSig := ws.tableSortSignal(key)
	if node.SortStateKey != "" {
		sortStrSig := ws.StringSignal(node.SortStateKey)
		sortSig = ui.NewSignal(parseSortSpec(ws.PeekString(node.SortStateKey)))
		ui.Watch(sortStrSig.Get, func(raw, _ string) {
			parsed := parseSortSpec(raw)
			if sortSig.Peek() != parsed {
				sortSig.Set(parsed)
			}
		})
	}

	var filterSig *ui.Signal[string]
	if node.FilterStateKey != "" {
		filterSig = ws.StringSignal(node.FilterStateKey)
		ui.Watch(filterSig.Get, func(v, _ string) {
			ws.syncFromSignal(node.FilterStateKey, v)
		})
	}

	colTracks := make([]s.Track, len(cols))
	for i, col := range cols {
		if col.Numeric {
			colTracks[i] = s.Fr(0.75)
		} else {
			colTracks[i] = s.Fr(1)
		}
	}
	gridCols := s.Columns(s.Tracks(colTracks...))

	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
		if filterSig != nil {
			inp := theme.Field(filterSig, theme.FieldSpec{Size: theme.SizeCompact}).
				Placeholder("Filter rows...")
			inp.Key(key+"-filter").
				Style(s.Width(s.Fill), s.MaxWidth(280))
		}

		ui.Box().Key(key+"-head").Style(
			s.Width(s.Fill),
			gridCols,
			s.Gap(theme.Space8),
			s.Padding(theme.Space4, 0, theme.Space6, 0),
			s.BorderWidth(0, 0, theme.HairlineWidth, 0),
			s.BorderColor(pal.Border),
		).Children(func() {
			for i, col := range cols {
				c := col
				align := tableColumnAlign(c)
				if !c.Sortable {
					ui.Row().Key(fmt.Sprintf("%s-h-%d", key, i)).Style(
						s.Width(s.Fill),
						s.Align(s.Center),
						s.Justify(align),
					).Children(func() {
						theme.Caption.Apply(ui.Text(strings.ToUpper(c.Label))).Style(
							s.TextColor(pal.TextMuted),
							s.SingleLine(true),
						)
					})
					continue
				}
				btn := ui.ButtonBase().Key(fmt.Sprintf("%s-h-%d", key, i)).Label(c.Label).Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(align),
					s.Gap(theme.Space4),
					s.Cursor(s.CursorPointer),
					s.Radius(theme.KbdRadius),
					s.Hover(s.TextColor(pal.Text)),
				)
				btn.OnClick(func() {
					cur := sortSig.Peek()
					next := tableSort{column: c.Key, desc: false}
					if cur.column == c.Key && !cur.desc {
						next.desc = true
					}
					sortSig.Set(next)
					if node.SortStateKey != "" {
						ws.Set(node.SortStateKey, formatSortSpec(next))
					}
				})
				btn.Children(func() {
					theme.Caption.Apply(ui.Text(func() string {
						st := sortSig.Get()
						label := strings.ToUpper(c.Label)
						if st.column == c.Key {
							if st.desc {
								return label + " ↓"
							}
							return label + " ↑"
						}
						return label
					})).Style(
						s.TextColor(func() s.Color {
							if sortSig.Get().column == c.Key {
								return pal.Text
							}
							return pal.TextMuted
						}),
						s.SingleLine(true),
					)
				})
			}
		})

		ui.DynamicOn(func() string {
			st := sortSig.Get()
			q := ""
			if filterSig != nil {
				q = filterSig.Get()
			}
			return fmt.Sprintf("%s:%v:%s", st.column, st.desc, q)
		}, func(string) {
			st := sortSig.Peek()
			q := ""
			if filterSig != nil {
				q = strings.ToLower(strings.TrimSpace(filterSig.Peek()))
			}
			rows := filterAndSortRows(node.Rows, cols, q, st)
			if len(rows) == 0 {
				ui.Row().Style(s.Width(s.Fill), s.Padding(theme.Space12, 0)).Children(func() {
					theme.Small.Apply(ui.Text("No matching rows")).Style(s.TextColor(pal.TextMuted))
				})
				return
			}
			for ri, row := range rows {
				if ri > 0 {
					theme.Divider()
				}
				ui.Box().Key(fmt.Sprintf("%s-r-%d", key, ri)).Style(
					s.Width(s.Fill),
					gridCols,
					s.Gap(theme.Space8),
					s.Margin(0, -8),
					s.Padding(theme.Space6, theme.Space8),
					s.Radius(theme.ControlRadius),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				).Children(func() {
					for ci, col := range cols {
						align := tableColumnAlign(col)
						cellText := formatCellValue(row[col.Key])
						ui.Row().Key(fmt.Sprintf("%s-c-%d-%d", key, ri, ci)).Style(
							s.Width(s.Fill),
							s.Align(s.Center),
							s.Justify(align),
						).Children(func() {
							el := theme.Body.Apply(ui.Text(cellText)).Style(
								s.TextColor(pal.Text),
								s.SingleLine(true),
							)
							if col.Numeric {
								theme.Tabular(el)
							}
						})
					}
				})
			}
		})
	})
}

func tableColumnAlign(col visual.TableColumn) s.Alignment {
	switch col.Align {
	case "center":
		return s.Center
	case "end":
		return s.End
	case "start":
		return s.Start
	default:
		if col.Numeric {
			return s.End
		}
		return s.Start
	}
}

func filterAndSortRows(rows []map[string]any, cols []visual.TableColumn, query string, sortSpec tableSort) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if query != "" && !rowMatchesQuery(row, cols, query) {
			continue
		}
		out = append(out, row)
	}
	if sortSpec.column != "" {
		slices.SortStableFunc(out, func(a, b map[string]any) int {
			cmp := compareCellValues(a[sortSpec.column], b[sortSpec.column])
			if sortSpec.desc {
				return -cmp
			}
			return cmp
		})
	}
	return out
}

func rowMatchesQuery(row map[string]any, cols []visual.TableColumn, query string) bool {
	for _, col := range cols {
		if strings.Contains(strings.ToLower(formatCellValue(row[col.Key])), query) {
			return true
		}
	}
	return false
}

func compareCellValues(a, b any) int {
	na, okA := parseCellNumber(a)
	nb, okB := parseCellNumber(b)
	if okA && okB {
		switch {
		case na < nb:
			return -1
		case na > nb:
			return 1
		default:
			return 0
		}
	}
	sa := strings.ToLower(formatCellValue(a))
	sb := strings.ToLower(formatCellValue(b))
	return strings.Compare(sa, sb)
}

func formatCellValue(v any) string {
	if v == nil {
		return "—"
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	default:
		if f, ok := toFloat64(v); ok {
			if math.Trunc(f) == f && math.Abs(f) < 1e15 {
				return strconv.FormatInt(int64(f), 10)
			}
			return strconv.FormatFloat(f, 'f', -1, 64)
		}
		return fmt.Sprint(v)
	}
}

func parseSortSpec(raw string) tableSort {
	if raw == "" {
		return tableSort{}
	}
	col, dir, ok := strings.Cut(raw, ":")
	if !ok {
		return tableSort{column: strings.TrimSpace(raw)}
	}
	return tableSort{column: strings.TrimSpace(col), desc: strings.EqualFold(strings.TrimSpace(dir), "desc")}
}

func formatSortSpec(st tableSort) string {
	if st.column == "" {
		return ""
	}
	if st.desc {
		return st.column + ":desc"
	}
	return st.column + ":asc"
}

func parseCellNumber(v any) (float64, bool) {
	if f, ok := toFloat64(v); ok {
		return f, true
	}
	str, ok := v.(string)
	if !ok {
		return 0, false
	}
	trimmed := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(str, "$"), "%"))
	if trimmed == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(trimmed, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
