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
	// pulseTime is the time a PulseDot takes to fade and come back.
	pulseTime = 1800 * time.Millisecond
	// pulseLow is the opacity of a PulseDot at its faintest.
	pulseLow = 0.35
)

// Spinner renders an arc turning at one speed for as long as it shows.
//
// It draws the shape of plugins/loading's Arc, which counts its turn from the
// moment it is mounted and has no option to start elsewhere. Rows and buttons
// here are rebuilt on hover and on every state update, so that arc jumped back
// to its start each time and, rebuilt often enough, never left it. This one
// takes its angle from the frame's time alone: a spinner mounted anew goes on
// where the last one was, and all spinners turn together.
func Spinner[C ColorOrRole](size float32, col C) ui.Element {
	if size <= 0 {
		size = 14
	}
	ink, color := Follow(col)
	if color == (s.Color{}) {
		color = s.Palette.Accent
	}
	var path ui.Path
	el := ui.Box().
		BaseStyle(s.Width(size), s.Height(size), s.NoShrink(true)).
		Role(ui.RoleProgress).
		Draw(func(p *ui.Painter, r ui.Rect) {
			angle := 0.0
			if !p.ReduceMotion() {
				angle = framePhase(p.Now(), spinnerTurn) * 2 * math.Pi
				p.AnimationFrame()
			}
			drawSpinner(p, r, &path, angle, color)
		})
	if ink != nil {
		color = ui.Untrack(ink)
		ui.Watch(ink, func(now, _ s.Color) {
			color = now
			el.Repaint()
		})
	}
	return el
}

// PulseDot renders a Dot that fades and comes back for as long as it shows. Like
// a Spinner, and for the same reason, it goes by the frame's time alone.
func PulseDot(col s.Color) ui.Element {
	return ui.Box().
		BaseStyle(s.Width(dotSize), s.Height(dotSize), s.NoShrink(true)).
		Draw(func(p *ui.Painter, r ui.Rect) {
			opacity := float32(1)
			if !p.ReduceMotion() {
				opacity = pulseOpacity(p.Now())
				p.AnimationFrame()
			}
			p.Fill(r, col.Alpha(opacity), dotSize/2)
		})
}

// pulseOpacity returns the opacity of a PulseDot at now.
func pulseOpacity(now time.Time) float32 {
	faded := 1 - math.Abs(2*framePhase(now, pulseTime)-1)
	return 1 - (1-pulseLow)*EaseInOut(float32(faded))
}

// framePhase returns how much of the current period has passed at now, from 0
// up to 1.
func framePhase(now time.Time, period time.Duration) float64 {
	return float64(now.UnixNano()%int64(period)) / float64(period)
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
