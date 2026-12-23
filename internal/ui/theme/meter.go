package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// RatioMeter draws a finite number of segments alongside exact counts.
// Preserve a visible segment for both sides of a very uneven split.
func RatioMeter(first, second, segments int, a, b Tone) ui.Element {
	segments = max(2, min(segments, 48))
	n := 0
	switch {
	case first > 0 && second > 0:
		n = min(segments-1, max(1, int(0.5+float64(first)*float64(segments)/(float64(first)+float64(second)))))
	case first > 0:
		n = segments
	}
	el := ui.Box().Style(s.Width(float32(segments*4-1)), s.Height(9), s.NoShrink(true))
	c := ui.Current()
	ui.Effect(func() {
		_ = c.Theme()
		el.Repaint()
	})
	return el.Draw(func(pt *ui.Painter, r ui.Rect) {
		p := PaletteFromContext(c)
		left, right := p.Tone(a).Solid, p.Tone(b).Solid
		if b == ToneNeutral {
			right = p.TextMuted.Alpha(0.24)
		}
		for i := range segments {
			ink := left
			if i >= n {
				ink = right
			}
			pt.Fill(ui.Rect{X: r.X + float32(4*i), Y: r.Y, W: 3, H: r.H}, ink, 0.75)
		}
	})
}
