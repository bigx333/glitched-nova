package visuals

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/chart"

	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/visual"
)

type resolvedSeries struct {
	name   string
	values []float64
	color  s.Color
}

// renderChartNode renders a declarative NodeChart using MyGo's ui/chart
// primitives and ui.Painter with a fixed-height zero-layout-shift hover readout.
func renderChartNode(key string, node visual.Node, ws *WidgetState, p theme.Palette) ui.Element {
	pal := resolvePalette(p)
	hoverIdx := ui.NewSignal(-1)

	return ui.Column().Key(key).Style(s.Width(s.Fill), s.Gap(theme.Space6)).Children(func() {
		if node.Title != "" {
			theme.BodyStrong.Apply(ui.Text(func() string {
				return visual.InterpolateText(node.Title, ws.Snapshot())
			})).Style(s.TextColor(pal.Text))
		}
		if node.Subtitle != "" {
			theme.Small.Apply(ui.Text(func() string {
				return visual.InterpolateText(node.Subtitle, ws.Snapshot())
			})).Style(s.TextColor(pal.TextMuted))
		}

		ui.DynamicOn(func() string {
			return visibleSeriesMask(node.Series, ws.Snapshot())
		}, func(string) {
			snap := ws.SnapshotUntracked()
			visible := resolveVisibleSeries(node.Series, snap, pal)
			if len(visible) == 0 || len(node.Categories) == 0 {
				ui.Row().Style(
					s.Width(s.Fill),
					s.Height(64),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Radius(theme.RowRadius),
					s.Background(pal.Hover),
				).Children(func() {
					theme.Small.Apply(ui.Text("No visible series")).Style(s.TextColor(pal.TextMuted))
				})
				return
			}

			// Fixed 24px header strip for legend / hover readout: zero layout shift.
			renderChartReadoutStrip(key+"-readout", node, visible, hoverIdx, pal)

			switch node.ChartKind {
			case "bar":
				renderBarChart(key+"-bar", node, visible, hoverIdx, pal)
			case "hbar":
				renderHBarChart(key+"-hbar", node, visible, hoverIdx, pal)
			case "stacked":
				renderStackedChart(key+"-stacked", node, visible, hoverIdx, pal)
			case "line":
				renderLineOrAreaChart(key+"-line", node, visible, hoverIdx, pal, false)
			case "area":
				renderLineOrAreaChart(key+"-area", node, visible, hoverIdx, pal, true)
			case "donut":
				renderDonutChart(key+"-donut", node, visible, hoverIdx, pal)
			default:
				renderBarChart(key+"-bar", node, visible, hoverIdx, pal)
			}
		})
	})
}

func renderChartReadoutStrip(key string, node visual.Node, visible []resolvedSeries, hoverIdx *ui.Signal[int], pal theme.Palette) {
	showLegend := node.ShowLegend == nil || *node.ShowLegend
	ui.Row().Key(key).Style(
		s.Width(s.Fill),
		s.Height(24),
		s.Align(s.Center),
		s.Gap(theme.Space12),
		s.Overflow(s.Clip),
		s.NoShrink(true),
	).Children(func() {
		ui.DynamicOn(hoverIdx.Get, func(idx int) {
			if idx >= 0 && idx < len(node.Categories) {
				if node.ChartKind == "donut" {
					vals := visible[0].values
					total := positiveSum(vals)
					val := 0.0
					if idx < len(vals) {
						val = vals[idx]
					}
					pct := 0.0
					if total > 0 && val > 0 {
						pct = (val / total) * 100
					}
					colors := ChartColors(pal)
					col := colors[idx%len(colors)]
					renderLegendChip(node.Categories[idx], fmt.Sprintf("%s (%.1f%%)", formatChartValue(node.Prefix, val, node.Decimals, node.Unit), pct), col, pal)
					return
				}
				theme.SmallStrong.Apply(ui.Text(node.Categories[idx])).Style(
					s.TextColor(pal.Text),
					s.SingleLine(true),
					s.NoShrink(true),
				)
				for _, ser := range visible {
					val := 0.0
					if idx < len(ser.values) {
						val = ser.values[idx]
					}
					renderLegendChip(ser.name, formatChartValue(node.Prefix, val, node.Decimals, node.Unit), ser.color, pal)
				}
				return
			}
			if !showLegend {
				return
			}
			if node.ChartKind == "donut" {
				colors := ChartColors(pal)
				for i, cat := range node.Categories {
					if i >= 6 {
						break
					}
					renderLegendChip(cat, "", colors[i%len(colors)], pal)
				}
				return
			}
			for _, ser := range visible {
				renderLegendChip(ser.name, "", ser.color, pal)
			}
		})
	})
}

func renderLegendChip(label, value string, col s.Color, pal theme.Palette) {
	ui.Row().Style(s.Align(s.Center), s.Gap(5), s.NoShrink(true)).Children(func() {
		ui.Box().Style(s.Width(7), s.Height(7), s.Radius(4), s.Background(col), s.NoShrink(true))
		theme.Small.Apply(ui.Text(label)).Style(s.TextColor(pal.TextMuted), s.SingleLine(true))
		if value != "" {
			theme.Tabular(theme.SmallStrong.Apply(ui.Text(value))).Style(s.TextColor(pal.Text), s.SingleLine(true))
		}
	})
}

func chartHeight(node visual.Node, defaultH float32) float32 {
	if node.Height >= 120 && node.Height <= 480 {
		return float32(node.Height)
	}
	return defaultH
}

func renderBarChart(key string, node visual.Node, visible []resolvedSeries, hoverIdx *ui.Signal[int], pal theme.Palette) {
	x := chart.NewBand(node.Categories...).Padding(0.24, 0.10)
	lo, hi := extentForSeries(visible, true)
	y := chart.NewLinear(lo, hi).Nice(4)
	y.Format = func(v float64) string { return formatAxisNumber(node.Prefix, v, node.Unit) }
	yTicks := y.Ticks(4)
	xTicks := sampleTicks(x.Ticks(), 8)
	centers := bandCenters(x)

	chart.Plot(chart.Axes{
		Left:   yTicks,
		Bottom: xTicks,
		Gap:    8,
		Label:  axisTickLabel(pal),
	}, func(area ui.Element) {
		area.Key(key + "-area")
		area.Draw(func(painter *ui.Painter, r ui.Rect) {
			for _, tick := range yTicks {
				py := chart.Y(r, tick.At)
				painter.Line(r.X, py, r.X+r.W, py, 1, pal.Hairline)
			}
		})

		chart.Select(area, chart.Selection{
			Index:    hoverIdx,
			Xs:       func() []float32 { return centers },
			Label:    chartAriaName(node, "Bar chart"),
			Describe: func(i int) string { return describeCategory(node, visible, i) },
		})

		ui.DynamicOn(hoverIdx.Get, func(sel int) {
			if sel >= 0 && sel < len(node.Categories) {
				chart.Rect(x.Band(sel), chart.Span{Lo: 0, Hi: 1}).Style(
					s.Background(pal.Hover),
					s.Radius(4),
				).PassThrough(true)
			}
		})

		nSer := len(visible)
		for i := range node.Categories {
			band := x.Band(i)
			bw := band.Hi - band.Lo
			gap := float32(0)
			if nSer > 1 {
				gap = min(bw*0.08, 0.01)
			}
			slotW := (bw - gap*float32(nSer-1)) / float32(nSer)
			for si, ser := range visible {
				val := 0.0
				if i < len(ser.values) {
					val = ser.values[i]
				}
				loX := band.Lo + float32(si)*(slotW+gap)
				chart.Rect(chart.Span{Lo: loX, Hi: loX + slotW}, y.Span(0, val)).Style(
					s.Background(ser.color),
					s.Radius(3, 3, 0, 0),
				).PassThrough(true)
			}
		}
	}).Key(key).Style(s.Width(s.Fill), s.Height(chartHeight(node, 220)))
}

func renderHBarChart(key string, node visual.Node, visible []resolvedSeries, hoverIdx *ui.Signal[int], pal theme.Palette) {
	nCats := len(node.Categories)
	revCats := make([]string, nCats)
	for i := range nCats {
		revCats[nCats-1-i] = node.Categories[i]
	}
	yBand := chart.NewBand(revCats...).Padding(0.26, 0.08)
	lo, hi := extentForSeries(visible, true)
	xLin := chart.NewLinear(lo, hi).Nice(4)
	xLin.Format = func(v float64) string { return formatAxisNumber(node.Prefix, v, node.Unit) }
	xTicks := xLin.Ticks(4)

	defH := float32(max(160, min(420, nCats*34+36)))
	chart.Plot(chart.Axes{
		Left:   yBand.Ticks(),
		Bottom: xTicks,
		Gap:    8,
		Label:  axisTickLabel(pal),
	}, func(area ui.Element) {
		area.Key(key + "-area")
		area.Draw(func(painter *ui.Painter, r ui.Rect) {
			for _, tick := range xTicks {
				px := chart.X(r, tick.At)
				painter.Line(px, r.Y, px, r.Y+r.H, 1, pal.Hairline)
			}
		})
		area.OnPointerMove(func(_, py float32) {
			if h := area.Bounds().H; h > 0 {
				frac := 1 - py/h
				if revIdx, ok := yBand.Index(frac); ok {
					origIdx := nCats - 1 - revIdx
					if origIdx >= 0 && origIdx < nCats {
						hoverIdx.Set(origIdx)
						return
					}
				}
			}
		})
		area.OnHover(func(in bool) {
			if !in {
				hoverIdx.Set(-1)
			}
		})

		ui.DynamicOn(hoverIdx.Get, func(sel int) {
			if sel >= 0 && sel < nCats {
				revIdx := nCats - 1 - sel
				chart.Rect(chart.Span{Lo: 0, Hi: 1}, yBand.Band(revIdx)).Style(
					s.Background(pal.Hover),
					s.Radius(4),
				).PassThrough(true)
			}
		})

		nSer := len(visible)
		for i := range nCats {
			revIdx := nCats - 1 - i
			band := yBand.Band(revIdx)
			bh := band.Hi - band.Lo
			gap := float32(0)
			if nSer > 1 {
				gap = min(bh*0.10, 0.015)
			}
			slotH := (bh - gap*float32(nSer-1)) / float32(nSer)
			for si, ser := range visible {
				val := 0.0
				if i < len(ser.values) {
					val = ser.values[i]
				}
				hiY := band.Hi - float32(si)*(slotH+gap)
				chart.Rect(xLin.Span(0, val), chart.Span{Lo: hiY - slotH, Hi: hiY}).Style(
					s.Background(ser.color),
					s.Radius(0, 3, 3, 0),
				).PassThrough(true)
			}
		}
	}).Key(key).Style(s.Width(s.Fill), s.Height(chartHeight(node, defH)))
}

func renderStackedChart(key string, node visual.Node, visible []resolvedSeries, hoverIdx *ui.Signal[int], pal theme.Palette) {
	x := chart.NewBand(node.Categories...).Padding(0.28, 0.10)
	rawSeries := make([][]float64, len(visible))
	for i, ser := range visible {
		rawSeries[i] = ser.values
	}
	stacked := chart.Stack(rawSeries, chart.StackStandard)
	lo, hi := 0.0, 0.0
	for _, ser := range stacked {
		for _, seg := range ser {
			lo = min(lo, seg.Lo, seg.Hi)
			hi = max(hi, seg.Lo, seg.Hi)
		}
	}
	if lo == hi {
		hi = lo + 1
	}
	y := chart.NewLinear(lo, hi).Nice(4)
	y.Format = func(v float64) string { return formatAxisNumber(node.Prefix, v, node.Unit) }
	yTicks := y.Ticks(4)
	xTicks := sampleTicks(x.Ticks(), 8)
	centers := bandCenters(x)

	chart.Plot(chart.Axes{
		Left:   yTicks,
		Bottom: xTicks,
		Gap:    8,
		Label:  axisTickLabel(pal),
	}, func(area ui.Element) {
		area.Key(key + "-area")
		area.Draw(func(painter *ui.Painter, r ui.Rect) {
			for _, tick := range yTicks {
				py := chart.Y(r, tick.At)
				painter.Line(r.X, py, r.X+r.W, py, 1, pal.Hairline)
			}
		})
		chart.Select(area, chart.Selection{
			Index:    hoverIdx,
			Xs:       func() []float32 { return centers },
			Label:    chartAriaName(node, "Stacked bar chart"),
			Describe: func(i int) string { return describeCategory(node, visible, i) },
		})
		ui.DynamicOn(hoverIdx.Get, func(sel int) {
			if sel >= 0 && sel < len(node.Categories) {
				chart.Rect(x.Band(sel), chart.Span{Lo: 0, Hi: 1}).Style(
					s.Background(pal.Hover),
					s.Radius(4),
				).PassThrough(true)
			}
		})

		for si, serSegs := range stacked {
			col := visible[si].color
			for i, seg := range serSegs {
				if seg.Hi == seg.Lo {
					continue
				}
				rad := s.Radius(0)
				if si == len(stacked)-1 && seg.Hi > 0 {
					rad = s.Radius(3, 3, 0, 0)
				}
				chart.Rect(x.Band(i), y.Span(seg.Lo, seg.Hi)).Style(
					s.Background(col),
					rad,
				).PassThrough(true)
			}
		}
	}).Key(key).Style(s.Width(s.Fill), s.Height(chartHeight(node, 220)))
}

func renderLineOrAreaChart(key string, node visual.Node, visible []resolvedSeries, hoverIdx *ui.Signal[int], pal theme.Palette, filled bool) {
	nCats := len(node.Categories)
	xs := lineXPositions(nCats)
	xTicks := make([]chart.Tick, nCats)
	for i, cat := range node.Categories {
		xTicks[i] = chart.Tick{At: xs[i], Value: float64(i), Label: cat}
	}
	xTicks = sampleTicks(xTicks, 8)

	lo, hi := extentForSeries(visible, filled)
	if !filled && lo >= 0 && lo < hi*0.35 {
		lo = 0
	}
	y := chart.NewLinear(lo, hi).Nice(4)
	y.Format = func(v float64) string { return formatAxisNumber(node.Prefix, v, node.Unit) }
	yTicks := y.Ticks(4)

	ysBySeries := make([][]float32, len(visible))
	for si, ser := range visible {
		ys := make([]float32, nCats)
		for i := range nCats {
			v := 0.0
			if i < len(ser.values) {
				v = ser.values[i]
			}
			ys[i] = y.At(v)
		}
		ysBySeries[si] = ys
	}

	chart.Plot(chart.Axes{
		Left:   yTicks,
		Bottom: xTicks,
		Gap:    8,
		Label:  axisTickLabel(pal),
	}, func(area ui.Element) {
		area.Key(key + "-area")
		area.Draw(func(painter *ui.Painter, r ui.Rect) {
			for _, tick := range yTicks {
				py := chart.Y(r, tick.At)
				painter.Line(r.X, py, r.X+r.W, py, 1, pal.Hairline)
			}
			for si, ser := range visible {
				ys := ysBySeries[si]
				if len(xs) == 1 {
					cx, cy := chart.X(r, xs[0]), chart.Y(r, ys[0])
					painter.Fill(ui.Rect{X: cx - 3.5, Y: cy - 3.5, W: 7, H: 7}, ser.color, 3.5)
					continue
				}
				if filled {
					painter.FillPath(chart.Area(r, xs, nil, ys, chart.CurveMonotone), ser.color.Alpha(0.18))
				}
				painter.StrokePath(chart.Line(r, xs, ys, chart.CurveMonotone), 2, ser.color)
			}
		})

		label := "Line chart"
		if filled {
			label = "Area chart"
		}
		chart.Select(area, chart.Selection{
			Index:    hoverIdx,
			Xs:       func() []float32 { return xs },
			Label:    chartAriaName(node, label),
			Describe: func(i int) string { return describeCategory(node, visible, i) },
		})

		ui.DynamicOn(hoverIdx.Get, func(sel int) {
			if sel < 0 || sel >= nCats {
				return
			}
			chart.RuleX(xs[sel], 1).Style(s.Background(pal.BorderStrong)).PassThrough(true)
			for si, ser := range visible {
				chart.Point(xs[sel], ysBySeries[si][sel], 8, 8).Style(
					s.Radius(4),
					s.Background(ser.color),
					s.BorderWidth(1.5),
					s.BorderColor(pal.Canvas),
				).PassThrough(true)
			}
		})
	}).Key(key).Style(s.Width(s.Fill), s.Height(chartHeight(node, 220)))
}

func renderDonutChart(key string, node visual.Node, visible []resolvedSeries, hoverIdx *ui.Signal[int], pal theme.Palette) {
	vals := visible[0].values
	slices := chart.Pie(vals, 0.025)
	colors := ChartColors(pal)
	total := positiveSum(vals)
	h := chartHeight(node, 188)
	ringSize := min(h, float32(180))

	ui.Row().Key(key).Style(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(theme.Space20),
		s.Wrap(true),
	).Children(func() {
		ring := ui.Box().Key(key+"-ring").Style(
			s.Width(ringSize),
			s.Height(ringSize),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.NoShrink(true),
		)
		ring.Draw(func(painter *ui.Painter, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			baseOuter := min(r.W, r.H)/2 - 6
			inner := baseOuter * 0.60
			sel := hoverIdx.Peek()
			for i, sl := range slices {
				outer := baseOuter
				if i == sel {
					outer += 3
				}
				col := colors[i%len(colors)]
				painter.FillPath(chart.Sector(cx, cy, inner, outer, sl), col)
			}
		})
		ui.Effect(func() {
			_ = hoverIdx.Get()
			ring.Repaint()
		})
		ring.OnPointerMove(func(px, py float32) {
			b := ring.Bounds()
			if b.W <= 0 || b.H <= 0 {
				return
			}
			cx, cy := b.W/2, b.H/2
			outer := min(b.W, b.H)/2 - 2
			inner := outer * 0.54
			if idx, ok := chart.SliceAt(slices, px-cx, py-cy, inner, outer); ok {
				hoverIdx.Set(idx)
			} else {
				hoverIdx.Set(-1)
			}
		})
		ring.OnHover(func(in bool) {
			if !in {
				hoverIdx.Set(-1)
			}
		})
		ring.Children(func() {
			ui.Column().Style(s.Align(s.Center), s.Justify(s.Center)).PassThrough(true).Children(func() {
				theme.Tabular(theme.Title.Apply(ui.Text(func() string {
					if idx := hoverIdx.Get(); idx >= 0 && idx < len(vals) {
						return formatChartValue(node.Prefix, vals[idx], node.Decimals, node.Unit)
					}
					return formatChartValue(node.Prefix, total, node.Decimals, node.Unit)
				}))).Style(s.TextColor(pal.Text))
				theme.Caption.Apply(ui.Text(func() string {
					if idx := hoverIdx.Get(); idx >= 0 && idx < len(node.Categories) {
						return node.Categories[idx]
					}
					return "Total"
				})).Style(s.TextColor(pal.TextMuted))
			})
		})

		ui.Column().Style(s.Grow(1), s.MinWidth(140), s.Gap(theme.Space6)).Children(func() {
			for i, cat := range node.Categories {
				idx := i
				val := 0.0
				if idx < len(vals) {
					val = vals[idx]
				}
				pct := 0.0
				if total > 0 && val > 0 {
					pct = (val / total) * 100
				}
				col := colors[idx%len(colors)]
				row := ui.Row().Key(fmt.Sprintf("%s-item-%d", key, idx)).Style(
					s.Width(s.Fill),
					s.Align(s.Center),
					s.Justify(s.SpaceBetween),
					s.Gap(theme.Space8),
					s.Padding(3, theme.Space6),
					s.Radius(theme.ControlRadius),
					s.Background(func() s.Color {
						if hoverIdx.Get() == idx {
							return pal.Hover
						}
						return s.Transparent
					}),
				)
				row.OnHover(func(in bool) {
					if in {
						hoverIdx.Set(idx)
					} else if hoverIdx.Peek() == idx {
						hoverIdx.Set(-1)
					}
				})
				row.Children(func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8)).Children(func() {
						ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(col), s.NoShrink(true))
						theme.Small.Apply(ui.Text(cat)).Style(s.TextColor(pal.Text))
					})
					theme.Tabular(theme.Small.Apply(ui.Text(fmt.Sprintf(
						"%s  %.0f%%",
						formatChartValue(node.Prefix, val, node.Decimals, node.Unit),
						pct,
					)))).Style(s.TextColor(pal.TextMuted))
				})
			}
		})
	})
}

func resolveVisibleSeries(series []visual.ChartSeries, state map[string]any, pal theme.Palette) []resolvedSeries {
	colors := ChartColors(pal)
	out := make([]resolvedSeries, 0, len(series))
	for i, ser := range series {
		if !visual.EvalCondition(ser.VisibleWhen, state) {
			continue
		}
		col := colors[i%len(colors)]
		if ser.Tone != "" {
			col = ToneColor(pal, ser.Tone)
		}
		out = append(out, resolvedSeries{
			name:   visual.InterpolateText(ser.Name, state),
			values: ser.Values,
			color:  col,
		})
	}
	return out
}

func visibleSeriesMask(series []visual.ChartSeries, state map[string]any) string {
	var b strings.Builder
	b.Grow(len(series))
	for _, ser := range series {
		if visual.EvalCondition(ser.VisibleWhen, state) {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
	}
	return b.String()
}

func extentForSeries(series []resolvedSeries, includeZero bool) (float64, float64) {
	var all []float64
	for _, ser := range series {
		all = append(all, ser.values...)
	}
	lo, hi := chart.Extent(all...)
	if includeZero {
		lo = min(lo, 0)
		hi = max(hi, 0)
	}
	if lo == hi {
		hi = lo + 1
	}
	return lo, hi
}

func bandCenters(b chart.Band) []float32 {
	out := make([]float32, len(b.Labels))
	for i := range b.Labels {
		out[i] = b.At(i)
	}
	return out
}

func lineXPositions(n int) []float32 {
	if n <= 0 {
		return nil
	}
	if n == 1 {
		return []float32{0.5}
	}
	out := make([]float32, n)
	const pad = float32(0.04)
	span := 1 - 2*pad
	for i := range n {
		out[i] = pad + span*float32(i)/float32(n-1)
	}
	return out
}

func sampleTicks(ticks []chart.Tick, maxCount int) []chart.Tick {
	if len(ticks) <= maxCount || maxCount <= 1 {
		return ticks
	}
	step := int(math.Ceil(float64(len(ticks)) / float64(maxCount)))
	out := make([]chart.Tick, 0, maxCount+1)
	for i := 0; i < len(ticks); i += step {
		out = append(out, ticks[i])
	}
	if last := ticks[len(ticks)-1]; out[len(out)-1].At != last.At {
		out = append(out, last)
	}
	return out
}

func axisTickLabel(pal theme.Palette) func(chart.Side, chart.Tick) {
	return func(_ chart.Side, t chart.Tick) {
		theme.Tabular(theme.Caption.Apply(ui.Text(t.Label))).Style(
			s.TextColor(pal.TextFaint),
			s.NoWrap(true),
		)
	}
}

func formatChartValue(prefix string, v float64, decimals int, unit string) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "-"
	}
	if v == 0 {
		v = 0
	}
	var num string
	if decimals > 0 {
		num = strconv.FormatFloat(v, 'f', min(decimals, 6), 64)
	} else if math.Trunc(v) == v && math.Abs(v) < 1e15 {
		num = strconv.FormatInt(int64(v), 10)
	} else {
		num = strconv.FormatFloat(v, 'f', 1, 64)
	}
	if unit != "" {
		if strings.HasPrefix(unit, "%") || strings.HasPrefix(unit, "°") {
			return prefix + num + unit
		}
		return prefix + num + " " + unit
	}
	return prefix + num
}

func formatAxisNumber(prefix string, v float64, unit string) string {
	abs := math.Abs(v)
	var num string
	switch {
	case abs >= 1e9:
		num = trimTrailingZero(strconv.FormatFloat(v/1e9, 'f', 1, 64)) + "B"
	case abs >= 1e6:
		num = trimTrailingZero(strconv.FormatFloat(v/1e6, 'f', 1, 64)) + "M"
	case abs >= 1e4:
		num = trimTrailingZero(strconv.FormatFloat(v/1e3, 'f', 1, 64)) + "k"
	case math.Trunc(v) == v:
		num = strconv.FormatInt(int64(v), 10)
	default:
		num = trimTrailingZero(strconv.FormatFloat(v, 'f', 2, 64))
	}
	if unit == "%" {
		return prefix + num + "%"
	}
	return prefix + num
}

func trimTrailingZero(s string) string {
	if !strings.Contains(s, ".") {
		return s
	}
	s = strings.TrimRight(s, "0")
	return strings.TrimRight(s, ".")
}

func positiveSum(vals []float64) float64 {
	sum := 0.0
	for _, v := range vals {
		if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			sum += v
		}
	}
	return sum
}

func chartAriaName(node visual.Node, fallback string) string {
	if node.Title != "" {
		return node.Title + " plot"
	}
	return fallback
}

func describeCategory(node visual.Node, visible []resolvedSeries, idx int) string {
	if idx < 0 || idx >= len(node.Categories) {
		return ""
	}
	parts := make([]string, 0, len(visible))
	for _, ser := range visible {
		v := 0.0
		if idx < len(ser.values) {
			v = ser.values[idx]
		}
		parts = append(parts, fmt.Sprintf("%s %s", ser.name, formatChartValue(node.Prefix, v, node.Decimals, node.Unit)))
	}
	return node.Categories[idx] + ": " + strings.Join(parts, ", ")
}

// renderSparkline paints a compact inline trend sparkline for stat nodes.
func renderSparkline(key string, points []float64, col s.Color) {
	if len(points) < 2 {
		return
	}
	lo, hi := chart.Extent(points...)
	if lo == hi {
		lo -= 1
		hi += 1
	}
	y := chart.NewLinear(lo, hi)
	xs := lineXPositions(len(points))
	ys := make([]float32, len(points))
	for i, v := range points {
		ys[i] = y.At(v)
	}
	box := ui.Box().Key(key).Style(s.Width(s.Fill), s.Height(28), s.NoShrink(true))
	box.Draw(func(painter *ui.Painter, r ui.Rect) {
		inner := ui.Rect{X: r.X + 1, Y: r.Y + 3, W: max(r.W-2, 1), H: max(r.H-6, 1)}
		painter.FillPath(chart.Area(inner, xs, nil, ys, chart.CurveMonotone), col.Alpha(0.14))
		painter.StrokePath(chart.Line(inner, xs, ys, chart.CurveMonotone), 1.75, col)
	})
}
