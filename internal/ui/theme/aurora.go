package theme

import (
	_ "embed"
	"math"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

//go:embed aurora.kage
var auroraSource string

type auroraUniforms struct {
	prog      *shader.Shader
	time      shader.Uniform
	scale     shader.Uniform
	intensity shader.Uniform
	ink       shader.Uniform
	parallax  shader.Uniform
	col0      shader.Uniform
	col1      shader.Uniform
	col2      shader.Uniform
	wash      shader.Uniform
	curtainY  shader.Uniform
	curtainW  shader.Uniform
}

var (
	auroraOnce  sync.Once
	auroraState auroraUniforms

	auroraCol0      = s.Hex("#16c79a")
	auroraCol1      = s.Hex("#3b6cff")
	auroraCol2      = s.Hex("#a23bff")
	auroraWashDark  = s.Hex("#261d4a")
	auroraWashLight = s.Hex("#ede8ff")
)

func loadAuroraShader() *auroraUniforms {
	auroraOnce.Do(func() {
		prog, err := shader.Compile("package main\n" + auroraSource)
		if err != nil || prog == nil {
			return
		}
		auroraState = auroraUniforms{
			prog:      prog,
			time:      prog.Uniform("Time"),
			scale:     prog.Uniform("Scale"),
			intensity: prog.Uniform("Intensity"),
			ink:       prog.Uniform("Ink"),
			parallax:  prog.Uniform("Parallax"),
			col0:      prog.Uniform("Col0"),
			col1:      prog.Uniform("Col1"),
			col2:      prog.Uniform("Col2"),
			wash:      prog.Uniform("Wash"),
			curtainY:  prog.Uniform("CurtainY"),
			curtainW:  prog.Uniform("CurtainW"),
		}
	})
	if auroraState.prog == nil {
		return nil
	}
	return &auroraState
}

const (
	auroraSamples         = 64
	auroraScale   float32 = 120.0
	auroraSpeed   float64 = 0.35
)

type auroraFrame struct {
	curtainY [auroraSamples * 4]float32
	curtainW [auroraSamples * 4]float32
}

// foldAuroraTime folds unbounded elapsed seconds into [0, 512] with a continuous
// triangle wave so noise coordinates keep float precision over long sessions.
func foldAuroraTime(t float64) float64 {
	if math.IsNaN(t) || math.IsInf(t, 0) {
		return 0
	}
	u := math.Mod(t/1024.0, 1.0)
	if u < 0 {
		u += 1.0
	}
	if u <= 0.5 {
		return u * 1024.0
	}
	return (1.0 - u) * 1024.0
}

// compute evaluates the 3 aurora curtain height and warp curves across
// auroraSamples horizontal slices, matching Rune's 3-octave rotated fBm curtains.
func (a *auroraFrame) compute(w float32, t float64, still bool, parY float32) {
	if still {
		t = float64(bgStaticPhaseSeconds)
	}
	tt := foldAuroraTime(t * auroraSpeed)
	if w <= 0 {
		w = 1
	}

	for k := range 3 {
		fk := float64(k)
		for i := range auroraSamples {
			x := float64(w) * float64(i) / float64(auroraSamples-1)
			qx := x / float64(auroraScale)
			px := qx*0.55 + tt*(0.25+0.12*fk)
			py := fk*3.1 + tt*0.07

			var sum float32
			amp := float32(0.5)
			for o := range 3 {
				sum += amp * elNoise(px, py, 0, 17+k+o*131)
				nx := 0.8*px - 0.6*py
				ny := 0.6*px + 0.8*py
				px = nx * 2.02
				py = ny * 2.02
				amp *= 0.5
			}

			wv := sum / 0.875
			yk := float32(0.30+0.20*fk) + 0.22*wv + parY*(1.0-0.25*float32(k))
			off := i*4 + k
			a.curtainW[off] = wv
			a.curtainY[off] = yk
		}
	}
}

func drawRuneAuroraEffect(p *ui.Painter, r ui.Rect, pal Palette, t float32, still bool, pointerX, pointerY float32) {
	var parX, parY float32
	if !still && isValidPointer(pointerX, pointerY, r) {
		parX = (pointerX/r.W - 0.5) * 0.08
		parY = (pointerY/r.H - 0.5) * 0.04
	}

	var frame auroraFrame
	frame.compute(r.W, float64(t), still, parY)

	col0 := auroraCol0
	col1 := auroraCol1
	col2 := auroraCol2.Mix(pal.Accent, 0.35)

	if p.Accelerated() {
		if u := loadAuroraShader(); u != nil {
			ink := float32(0)
			intensity := float32(0.58)
			wash := auroraWashDark
			if !pal.Dark {
				ink = 1
				intensity = 0.24
				wash = auroraWashLight
			}

			shaderTime := float32(foldAuroraTime(float64(t) * auroraSpeed))
			if still {
				shaderTime = float32(foldAuroraTime(float64(bgStaticPhaseSeconds) * auroraSpeed))
			}

			v := u.prog.NewValues().
				Float(u.time, shaderTime).
				Float(u.scale, auroraScale).
				Float(u.intensity, intensity).
				Float(u.ink, ink).
				Floats(u.parallax, parX, parY).
				Color(u.col0, col0).
				Color(u.col1, col1).
				Color(u.col2, col2).
				Color(u.wash, wash).
				Floats(u.curtainY, frame.curtainY[:]...).
				Floats(u.curtainW, frame.curtainW[:]...)
			u.prog.Draw(p, r, shader.Options{Values: v})
			return
		}
	}

	// Software fallback (used by non-accelerated painters such as ui.NewTester).
	baseR := min(max(max(r.W, r.H)*0.34, 130), 420)
	curtainCols := [3]s.Color{col0, col1, col2}
	alphaDark := [3]float32{0.105, 0.09, 0.095}
	alphaLight := [3]float32{0.075, 0.065, 0.065}
	const lobes = 5
	for k := range 3 {
		baseAlpha := alphaLight[k]
		if pal.Dark {
			baseAlpha = alphaDark[k]
		}
		for i := range lobes {
			sIdx := i * (auroraSamples - 1) / (lobes - 1)
			u := float32(sIdx) / float32(auroraSamples-1)
			yk := frame.curtainY[sIdx*4+k]
			cx := r.X + u*r.W
			cy := r.Y + yk*r.H
			edge := 1.0 - 0.22*float32(math.Abs(float64(u-0.5))*2)
			rad := baseR * (1.05 - 0.08*float32(k)) * (0.85 + 0.25*edge)
			DrawGlowDot(p, cx, cy, rad, curtainCols[k], baseAlpha*edge)
		}
	}
}
