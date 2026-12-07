package theme

import (
	_ "embed"
	"math"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

// Signature Fast & Superfast (Ultrafast) electric colors from Glitched.
var (
	ElectricBlue   = s.Hex("#60c3ff")
	BoltGlow       = s.Hex("#3b9eff")
	BoltCore       = s.Hex("#e8f7ff")
	BoltCool       = s.Hex("#7a4dff")
	UltrafastColor = s.Hex("#d946ef")
	UltraHot       = s.Hex("#fff5ff")
	UltraCool      = s.Hex("#a21caf")
)

//go:embed electric.kage
var electricSource string

type electricUniforms struct {
	prog      *shader.Shader
	inset     shader.Uniform
	radius    shader.Uniform
	gap       shader.Uniform
	width     shader.Uniform
	glow      shader.Uniform
	count     shader.Uniform
	points    shader.Uniform
	beads     shader.Uniform
	intensity shader.Uniform
	ink       shader.Uniform
	sparkAt   shader.Uniform
	sparkLife shader.Uniform
	sparkWalk shader.Uniform
	tint      shader.Uniform
	hot       shader.Uniform
	cool      shader.Uniform
}

var (
	electricOnce  sync.Once
	electricState electricUniforms
	electricStart = time.Now()
)

func loadElectricShader() *electricUniforms {
	electricOnce.Do(func() {
		prog, err := shader.Compile("package main\n" + electricSource)
		if err != nil || prog == nil {
			return
		}
		electricState = electricUniforms{
			prog:      prog,
			inset:     prog.Uniform("Inset"),
			radius:    prog.Uniform("Radius"),
			gap:       prog.Uniform("Gap"),
			width:     prog.Uniform("Width"),
			glow:      prog.Uniform("Glow"),
			count:     prog.Uniform("Count"),
			points:    prog.Uniform("Points"),
			beads:     prog.Uniform("Beads"),
			intensity: prog.Uniform("Intensity"),
			ink:       prog.Uniform("Ink"),
			sparkAt:   prog.Uniform("SparkAt"),
			sparkLife: prog.Uniform("SparkLife"),
			sparkWalk: prog.Uniform("SparkWalk"),
			tint:      prog.Uniform("Tint"),
			hot:       prog.Uniform("Hot"),
			cool:      prog.Uniform("Cool"),
		}
	})
	if electricState.prog == nil {
		return nil
	}
	return &electricState
}

// Electric shader geometry & animation parameters (DIPs and seconds).
const (
	elAmplitude  = 1.6
	elFrequency  = 3.0
	elOut        = 0.5
	elCore       = 0.5
	elSheath     = 4.0
	elSpeed      = 3.5
	elSparkRate  = 0.7
	elSparkLen   = 18.0 * 0.4
	elBrightness = 0.9
	elMargin     = 14

	elMaxPoints = 128
	elSparks    = 5
	elWalk      = 8

	electricStrikeTime = 450 * time.Millisecond
)

type electricity struct {
	count              int
	points             [elMaxPoints * 4]float32
	beads              float32
	sparkAt, sparkLife [elSparks * 4]float32
	sparkWalk          [elSparks * elWalk]float32
}

func elGauss3(a, b, c int) float32 {
	return (fxHash(a, b, c) + fxHash(a, b, c+100) + fxHash(a, b, c+200) - 1.5) * 2
}

func elNoise(x, y float64, per, seed int) float32 {
	ix, iy := int(math.Floor(x)), int(math.Floor(y))
	fx, fy := float32(x-math.Floor(x)), float32(y-math.Floor(y))
	x0, x1 := ix, ix+1
	if per > 0 {
		x0 = (ix%per + per) % per
		x1 = (x0 + 1) % per
	}
	dot := func(cx, cy int, dx, dy float32) float32 {
		sin, cos := math.Sincos(float64(fxHash(cx, cy, seed)) * 2 * math.Pi)
		return float32(cos)*dx + float32(sin)*dy
	}
	fade := func(f float32) float32 { return f * f * f * (f*(f*6-15) + 10) }
	ux, uy := fade(fx), fade(fy)
	lo := dot(x0, iy, fx, fy) + (dot(x1, iy, fx-1, fy)-dot(x0, iy, fx, fy))*ux
	hi := dot(x0, iy+1, fx, fy-1) + (dot(x1, iy+1, fx-1, fy-1)-dot(x0, iy+1, fx, fy-1))*ux
	return (lo + (hi-lo)*uy) * 1.41421
}

func elWander(x, t float64, cells int) float32 {
	var sum, norm float32
	a := float32(1)
	for o := range 3 {
		sum += a * elNoise(x, t, cells, 60+o*101)
		norm += a
		x, t, cells, a = x*2, t*1.55, cells*2, a/2
	}
	return sum / norm * 1.6
}

func (e *electricity) frame(total float32, t float64, still bool) {
	if still {
		t = 0
	}
	n := elMaxPoints
	e.count = n
	cells := max(int(total*elFrequency/100+0.5), 3)
	sp := elSpeed * 0.35
	var line [elMaxPoints]float32
	for i := range n {
		line[i] = elWander(float64(i)/float64(n)*float64(cells), t*sp, cells) * elAmplitude
	}

	halo := line
	blur := halo
	for range 3 {
		for i := range n {
			blur[i] = (halo[(i+n-1)%n] + halo[i] + halo[(i+1)%n]) / 3
		}
		halo = blur
	}

	cc := max(cells/3, 2)
	for i := range n {
		x := float64(i) / float64(n) * float64(cc)
		c := 0.5 + 0.5*elNoise(x-t*sp*0.08*float64(cc), t*0.35, cc, 44)
		crawl := 0.35 + 0.65*fxSmoothstep(0.2, 0.8, c)
		e.points[i*4], e.points[i*4+1], e.points[i*4+2] = line[i], halo[i], crawl
	}
	e.beads = float32(math.Mod(t*0.07*sp, 1))

	clear(e.sparkAt[:])
	clear(e.sparkLife[:])
	if still {
		return
	}
	for j := range elSparks {
		period := 0.3 + 0.25*float64(fxHash(j, 0, 70))
		tau := t/period + float64(fxHash(j, 1, 70))
		round := int(math.Floor(tau))
		age := (tau - float64(round)) * period
		if fxHash(j, round, 71) > elSparkRate*0.5 {
			continue
		}
		life := 0.15 + 0.1*float64(fxHash(j, round, 72))
		if age > life {
			continue
		}
		length := elSparkLen * (0.6 + 0.6*fxHash(j, round, 73))
		grow := 1 - math.Pow(1-min(age/0.035, 1), 3)
		lit := float64(fxSmoothstep(0, 0.01, float32(age))) * math.Exp(-age/(life*0.4)) * (1 - float64(fxSmoothstep(float32(0.75*life), float32(life), float32(age))))
		f := j * 4
		e.sparkAt[f], e.sparkAt[f+1], e.sparkAt[f+2] = fxHash(j, round, 74)*total, length, float32(grow)
		e.sparkLife[f], e.sparkLife[f+1] = float32(lit), float32(1-age/life)
		acc := float32(0)
		for i := 1; i < elWalk; i++ {
			acc = min(max(acc+elGauss3(j*7919+round, i, 75)*length*0.1, -length*0.3), length*0.3)
			e.sparkWalk[j*elWalk+i] = acc
		}
	}
}

func drawElectricity(p *ui.Painter, u *electricUniforms, r ui.Rect, radius float32, t float64, still bool, a float32, dark bool, ultra bool) {
	w, h := r.W-2*elMargin, r.H-2*elMargin
	if w <= 0 || h <= 0 {
		return
	}
	rad := min(radius, w/2, h/2)
	total := 2*(w+h-4*rad) + 2*math.Pi*rad
	var e electricity
	e.frame(total, t, still)
	v := u.prog.NewValues().
		Float(u.inset, elMargin).Float(u.radius, radius).Float(u.gap, elOut).
		Float(u.width, elCore).Float(u.glow, elSheath).
		Int(u.count, int32(e.count)).Floats(u.points, e.points[:e.count*4]...).
		Float(u.beads, e.beads).Float(u.intensity, a*elBrightness).
		Floats(u.sparkAt, e.sparkAt[:]...).Floats(u.sparkLife, e.sparkLife[:]...).Floats(u.sparkWalk, e.sparkWalk[:]...)
	tint, hot, cool := BoltGlow, BoltCore, BoltCool
	lightHot := s.Hex("#1d6fe0")
	if ultra {
		tint, hot, cool = UltrafastColor, UltraHot, UltraCool
		lightHot = UltraCool
	}
	if dark {
		v.Float(u.ink, 0).Color(u.tint, tint).Color(u.hot, hot).Color(u.cool, cool)
	} else {
		v.Float(u.ink, 1).Color(u.tint, tint).Color(u.hot, lightHot).Color(u.cool, cool)
	}
	u.prog.Draw(p, r, shader.Options{Values: v})
}

// ElectricBorder attaches an absolute PassThrough overlay around its parent
// control drawing Glitched's live electric.kage shader for "fast" (electric
// blue) and "ultrafast" (violet-magenta plasma). It honors ReduceMotion and
// draws a crisp static colored hairline glow when not GPU-accelerated.
func ElectricBorder(speed string, since time.Time, radius float32) ui.Element {
	c := ui.Current()
	mode := strings.ToLower(strings.TrimSpace(speed))
	if mode != "fast" && mode != "ultrafast" {
		return ui.Element{}
	}
	ultra := mode == "ultrafast"
	if radius <= 0 {
		radius = 7
	}
	reduce := c.Preferences().ReduceMotion
	dark := Current().Dark
	m := float32(elMargin - 1)
	return ui.Box().
		Style(s.Position(s.Absolute), s.Top(-m), s.Left(-m), s.Right(-m), s.Bottom(-m)).
		PassThrough(true).
		Draw(func(p *ui.Painter, r ui.Rect) {
			u := loadElectricShader()
			if !p.Accelerated() || u == nil {
				drawStaticElectricBorder(p, r, m, radius, dark, ultra)
				return
			}
			still := reduce
			elapsed := p.Now().Sub(since)
			if since.IsZero() {
				elapsed = p.Now().Sub(electricStart)
			}
			k := float32(1)
			if !since.IsZero() && elapsed >= 0 && elapsed < electricStrikeTime {
				k += 0.6 * fxStrobe(float32(elapsed)/float32(electricStrikeTime))
			}
			seconds := elapsed.Seconds()
			if ultra {
				seconds *= 1.7
				k *= 1.15
			}
			drawElectricity(p, u, r, radius, seconds, still, k, dark, ultra)
			if !still {
				p.AnimationFrame()
			}
		})
}

func drawStaticElectricBorder(p *ui.Painter, r ui.Rect, inset, radius float32, dark, ultra bool) {
	w, h := r.W-2*inset, r.H-2*inset
	if w <= 0 || h <= 0 {
		return
	}
	inner := ui.Rect{X: r.X + inset, Y: r.Y + inset, W: w, H: h}
	glow, core := BoltGlow, ElectricBlue
	if ultra {
		glow, core = UltrafastColor, UltraCool
		if dark {
			core = UltrafastColor
		}
	} else if !dark {
		core = s.Hex("#1d6fe0")
	}
	p.Border(inner, glow.Alpha(0.28), 3, radius+1)
	p.Border(inner, core.Alpha(0.92), 1.25, radius)
}
