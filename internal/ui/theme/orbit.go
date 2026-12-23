package theme

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// OrbitIcon wraps the section symbol in a small polar version of the wave.
// A bend travels around the rim on arrival. The samples settle in place,
// then respond locally to the pointer without moving the symbol.
func OrbitIcon(icon string, size, glyph float32) ui.Element {
	c := ui.Current()
	el := ui.Row().Style(s.Width(size), s.Height(size), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true))
	// Compact states share space with editors, usage monitors and chat.
	// Keep them still until touched so idle panes never wake the window.
	start := time.Time{}
	if size >= 96 {
		start = c.Now()
	}
	active := c.WindowActive()
	var pressure, target float32
	var pointer ui.Point
	var last time.Time
	ui.Effect(func() {
		_ = c.Theme()
		_ = active.Get()
		_ = c.Preferences().ReduceMotion
		el.Repaint()
	})
	el.OnPointerMove(func(x, y float32) {
		pointer = ui.Point{X: x, Y: y}
		if target == 0 {
			start = c.Now()
		}
		target = 1
		el.Repaint()
	}).OnHover(func(over bool) {
		if !over {
			target = 0
			el.Repaint()
		}
	})
	el.Draw(func(pt *ui.Painter, r ui.Rect) {
		t := min(1, pt.Now().Sub(start).Seconds()/3.2)
		if pt.ReduceMotion() {
			t, pressure = 1, 0
		} else if active.Peek() {
			dt := min(0.065, max(0, pt.Now().Sub(last).Seconds()))
			pressure += (target - pressure) * float32(1-math.Exp(-12*dt))
			if t < 1 || math.Abs(float64(pressure-target)) > 0.002 {
				pt.AnimationFrameRate(30)
			}
		}
		last = pt.Now()
		drawOrbit(pt, r, (1-t)*(1-t), pointer, pressure)
	})
	return el.Children(func() { Icon(icon, glyph, s.Palette.Text).PassThrough(true) })
}

func drawOrbit(pt *ui.Painter, r ui.Rect, drift float64, pointer ui.Point, pressure float32) {
	p := pt.Theme()
	ink := spectrum(p.Dark, p.Accent)
	size := min(r.W, r.H)
	mid := size / 2
	x, y := r.X+mid, r.Y+mid
	DrawGlowDot(pt, x, y, mid, p.Accent, 0.16)
	// Each band samples the same rotating function at a slightly
	// different depth. The phase offsets create bright intersections.
	n := int(size * 0.9)
	for i := range n {
		a := 2 * math.Pi * float64(i) / float64(n)
		sin, cos := math.Sincos(a)
		dx, dy := float32(cos), float32(sin)
		mx, my := pointer.X-mid-dx*size*0.34, pointer.Y-mid-dy*size*0.34
		lit := pressure * (1 - fxSmoothstep(0, 0.13, (mx*mx+my*my)/(size*size)))
		col := spectralInk(ink, 0.45+dx*0.38+dy*0.12).Mix(p.Accent, 0.15)
		for j := -3; j <= 3; j++ {
			z := float64(j) / 3
			orb := 0.344 + z*0.044 + 0.045*math.Sin(a*3+z*1.6+drift*5) + 0.026*math.Cos(5*a+drift*3-z)
			radius := size * (float32(orb) + lit*0.043)
			lift := (1-float32(z*z))*0.45 + 0.23 + lit*0.32
			d := size * (0.008 + lift*0.013)
			pt.Fill(ui.Rect{X: x + dx*radius - d/2, Y: y + dy*radius - d/2, W: d, H: d}, col.Alpha(lift), d/2)
		}
	}
	if size >= 96 {
		for _, axis := range []ui.Point{{X: 1}, {X: -1}, {Y: 1}, {Y: -1}} {
			pt.Line(x+axis.X*(mid-4), y+axis.Y*(mid-4), x+axis.X*mid, y+axis.Y*mid, 1, p.TextMuted.Alpha(0.55))
		}
	}
}
