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

// WorkingSign says that an agent works, for both apps: Activity and title with
// Glitched's sweeping highlight, or still where motion is reduced, then detail,
// unless it is nil. It takes what its row leaves.
func WorkingSign(title string, detail func() string, size float32) ui.Element {
	c := ui.Current()
	return ui.Row().Style(s.Align(s.Center), s.Gap(Space8), s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
		Activity(16, true)
		ui.Box().Style(s.Shrink(1), s.MinWidth(0)).Children(func() {
			ui.Show(func() bool { return c.Preferences().ReduceMotion }, func() {
				stillTitle(title, size)
			}, func() {
				stillTitle(title, size).Style(s.Opacity(0)) // It is as wide as the one over it.
				ShimmerText(title, size, s.Color{}, s.Color{}).Label("").Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0), s.Height(s.Auto))
			})
		})
		if detail != nil {
			Tabular(ui.Text(detail)).Style(s.FontSize(size), s.TextColor(func() s.Color { return Current().TextFaint }), s.SingleLine(true), s.MaxWidth(s.Percent(60)), s.MinWidth(0))
		}
	})
}

// WaitingSign is WorkingSign of an agent that waits: it stands still.
func WaitingSign(title string, size float32) ui.Element {
	return ui.Row().Style(s.Align(s.Center), s.Gap(Space8), s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
		Activity(16, false)
		stillTitle(title, size)
	})
}

func stillTitle(title string, size float32) ui.Element {
	return ui.Text(title).Style(s.FontSize(size), s.TextColor(func() s.Color { return Current().TextMuted }), s.SingleLine(true), s.Grow(1), s.Shrink(1), s.MinWidth(0))
}

// Lamp is a steady indicator. The small collar keeps a single pixel of
// radiance visible on dark surfaces without pulsing at rest.
func Lamp(col s.Color) ui.Element {
	return ui.Box().Style(s.Width(7), s.Height(7), s.NoShrink(true), s.Radius(4), s.Background(col),
		s.Shadow(s.BoxShadow{Spread: 2, Color: col.Alpha(0.12)}, s.BoxShadow{Blur: 7, Color: col.Alpha(0.18)}))
}
