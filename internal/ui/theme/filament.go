package theme

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// FilamentInset keeps the end stops and the metallic thumb inside the hit area.
const FilamentInset = 15

// DrawFilament paints the effort control. Position is in stops, including
// fractional stops during a drag. The light stays keyed to the committed level.
func DrawFilament(p *ui.Painter, r ui.Rect, pal Palette, colors []style.Color, level, hover int, position float32, phase float64) {
	width := r.W - 2*FilamentInset
	if width <= 0 || len(colors) == 0 {
		return
	}
	x, y := r.X+FilamentInset, r.Y+r.H/2
	last := len(colors) - 1
	position = min(max(position, 0), float32(last))
	step := width / float32(max(last, 1))
	at := position * step
	q := float64(at / width)
	tint := colors[level]
	DrawGlowDot(p, x+at, y, 28, tint, .205+.065*float32(math.Sin(phase*2.15)))
	p.Fill(ui.Rect{X: x, Y: y - .65, W: width, H: 1.3}, pal.Text.Alpha(.2), .65)

	if at >= 1 {
		// Terminate the gradient between stops while dragging so the rest of
		// the spectrum stays anchored to the scale.
		stops := make([]ui.GradientStop, 0, len(colors))
		for i, c := range colors {
			if float32(i) >= position {
				c = colors[i-1].Mix(c, position-float32(i-1))
				stops = append(stops, ui.GradientStop{At: 1, Color: c})
				break
			}
			stops = append(stops, ui.GradientStop{At: float32(i) / position, Color: c})
		}
		amplitude := min(1, float64(at)/78) * (.84 + q*.72)
		filamentWaves(p, x, y, at, width, 0, phase, amplitude, stops, pal.Text)
		p.FillGradient(ui.Rect{X: x, Y: y - .55, W: at, H: 1.1}, ui.LinearGradient{Angle: 90, Stops: stops}, .55)
	}
	if width-at >= 1 {
		filamentWaves(p, x+at, y, width-at, width, at, phase, .2+.28*(1-q), nil, pal.TextMuted)
	}

	// Overlap three highlights and fade at both ends to hide the wrap.
	white := style.Hex("#ffffff")
	for j := range 3 {
		u := math.Mod(phase*.155+float64(j)/3, 1)
		dx := float32(u) * width
		fade := float32(math.Sin(math.Pi * u))
		intensity := fade * fade * (.27 + .65*min(max((at-dx+18)/30, 0), 1))
		left, right := max(0, dx-31), min(width, dx+5)
		p.FillGradient(ui.Rect{X: x + left, Y: y - .65, W: right - left, H: 1.3}, ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
			{At: 0, Color: white.Alpha(0)}, {At: .87, Color: white.Alpha(.82 * intensity)}, {At: 1, Color: white.Alpha(0)},
		}}, .65)
		DrawGlowDot(p, x+dx, y, 9, style.Hex("#b0dbff"), .43*intensity)
	}
	for i, c := range colors {
		cx := x + float32(i)*step
		if float32(i) > position+.01 {
			c = pal.TextMuted
		}
		radius := float32(2.35)
		if i == hover {
			radius = 3.35
		}
		p.Fill(filamentDisc(cx, y, 4), pal.Popover, 4)
		p.Fill(filamentDisc(cx, y, radius), c, radius)
	}
	filamentThumb(p, x+at, y, tint, phase)
}

// Each strand converges on both ends of its span. The quieter, unlit span
// keeps moving even when the thumb is at the minimum.
func filamentWaves(p *ui.Painter, x, y, span, width, offset float32, phase, amplitude float64, stops []ui.GradientStop, muted style.Color) {
	samples := int(math.Ceil(float64(span) / 3))
	gradient := func(alpha float32) ui.LinearGradient {
		g := ui.LinearGradient{Angle: 90, Stops: make([]ui.GradientStop, len(stops))}
		for i, s := range stops {
			g.Stops[i] = ui.GradientStop{At: s.At, Color: s.Color.Alpha(alpha)}
		}
		return g
	}
	fine, bright, halo := gradient(.34), gradient(.97), gradient(.105)
	var path ui.Path
	for j := range 17 {
		f := float64(j)/16 - .5
		path.Reset()
		for i := 0; i <= samples; i++ {
			u := float64(i) / float64(samples)
			dx := float32(u) * span
			a := float64((offset + dx) / width)
			envelope := math.Pow(max(0, math.Sin(math.Pi*u)), .66)
			osc := math.Sin(u*(6+float64(span)/39)+f*3.85-phase)*(5.8+3*u) + f*9 +
				math.Sin(6*u+f*3.1+phase*.69)*4.8 + math.Sin(14*a-phase*1.5)*1.6
			if i == 0 {
				path.MoveTo(x, y)
			} else {
				path.LineTo(x+dx, y+float32(amplitude*envelope*osc))
			}
		}
		core := j%8 == 0
		if len(stops) == 0 {
			if core {
				p.StrokePath(&path, 1.08, muted.Alpha(.42))
			} else {
				p.StrokePath(&path, .72, muted.Alpha(.12))
			}
		} else if core {
			p.StrokePathGradient(&path, 4, halo)
			p.StrokePathGradient(&path, 1.08, bright)
		} else {
			p.StrokePathGradient(&path, .72, fine)
		}
	}
}

func filamentDisc(x, y, r float32) ui.Rect {
	return ui.Rect{X: x - r, Y: y - r, W: 2 * r, H: 2 * r}
}

func filamentThumb(p *ui.Painter, x, y float32, tint style.Color, phase float64) {
	white := style.Hex("#ffffff")
	p.Fill(filamentDisc(x, y+1, 12.5), style.Hex("#000000").Alpha(.3), 12.5)
	p.FillConicGradient(filamentDisc(x, y, 12), ui.ConicGradient{
		Angle: 208 + 19*float32(math.Sin(phase*.76)),
		Stops: []ui.GradientStop{
			{At: 0, Color: style.Hex("#73788e")}, {At: .14, Color: style.Hex("#f9fcff")},
			{At: .23, Color: tint}, {At: .32, Color: style.Hex("#ebecfe")},
			{At: .44, Color: style.Hex("#9399b3")}, {At: .63, Color: white},
			{At: .8, Color: tint}, {At: 1, Color: style.Hex("#707991")},
		},
	}, 12)
	p.Fill(filamentDisc(x, y+.6, 9), white.Alpha(.65), 9)
	p.FillRadialGradient(filamentDisc(x, y, 9), ui.RadialGradient{
		Center: ui.Point{X: .38, Y: .08}, Radius: 15, Stops: []ui.GradientStop{
			{At: 0, Color: style.Hex("#6d7288")}, {At: .58, Color: style.Hex("#181822")}, {At: 1, Color: style.Hex("#101019")},
		},
	}, 9)
	DrawGlowDot(p, x, y, 8, tint, .76)
	p.FillGradient(filamentDisc(x, y, 3), ui.LinearGradient{From: tint.Mix(white, .55), To: tint, Angle: 180}, 3)
}
