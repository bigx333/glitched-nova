package theme

import (
	_ "embed"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

//go:embed shimmer.kage
var shimmerSource string

var (
	shimmerOnce  sync.Once
	shimmerProg  *shader.Shader
	shimmerTime  shader.Uniform
	shimmerBase  shader.Uniform
	shimmerShine shader.Uniform
	shimmerStart = time.Now()
)

func loadShimmerShader() (*shader.Shader, shader.Uniform, shader.Uniform, shader.Uniform) {
	shimmerOnce.Do(func() {
		prog, err := shader.Compile("package main\n" + shimmerSource)
		if err != nil || prog == nil {
			return
		}
		shimmerProg = prog
		shimmerTime = prog.Uniform("Time")
		shimmerBase = prog.Uniform("Base")
		shimmerShine = prog.Uniform("Shine")
	})
	return shimmerProg, shimmerTime, shimmerBase, shimmerShine
}

// gpuAccelerated tracks whether the window painted its last frame on a GPU.
// Software/headless renders keep this false so blur-heavy glows and frosted
// backdrop shaders degrade cleanly without vibrancy bleed or CPU churn.
var gpuAccelerated atomic.Bool

// gpuRetry is how often a window that lost its GPU paints a frame. MyGo looks
// for the GPU again only as it shows one, 1 to 30 seconds after it went.
const gpuRetry = 5 * time.Second

// NoteGPU records on root's paint pass whether the active window is GPU-accelerated.
// A window that had a GPU and lost it paints now and then until the GPU is
// back: nothing else may, as the lights rest without one (lightRests). A
// window that never had one asks for nothing.
func NoteGPU(root ui.Element) { noteGPU(root, (*ui.Painter).Accelerated) }

func noteGPU(root ui.Element, accelerated func(*ui.Painter) bool) {
	had := false
	root.Draw(func(p *ui.Painter, _ ui.Rect) {
		on := accelerated(p)
		gpuAccelerated.Store(on)
		had = had || on
		if had && !on {
			p.RepaintAfter(gpuRetry)
		}
	})
}

// AmbientGlow is retained as a zero-size non-interactive no-op so existing
// callers keep clean pure-black dark surfaces (#0c0c0e) and pure-white light
// surfaces without a top gradient wash.
func AmbientGlow(_ s.Color) ui.Element {
	return ui.Box().Style(s.Position(s.Absolute), s.Width(0), s.Height(0)).PassThrough(true)
}

// Frosted styles a floating surface (composer, popover, toast, command palette)
// with Glitched's frosted glass material and crisp hairline rim. On GPU-backed
// dark windows it uses untinted backdrop blur with a 1px border shadow; on
// Light mode and headless/software renders it uses p.Surface + crisp hairline
// border so there is zero vibrancy bleed in tests.
func Frosted(el ui.Element, p Palette) ui.Element {
	if p.Surface == (s.Color{}) {
		p = ui.Untrack(Current)
	}
	if p.Dark && gpuAccelerated.Load() {
		return el.Style(s.Shadow(s.BoxShadow{Spread: 1, Color: p.Border})).Material(glass.Blur{Radius: 18})
	}
	attrs := []s.Attr{
		s.Background(p.Surface),
		s.BorderWidth(HairlineWidth),
		s.BorderColor(p.Border),
	}
	if !p.Dark {
		attrs = append(attrs, s.Shadow(s.BoxShadow{Y: 1, Blur: 3, Color: p.CardShadow}))
	}
	return el.Style(attrs...)
}

const glowTurn = 5 * time.Second

// WorkingGlow draws a fine spectral edge behind the composer controls.
// A draft edit sends a single ripple from the centre to both edges. A
// running turn keeps the light moving even when the draft is untouched.
// Leave DrawOver free for the permission and drag feedback.
func WorkingGlow[V ui.BoolValue](card ui.Element, working V, radius float32, accent s.Color, draft ...func() string) {
	workingGlow(card, working, radius, nil, nil, accent, draft...)
}

// ContourGlow is WorkingGlow along outline, over the ContourSurface of the
// element being built.
func ContourGlow[V ui.BoolValue](working V, outline Contour, accent s.Color, draft ...func() string) {
	workingGlow(contourLayer(), working, 0, outline, nil, accent, draft...)
}

// SpectralEdge keeps the spectral edge of a glow lit between runs.
type SpectralEdge struct {
	// Moving tells whether the light travels along the edge between runs.
	// Where it stops, it holds still and asks for no frames.
	Moving func() bool
	// Focus, from 0 to 1, thickens the edge as the surface takes the focus.
	Focus func() float32
}

// ContourEdge is ContourGlow with its spectral edge always lit, as edge
// says. A run adds the reflection along the base.
func ContourEdge[V ui.BoolValue](working V, outline Contour, edge SpectralEdge, accent s.Color, draft ...func() string) {
	workingGlow(contourLayer(), working, 0, outline, &edge, accent, draft...)
}

const (
	edgeWidth      = 1.3
	edgeFocusWidth = 2
	// edgeSweep is how long the light takes to cross the edge.
	edgeSweep = 4200 * time.Millisecond
	// edgeFPS is enough for so broad a light, at a fraction of the power.
	edgeFPS = 30
)

// workingGlow draws WorkingGlow along outline, or along the card's box
// rounded by radius without one. With edge, the spectral edge stays lit
// between runs.
func workingGlow[V ui.BoolValue](card ui.Element, working V, radius float32, outline Contour, edge *SpectralEdge, accent s.Color, draft ...func() string) {
	c := ui.Current()
	active := c.WindowActive()
	var pulse editPulse
	if len(draft) > 0 {
		pulse.observe(card, draft[0], nil)
	}
	amount := float32(0)
	var follow func() bool
	switch v := any(working).(type) {
	case bool:
		if v {
			amount = 1
		}
	case func() bool:
		follow = v
	case interface{ Get() bool }:
		follow = v.Get
	}
	var fade *ui.Animated
	if follow != nil {
		fade = ui.AnimateTo(func() float32 {
			if follow() {
				return 1
			}
			return 0
		}, ui.Animation{Duration: 280 * time.Millisecond, Ease: Ease})
	}
	var moving bool
	var focus float32
	ui.Effect(func() {
		_ = c.Theme()
		_ = c.Preferences().ReduceMotion
		_ = active.Get()
		if fade != nil {
			amount = fade.Get()
		}
		if edge != nil {
			moving, focus = edge.Moving(), edge.Focus()
		}
		card.Repaint()
	})
	// The light's place advances only while it moves, so that it rests and
	// sets off again where it is.
	var phase float64
	var last time.Time
	card.Draw(func(pt *ui.Painter, r ui.Rect) {
		if min(r.W, r.H) < 4 {
			return
		}
		p := pt.Theme()
		hue := p.Accent
		if hue == (s.Color{}) {
			hue = accent
		}
		wash := func(g ui.LinearGradient) {
			if outline != nil {
				pt.FillPathGradient(outline.Path(pt, r, 0), g)
				return
			}
			pt.FillGradient(r, g, radius)
		}
		// A quiet lip along the top edge keeps the input distinct at rest.
		if len(draft) > 0 {
			wash(ui.LinearGradient{Angle: 180, From: hue.Alpha(0.049), To: hue.Alpha(0), Start: 0.21, End: 0.78})
		}
		var frame pulseFrame
		if pulse.still = lightRests(pt); pulse.still {
			phase = 0
		} else {
			now := pt.Now()
			frame = pulse.at(now)
			if active.Peek() && (moving || amount > 0.001) {
				dt := min(max(now.Sub(last), 0), 100*time.Millisecond)
				phase = math.Mod(phase+2*math.Pi*float64(dt)/float64(edgeSweep), 2*math.Pi)
			}
			last = now
			if active.Peek() {
				switch {
				case frame.active:
					pt.AnimationFrameRate(60)
				case amount > 0.001:
					pt.AnimationFrame()
				case moving:
					pt.AnimationFrameRate(edgeFPS)
				}
			}
		}
		wave := max(frame.amplitude[0], frame.amplitude[1])
		lit := amount
		if edge != nil {
			lit = 1
		}
		if lit+wave < 0.001 {
			return
		}
		colors := spectrum(p.Dark, hue)
		var stops [17]ui.GradientStop
		for i := range stops {
			x := float32(i) / float32(len(stops)-1)
			ridge := float32(0.5 + 0.5*math.Sin(float64(x)*6.28-phase))
			light := frame.light(float32(math.Abs(float64(x-0.5))), 0.05)
			ink := spectralInk(colors, x*0.78+0.06+0.16*ridge)
			if p.Dark {
				ink = ink.Mix(s.RGB(255, 255, 255), 0.23*ridge*ridge+0.14*light)
			}
			stops[i] = ui.GradientStop{At: x, Color: ink.Alpha(min(1, lit*(0.38+0.58*ridge)+0.65*light))}
		}
		width := edgeWidth + (edgeFocusWidth-edgeWidth)*focus
		var path *ui.Path
		if outline != nil {
			path = outline.Path(pt, r, width/2)
		} else {
			path = roundedRectPath(r, radius, width/2)
		}
		pt.StrokePathGradient(path, width, ui.LinearGradient{Angle: 90, Stops: stops[:]})
		// A reflection along the base fades before reaching the controls.
		wash(ui.LinearGradient{Angle: 0, From: hue.Alpha(0.085*amount + 0.035*wave), To: hue.Alpha(0), End: 0.4})
	})
}

func glowAngle(now time.Time) float32 {
	return float32(now.Sub(shimmerStart)%glowTurn) / float32(glowTurn) * 360
}

// roundedRectPath outlines r, rounded by radius, inset by in on every side,
// so a stroke in+in wide covers the band a border that wide would.
func roundedRectPath(r ui.Rect, radius, in float32) *ui.Path {
	x0, y0, x1, y1 := r.X+in, r.Y+in, r.X+r.W-in, r.Y+r.H-in
	if x1 <= x0 || y1 <= y0 {
		return new(ui.Path)
	}
	rad := max(min(max(radius-in, 0), (x1-x0)/2, (y1-y0)/2), 0)
	const kappa = 0.5523 // cubic Bézier control distance for a quarter circle
	d := rad * (1 - kappa)
	path := new(ui.Path)
	path.MoveTo(x0+rad, y0).
		LineTo(x1-rad, y0).
		CubeTo(x1-d, y0, x1, y0+d, x1, y0+rad).
		LineTo(x1, y1-rad).
		CubeTo(x1, y1-d, x1-d, y1, x1-rad, y1).
		LineTo(x0+rad, y1).
		CubeTo(x0+d, y1, x0, y1-d, x0, y1-rad).
		LineTo(x0, y0+rad).
		CubeTo(x0, y0+d, x0+d, y0, x0+rad, y0).
		Close()
	return path
}

// ShimmerText renders a single-line label with Glitched's sweeping highlight
// shader (shimmer.kage) on GPU-accelerated windows, falling back cleanly to
// plain text on headless/software renders or when the shader is unavailable.
func ShimmerText(text string, size float32, base, shine s.Color) ui.Element {
	if size <= 0 {
		size = 13
	}
	box := ui.Box().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Height(size*1.4), s.Overflow(s.Clip))
	box.Label(text).Draw(func(p *ui.Painter, r ui.Rect) {
		bCol, sCol := base, shine
		if bCol == (s.Color{}) || sCol == (s.Color{}) {
			pal := Current()
			if bCol == (s.Color{}) {
				bCol = pal.TextMuted
			}
			if sCol == (s.Color{}) {
				sCol = pal.Text
			}
		}
		shown := fitShimmer(p, text, size, r.W)
		layout := p.ShapeText(shown, s.FontSize(size), 0)
		y := r.Y + (r.H-layout.Height)/2
		prog, uTime, uBase, uShine := loadShimmerShader()
		if !p.Accelerated() || prog == nil {
			p.Text(layout, r.X, y, bCol)
			return
		}
		secs := float32(p.Now().Sub(shimmerStart).Seconds())
		vals := prog.NewValues().
			Float(uTime, secs).
			Color(uBase, bCol).
			Color(uShine, sCol)
		prog.Text(p, r.X, y, shown, size, shader.Options{Values: vals})
		p.AnimationFrame()
	})
	return box
}

// fitShimmer flattens line breaks and truncates text with an ellipsis when it
// exceeds maxW so single-line shimmer labels never paint over sibling controls.
func fitShimmer(p *ui.Painter, text string, size, maxW float32) string {
	if strings.ContainsAny(text, "\r\n") {
		text = strings.Join(strings.FieldsFunc(text, func(r rune) bool { return r == '\r' || r == '\n' }), " ")
	}
	if maxW <= 0 || text == "" {
		return text
	}
	fontStyle := s.FontSize(size)
	if p.ShapeText(text, fontStyle, 0).Width <= maxW {
		return text
	}
	rs := []rune(text)
	lo, hi := 0, len(rs)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if p.ShapeText(string(rs[:mid])+"…", fontStyle, 0).Width <= maxW {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return "…"
	}
	return string(rs[:lo]) + "…"
}

// ProviderTile renders a crisp rounded colored provider badge tile with the
// real white SVG brand mark (Anthropic, OpenAI, Google, xAI) centered inside.
func ProviderTile(providerID string, size float32) ui.Element {
	if size <= 0 {
		size = 20
	}
	bg := LabColor(providerID)
	mark := LabSVG(providerID)
	radius := max(size*0.3, 4)

	return ui.Row().
		Style(
			s.Width(size),
			s.Height(size),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(radius),
			ui.GradientFill(ui.LinearGradient{
				From:  bg.Mix(s.Hex("#ffffff"), 0.12),
				To:    bg.Mix(s.Hex("#000000"), 0.15),
				Angle: 135,
				Oklab: true,
			}),
			s.BorderWidth(0.5),
			s.BorderColor(s.RGBA(255, 255, 255, 0.16)),
			s.NoShrink(true),
		).
		Children(func() {
			ui.Icon(mark).
				Style(s.FontSize(size*0.68), s.TextColor(s.Hex("#ffffff")))
		})
}
