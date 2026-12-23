package theme

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Activity uses five columns of a dot matrix. Each column has a different
// phase, so the peaks travel across the display during an active run.
// Inactive columns sit on the centre line. Width never changes with state.
func Activity(size float32, running bool) ui.Element {
	c := ui.Current()
	active := c.WindowActive()
	el := ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true)).PassThrough(true)
	ui.Effect(func() {
		_ = active.Get()
		_ = c.Theme()
		_ = c.Preferences().ReduceMotion
		el.Repaint()
	})
	return el.Draw(func(pt *ui.Painter, r ui.Rect) {
		moving := running && active.Peek() && !pt.ReduceMotion()
		var phase float64
		if moving {
			phase = float64(pt.Now().UnixMilli()%1600) * (2 * math.Pi / 1600)
			pt.AnimationFrameRate(24)
		}
		pal := pt.Theme()
		step := size / 5
		diameter := step * 0.72
		cols := spectrum(pal.Dark, pal.Accent)
		for x := range 5 {
			peak := 0
			if running {
				peak = int(1.45 + 1.15*math.Sin(float64(x)*1.41-phase))
			}
			col := spectralInk(cols, 0.15+float32(x)*0.14)
			for y := -2; y <= 2; y++ {
				ink := pal.TextMuted.Alpha(0.2)
				if y >= -peak && y <= peak {
					ink = col
				}
				pt.Fill(ui.Rect{
					X: r.X + (float32(x)+0.5)*step - diameter/2,
					Y: r.Y + (float32(y)+2.5)*step - diameter/2,
					W: diameter, H: diameter,
				}, ink, diameter/2)
			}
		}
	})
}

// Lamp is a steady indicator. The small collar keeps a single pixel of
// radiance visible on dark surfaces without pulsing at rest.
func Lamp(col s.Color) ui.Element {
	return ui.Box().Style(s.Width(7), s.Height(7), s.NoShrink(true), s.Radius(4), s.Background(col),
		s.Shadow(s.BoxShadow{Spread: 2, Color: col.Alpha(0.12)}, s.BoxShadow{Blur: 7, Color: col.Alpha(0.18)}))
}
