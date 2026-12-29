package theme

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// spinnerTurn is the time of one full turn of a Spinner.
	spinnerTurn = 800 * time.Millisecond
	// spinnerSweep is the angle the arc covers, in radians.
	spinnerSweep = 1.8
)

// Spinner renders an arc turning at one speed for as long as it shows.
//
// It draws the shape of plugins/loading's Arc, which counts its turn from the
// moment it is mounted and has no option to start elsewhere. Rows and buttons
// here are rebuilt on hover and on every state update, so that arc jumped back
// to its start each time and, rebuilt often enough, never left it. This one
// takes its angle from the frame's time alone: a spinner mounted anew goes on
// where the last one was, and all spinners turn together.
func Spinner(size float32, color s.Color) ui.Element {
	if size <= 0 {
		size = 14
	}
	if color == (s.Color{}) {
		color = s.Palette.Accent
	}
	var path ui.Path
	return ui.Box().
		BaseStyle(s.Width(size), s.Height(size), s.NoShrink(true)).
		Role(ui.RoleProgress).
		Draw(func(p *ui.Painter, r ui.Rect) {
			angle := 0.0
			if !p.ReduceMotion() {
				angle = spinnerAngle(p.Now())
				p.AnimationFrame()
			}
			drawSpinner(p, r, &path, angle, color)
		})
}

// spinnerAngle returns how far a Spinner has turned at now, in radians.
func spinnerAngle(now time.Time) float64 {
	return float64(now.UnixNano()%int64(spinnerTurn)) / float64(spinnerTurn) * 2 * math.Pi
}

// drawSpinner strokes the arc in r, turned clockwise by angle. The path is the
// same in every frame and the renderer turns it, so its mask is rasterized
// once, at twice the size to stay sharp when turned.
func drawSpinner(p *ui.Painter, r ui.Rect, path *ui.Path, angle float64, color s.Color) {
	const fine = 2
	unit := min(r.W, r.H) / 24
	radius := float64(10 * unit * fine)
	path.Reset()
	const parts = 2
	step := spinnerSweep / parts
	k := 4.0 / 3 * math.Tan(step/4) * radius
	path.MoveTo(float32(radius), 0)
	for i := range parts {
		s0, c0 := math.Sincos(float64(i) * step)
		s1, c1 := math.Sincos(float64(i+1) * step)
		path.CubeTo(
			float32(radius*c0-k*s0), float32(radius*s0+k*c0),
			float32(radius*c1+k*s1), float32(radius*s1-k*c1),
			float32(radius*c1), float32(radius*s1),
		)
	}
	sin, cos := math.Sincos(angle)
	sn, cs := float32(sin)/fine, float32(cos)/fine
	p.Transform(ui.Matrix{A: cs, B: sn, C: -sn, D: cs, X: r.X + r.W/2, Y: r.Y + r.H/2}, func() {
		p.StrokePath(path, 2.5*unit*fine, color)
	})
}
