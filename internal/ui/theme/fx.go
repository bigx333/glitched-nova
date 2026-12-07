package theme

// Lightning, soft radial glow, and confetti burst pixel effects adapted from
// Glitched's fx.go and MyGo's effort-slider example (MIT License).

import (
	"image"
	"math"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// fxHash returns a deterministic number in [0, 1] for (a, b, c).
func fxHash(a, b, c int) float32 {
	h := uint32(a)*0x9e3779b1 ^ uint32(b)*0x85ebca77 ^ uint32(c)*0xc2b2ae3d
	h ^= h >> 15
	h *= 0x2c1b3c6d
	h ^= h >> 12
	h *= 0x297a2d39
	h ^= h >> 15
	return float32(h&0xffffff) / 0xffffff
}

func fxSmoothstep(lo, hi, x float32) float32 {
	k := min(max((x-lo)/(hi-lo), 0), 1)
	return k * k * (3 - 2*k)
}

// fxStrobe returns the return-stroke flicker intensity at progress k in [0, 1].
func fxStrobe(k float32) float32 {
	pattern := []float32{1, 0.15, 0.9, 0, 0.65, 0.2, 0.4, 0, 0.15, 0}
	i := int(k * float32(len(pattern)))
	if i < 0 || i >= len(pattern) {
		return 0
	}
	return pattern[i]
}

var (
	glowMu      sync.RWMutex
	glowBitmaps = map[int]*ui.Bitmap{}
)

const glowAlphaSteps = 32

// DrawGlowDot draws a soft radial Gaussian glow of color col and opacity alpha,
// radius r DIPs, centered on (cx, cy).
func DrawGlowDot(p *ui.Painter, cx, cy, r float32, col s.Color, alpha float32) {
	if p == nil || r <= 0 || alpha <= 0 {
		return
	}
	step := int(min(alpha, 1)*glowAlphaSteps + 0.5)
	if step <= 0 {
		return
	}
	key := step<<24 | int(col.R)<<16 | int(col.G)<<8 | int(col.B)
	glowMu.RLock()
	bmp := glowBitmaps[key]
	glowMu.RUnlock()
	if bmp == nil {
		const n = 96
		img := image.NewRGBA(image.Rect(0, 0, n, n))
		a := float64(step) / glowAlphaSteps
		for y := range n {
			for x := range n {
				dx, dy := (float64(x)+0.5)/n*2-1, (float64(y)+0.5)/n*2-1
				d2 := dx*dx + dy*dy
				v := a * math.Exp(-d2*4.5) * math.Max(0, 1-d2)
				i := img.PixOffset(x, y)
				img.Pix[i] = uint8(float64(col.R)*v + 0.5)
				img.Pix[i+1] = uint8(float64(col.G)*v + 0.5)
				img.Pix[i+2] = uint8(float64(col.B)*v + 0.5)
				img.Pix[i+3] = uint8(255*v + 0.5)
			}
		}
		created := ui.NewBitmap(img)
		glowMu.Lock()
		if existing := glowBitmaps[key]; existing != nil {
			bmp = existing
		} else {
			glowBitmaps[key] = created
			bmp = created
		}
		glowMu.Unlock()
	}
	p.Image(bmp, ui.Rect{X: cx - r, Y: cy - r, W: 2 * r, H: 2 * r}, ui.FillBox)
}

func drawBoltColored(p *ui.Painter, x, y, angle, length, width float32, seed int, a float32, glow, core s.Color) {
	if a <= 0.02 || length < 3 {
		return
	}
	const segs = 6
	sin, cos := math.Sincos(float64(angle))
	dx, dy := float32(cos), float32(sin)
	step := length / segs
	var path ui.Path
	path.MoveTo(x, y)
	type fork struct{ x, y float32 }
	var forks []fork
	for i := 1; i <= segs; i++ {
		jitter := (fxHash(seed, i, 1) - 0.5) * step * 1.6
		if i == segs {
			jitter *= 0.4
		}
		px := x + dx*step*float32(i) - dy*jitter
		py := y + dy*step*float32(i) + dx*jitter
		path.LineTo(px, py)
		if (i == 2 || i == 4) && fxHash(seed, i, 2) > 0.45 {
			forks = append(forks, fork{px, py})
		}
	}
	p.StrokePath(&path, width*4, glow.Alpha(0.28*a))
	p.StrokePath(&path, width*2, glow.Alpha(0.6*a))
	p.StrokePath(&path, width, core.Alpha(a))
	for j, f := range forks {
		turn := float32(0.7)
		if fxHash(seed, j, 3) > 0.5 {
			turn = -turn
		}
		drawBoltColored(p, f.x, f.y, angle+turn, length*0.45, width*0.7, seed*31+j+7, a*0.8, glow, core)
	}
}

// DrawBoltStrike draws Glitched's strobing lightning strike burst centered on
// (cx, cy) at progress k in (0, 1). Electric blue for Fast, violet-magenta
// plasma with 6 bolts for Superfast (ultrafast == true).
func DrawBoltStrike(p *ui.Painter, cx, cy, size, k float32, ultrafast bool) {
	if p == nil || size <= 0 || k <= 0 || k >= 1 {
		return
	}
	glow, core := BoltGlow, BoltCore
	bolts := 4
	if ultrafast {
		glow, core = UltrafastColor, UltraHot
		bolts = 6
	}
	drawStrike(p, cx, cy, size, k, bolts, glow, core)
}

// drawStrike is DrawBoltStrike in any colors, with bolts bolts.
func drawStrike(p *ui.Painter, cx, cy, size, k float32, bolts int, glow, core s.Color) {
	lit := fxStrobe(k)
	if lit <= 0.01 {
		return
	}
	DrawGlowDot(p, cx, cy, size*2.2, glow, 0.7*lit)
	flicker := int(k * 10)
	for i := range bolts {
		angle := (float32(i)+0.6*fxHash(i, flicker, 9))*2*math.Pi/float32(bolts) + 0.4
		drawBoltColored(p, cx, cy, angle, size*(1.3+0.7*fxHash(i, flicker, 10)), 1.3, i*131+flicker*17, lit, glow, core)
	}
}

var defaultConfettiColors = []s.Color{
	s.Hex("#8b7cf6"),
	s.Hex("#60c3ff"),
	s.Hex("#4ade80"),
	s.Hex("#fbbf24"),
	s.Hex("#ec4899"),
}

// DrawConfettiBurst draws Glitched's eased-out confetti particle burst centered
// on (cx, cy) at progress k in (0, 1), expanding up to radius DIPs.
func DrawConfettiBurst(p *ui.Painter, cx, cy, count, radius, k float32, colors []s.Color) {
	if p == nil || radius <= 0 || k <= 0 || k >= 1 {
		return
	}
	if len(colors) == 0 {
		colors = defaultConfettiColors
	}
	n := int(count)
	if n <= 0 {
		n = 24
	}
	e := float32(1 - math.Pow(float64(1-k), 3))
	alpha := 1 - k*k
	for i := range n {
		angle := (float64(i) + 0.35*float64(fxHash(i, 1, 8))) * 2 * math.Pi / float64(n)
		dist := radius * (0.35 + 0.65*fxHash(i, 1, 9)) * e
		sin, cos := math.Sincos(angle)
		x := cx + dist*float32(cos)
		y := cy + dist*float32(sin) + radius*0.18*k*k
		pw := 2.0 + 1.5*fxHash(i, 2, 11)
		ph := 2.0 + 1.0*fxHash(i, 3, 12)
		p.Fill(ui.Rect{X: x - pw/2, Y: y - ph/2, W: pw, H: ph}, colors[i%len(colors)].Alpha(alpha), 0.75)
	}
}
