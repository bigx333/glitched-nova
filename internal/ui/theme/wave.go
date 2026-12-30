package theme

import (
	_ "embed"
	"image"
	"math"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

//go:embed wave.kage
var waveSource string

var waveProgram = sync.OnceValue(func() *shader.Shader {
	prog, _ := shader.Compile("package main\n" + waveSource)
	return prog
})

// spectrum follows the iridescent cut through the app icon. The fold at
// the centre picks up the chosen accent. On paper use dye instead of light.
func spectrum(dark bool, accent s.Color) [5]s.Color {
	if dark {
		return [5]s.Color{s.Hex("#49eddc"), s.Hex("#45abff"), s.Hex("#ae75ff").Mix(accent, 0.42), s.Hex("#ff58ad"), s.Hex("#ff7633")}
	}
	return [5]s.Color{s.Hex("#009d94"), s.Hex("#007add"), s.Hex("#6931de").Mix(accent, 0.35), s.Hex("#d32293"), s.Hex("#ea4c18")}
}

func spectralInk(cols [5]s.Color, x float32) s.Color {
	at := min(max(4*x, 0), 4)
	i := min(int(at), 3)
	return cols[i].Mix(cols[i+1], at-float32(i))
}

// By halfway the centre is clear for another edit. Keep the outgoing
// ripple alive so it can fade at the edges without snapping back.
const rippleDuration = 680 * time.Millisecond

type ripple struct {
	start    time.Time
	strength float32
}

type editPulse struct {
	still    bool // Edits show nothing.
	lastEdit time.Time
	ripples  [2]ripple // newest first
}

func (p *editPulse) observe(el ui.Element, edits func() string, wake func(time.Time)) {
	if edits == nil {
		return
	}
	c := ui.Current()
	initial := true
	ui.Watch(edits, func(_, _ string) {
		if initial { // A restored draft isn't a keystroke.
			initial = false
			return
		}
		if c.Preferences().ReduceMotion || p.still {
			return
		}
		now := c.Now()
		if wake != nil {
			wake(now)
		}
		if p.trigger(now) {
			el.Repaint()
		}
	})
}

func (p *editPulse) trigger(now time.Time) bool {
	gap := now.Sub(p.lastEdit)
	p.lastEdit = now
	if now.Sub(p.ripples[0].start) < rippleDuration/2 {
		return false
	}
	// Give a new phrase a clear accent. Steady typing gets softer echoes.
	strength := 0.5 + 0.5*fxSmoothstep(0.12, 0.36, float32(gap.Seconds()))
	p.ripples[1] = p.ripples[0]
	p.ripples[0] = ripple{start: now, strength: strength}
	return true
}

// Resolve the timing once per frame, shared by the ribbon and composer.
type pulseFrame struct {
	active    bool
	radius    [2]float32
	amplitude [2]float32
}

func (p *editPulse) at(now time.Time) (frame pulseFrame) {
	for i, r := range p.ripples {
		elapsed := now.Sub(r.start)
		if r.start.IsZero() || elapsed >= rippleDuration {
			break
		}
		t := max(0, float32(elapsed)/float32(rippleDuration))
		frame.active = true
		// A quick lift, then a gentle deceleration as the light disperses.
		frame.radius[i] = t * (0.66 - 0.12*t)
		frame.amplitude[i] = r.strength * fxSmoothstep(0, 0.09, t) * (1 - fxSmoothstep(0.09, 1, t))
	}
	return frame
}

func (f pulseFrame) light(distance, widthSquared float32) float32 {
	var light float32
	for i, amplitude := range f.amplitude {
		d := distance - f.radius[i]
		light += (1 - light) * amplitude * (1 - fxSmoothstep(0, widthSquared, d*d))
	}
	return light
}

// A single sheet of samples in perspective. Time, the last edit and the
// pointer are local to this view. No timer runs outside the paint cycle.
type wave struct {
	last, wake      time.Time
	edit            editPulse
	phase           float64
	over, resting   bool
	target, pointer ui.Point
	pressure        float32
	dots            shader.Instances
	highlights      []ui.Point
}

// lightNeedsGPU keeps the wave and the light of the glows still in windows drawn
// on the CPU. There a frame can take longer than the time to the next one, so
// that light that always moves would leave no time for anything else.
var lightNeedsGPU = true

// MoveLightOnCPUForTest lets that light move in a Tester, which has no GPU,
// until restore.
func MoveLightOnCPUForTest() (restore func()) {
	lightNeedsGPU = false
	return func() { lightNeedsGPU = true }
}

// lightRests reports whether light that only decorates stands still.
func lightRests(pt *ui.Painter) bool {
	return pt.ReduceMotion() || lightNeedsGPU && !pt.Accelerated()
}

// Wave draws the New thread surface. The sample mesh is shared by the
// accelerated and software renderers. Input is observed, never intercepted.
func Wave(key string, edits func() string, _ func() bool) ui.Element {
	c := ui.Current()
	el := ui.Box().Key(key)
	w := &wave{wake: c.Now()}
	// Behind another app it rests, and goes on from where it stood.
	active := c.WindowActive()
	ui.Effect(func() {
		w.resting = !active.Get()
		_ = c.Theme()
		_ = c.Preferences().ReduceMotion
		el.Repaint()
	})
	w.edit.observe(el, edits, func(t time.Time) { w.wake = t })
	return el.OnPointerMove(func(x, y float32) {
		if w.edit.still {
			return
		}
		w.target = ui.Point{X: x, Y: y}
		if !w.over && w.pressure < 0.01 {
			w.pointer = w.target
		}
		w.over = true
		w.wake = c.Now()
		el.Repaint()
	}).OnHover(func(in bool) {
		if !in && w.over {
			w.over = false
			el.Repaint()
		}
	}).Draw(func(pt *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		w.paint(pt, r)
	})
}

func (w *wave) paint(pt *ui.Painter, r ui.Rect) {
	now := pt.Now()
	dt := min(max(now.Sub(w.last).Seconds(), 0), 0.06)
	w.last = now
	elapsed := float32(now.Sub(w.wake).Seconds())
	var pulse pulseFrame
	w.edit.still = lightRests(pt)
	if w.edit.still {
		w.phase, w.pressure, w.over = 0, 0, false
	} else if !w.resting {
		pulse = w.edit.at(now)
		w.phase += dt * 0.58
		want := float32(0)
		if w.over {
			want = 1
		}
		ease := 1 - float32(math.Exp(-dt*10))
		w.pressure += (want - w.pressure) * ease
		w.pointer.X += (w.target.X - w.pointer.X) * ease
		w.pointer.Y += (w.target.Y - w.pointer.Y) * ease
		if (w.pressure > 0.003 && w.pressure < 0.997) || pulse.active || (w.over && elapsed < 0.6) {
			pt.AnimationFrameRate(60)
		} else {
			pt.AnimationFrameRate(30)
		}
	}

	pal := pt.Theme()
	colors := spectrum(pal.Dark, pal.Accent)
	w.sample(r, colors, pulse, pal.Dark)
	w.bloom(pt, r, colors, pal.Dark)
	w.axis(pt, r, colors)
	if pt.Accelerated() {
		if prog := waveProgram(); prog != nil {
			prog.DrawInstances(pt, w.dots, shader.Options{})
			return
		}
	}
	w.software(pt, r)
}

// Sample in depth order. Parts of a fold seen edge-on gather light just
// from the increase in density. Varying the phase across the depth of the
// sheet lets the folds open and close without the points changing places.
func (w *wave) sample(r ui.Rect, colors [5]s.Color, pulse pulseFrame, dark bool) {
	d := &w.dots
	d.Rects, d.Data, d.Stride = d.Rects[:0], d.Data[:0], 4
	t := w.phase
	nx := min(372, max(60, int(r.W/3.1)))
	nz := min(72, max(24, int(r.H/2.65)))
	w.highlights = w.highlights[:0]
	spacing := max(1, int(r.H*0.06))
	cross := 0.92 * math.Sin(t*0.73)
	phase := 0.48 * math.Sin(0.91*t)

	for j := 0; j <= nz; j++ {
		z := float64(j)*2/float64(nz) - 1
		depth := float32(1 - z*z)
		tilt := math.Sin(z*2.6 + t*0.71)
		for i := 0; i <= nx; i++ {
			u := float64(i) / float64(nx)
			aperture := math.Sin(u * math.Pi)
			x := u + aperture*(0.045*z+0.025*tilt+0.013*math.Sin(14*u+z*2.1+t))
			a := math.Sin(14*u - 0.64 + z*1.4 + phase)
			b := math.Sin(23*u + 0.3 - 2.2*z + cross)
			c := math.Cos(8*u + z*2 + 0.38*t)
			y := 0.5 + aperture*(0.20*a+0.098*b+0.055*c+0.145*z)
			px, py := float32(x)*r.W, float32(y)*r.H
			light := float32(0)
			if w.pressure > 0.001 {
				dx, dy := w.pointer.X-px, w.pointer.Y-py
				dist := (dx*dx + dy*dy) / (r.H * r.H)
				light = w.pressure * (1 - fxSmoothstep(0, 0.65, dist))
				py += dy * light * (0.15 + 0.2*depth)
				px += dx * light * 0.08
			}
			if pulse.active {
				lift := pulse.light(float32(math.Abs(x-0.5)), 0.025)
				py -= lift * r.H * 0.07 * depth
				light += lift * 0.65
			}
			if j == nz/2 && i%spacing == 0 {
				w.highlights = append(w.highlights, ui.Point{X: px, Y: py})
			}
			glint := float32(0.5 + 0.5*math.Sin(18*u+2*z-t*1.7))
			lift := glint*glint*glint*depth + light
			col := spectralInk(colors, float32(x*1.3-0.15+z*0.05+0.045*tilt))
			if dark {
				col = col.Mix(s.RGB(255, 255, 255), 0.53*lift)
			}
			edge := fxSmoothstep(0, 0.68, float32(aperture))
			alpha := edge * (0.29 + 0.47*depth + 0.28*lift) * (0.68 + 0.32*fxHash(i, j, 27))
			radius := 2.32 + 0.57*float32(z) + 0.7*lift
			// Loose samples drift out of the plane. Their seeds belong to
			// the mesh, so no speck flickers between successive frames.
			if dust := fxHash(i, j, 37); dust < 0.087 {
				scatter := (1 - dust/0.087)
				py += (fxHash(i, j, 16) - 0.5) * r.H * scatter
				px += (fxHash(i, j, 13) - 0.5) * r.W * scatter * 0.07
				radius *= 0.55 + 0.7*fxHash(i, j, 55)
				alpha *= 0.56
			}
			alpha *= fxSmoothstep(0, 0.12, min(py, r.H-py)/r.H)
			if alpha > 0.01 {
				d.Rects = append(d.Rects, ui.Rect{X: r.X + px - radius, Y: r.Y + py - radius, W: radius * 2, H: radius * 2})
				d.Data = append(d.Data, float32(col.R)/255, float32(col.G)/255, float32(col.B)/255, min(alpha, 1))
			}
		}
	}
}

// Reflected light from a sparse row of the sheet. A palette change or
// a bend in the wave moves the pools of light with their source.
func (w *wave) bloom(pt *ui.Painter, r ui.Rect, colors [5]s.Color, dark bool) {
	amount := float32(0.135)
	if !dark {
		amount = 0.062
	}
	for _, dot := range w.highlights {
		u := dot.X / r.W
		col := spectralInk(colors, u*1.28-0.14)
		alpha := amount * fxSmoothstep(0, 0.24, min(u, 1-u))
		rad := min(r.H*0.44, 112)
		pt.FillRadialGradient(ui.Rect{X: r.X + dot.X - rad, Y: r.Y + dot.Y - rad, W: 2 * rad, H: 2 * rad}, ui.RadialGradient{
			Radius: rad, Stops: []ui.GradientStop{{Color: col.Alpha(alpha)}, {At: 0.44, Color: col.Alpha(alpha * 0.32)}, {At: 1, Color: col.Alpha(0)}},
		}, 0)
	}
}

// The zero line stays put as the sheet bends. Its marks pick up light
// under the pointer and return to their original value on exit.
func (w *wave) axis(pt *ui.Painter, r ui.Rect, colors [5]s.Color) {
	if r.W < 400 {
		return
	}
	n := int(r.W / 12)
	for i := 0; i <= n; i++ {
		u := float32(i) / float32(n)
		x, y := r.X+r.W*u, r.Y+r.H/2
		lit := w.pressure * (1 - fxSmoothstep(0, 95, float32(math.Abs(float64(w.pointer.X-r.W*u)))))
		ink := pt.Theme().TextMuted.Mix(spectralInk(colors, u), lit)
		if i == 0 || i == n {
			ink = ink.Alpha(0.65 + 0.35*lit)
			pt.Line(x-3, y, x+3, y, 1, ink)
			pt.Line(x, y-3, x, y+3, 1, ink)
			continue
		}
		h := float32(1)
		if i%5 == 0 {
			h = 3
		}
		h += lit * 3
		pt.Fill(ui.Rect{X: x - 0.5, Y: y - h/2, W: 1, H: h}, ink.Alpha(0.27+0.62*lit), 0.5)
	}
}

// Rasterize the same samples directly when there is no GPU. Interpreting
// the fragment shader for thousands of overlapping instances is expensive.
func (w *wave) software(pt *ui.Painter, r ui.Rect) {
	scale := min(pt.Scale(), 2)
	size := image.Rect(0, 0, int(r.W*scale+0.5), int(r.H*scale+0.5))
	if size.Empty() {
		return
	}
	canvas := image.NewRGBA(size)
	for i, rect := range w.dots.Rects {
		c := w.dots.Data[i*4 : i*4+4]
		rad := rect.W * scale / 2
		x0 := (rect.X-r.X)*scale + rad - 0.5
		y0 := (rect.Y-r.Y)*scale + rad - 0.5
		xMin, xMax := max(int(x0-rad), 0), min(int(x0+rad)+1, size.Max.X)
		yMin, yMax := max(int(y0-rad), 0), min(int(y0+rad)+1, size.Max.Y)
		for y := yMin; y < yMax; y++ {
			dy := (float32(y) - y0) / rad
			for x := xMin; x < xMax; x++ {
				dx := (float32(x) - x0) / rad
				r2 := dx*dx + dy*dy
				if r2 > 1 {
					continue
				}
				halo := 1 - r2
				a := c[3] * min(1, (1-fxSmoothstep(0.012, 0.12, r2))+0.16*halo*halo*halo)
				n := y*canvas.Stride + x*4
				v := canvas.Pix[n : n+4]
				for k := range 3 {
					v[k] = uint8(float32(v[k])*(1-a) + 255*c[k]*a + 0.5)
				}
				v[3] = uint8(float32(v[3])*(1-a) + 255*a + 0.5)
			}
		}
	}
	pt.Image(ui.NewBitmap(canvas), r, ui.FillBox)
}
