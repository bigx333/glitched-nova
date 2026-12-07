package theme

import (
	_ "embed"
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

// NoteGPU records on root's paint pass whether the active window is GPU-accelerated.
func NoteGPU(root ui.Element) {
	root.Draw(func(p *ui.Painter, _ ui.Rect) {
		gpuAccelerated.Store(p.Accelerated())
	})
}

// AmbientGlow is retained as a zero-size non-interactive no-op so existing
// callers keep clean pure-black dark surfaces (#0c0c0e) and pure-white light
// surfaces without a top gradient wash.
func AmbientGlow(_ s.Color) ui.Element {
	return ui.Box().Style(s.Position(s.Absolute)).Size(0, 0).PassThrough(true)
}

// Frosted styles a floating surface (composer, popover, toast, command palette)
// with Glitched's frosted glass material and crisp hairline rim. On GPU-backed
// dark windows it uses untinted backdrop blur with a 1px border shadow; on
// Light mode and headless/software renders it uses p.Surface + crisp hairline
// border so there is zero vibrancy bleed in tests.
func Frosted(el ui.Element, p Palette) ui.Element {
	if p.Surface == (s.Color{}) {
		p = Current()
	}
	if p.Dark && gpuAccelerated.Load() {
		return el.Material(glass.Blur{Radius: 18}).Shadow(0, 0, 0, 1, p.Border)
	}
	el.Background(p.Surface).Border(HairlineWidth, p.Border)
	if !p.Dark {
		el.Shadow(0, 1, 3, 0, p.CardShadow)
	}
	return el
}

// glowLayers defines Glitched's 3-layer Apple Intelligence-inspired border glow.
var glowLayers = []struct{ width, blur, alpha float32 }{
	{1.5, 0, 0.9},
	{3, 4, 0.6},
	{7, 12, 0.5},
}

var defaultGlowStops = []ui.GradientStop{
	{Color: s.Hex("#8b5cf6"), At: 0},
	{Color: s.Hex("#3b82f6"), At: 0.3},
	{Color: s.Hex("#ec4899"), At: 0.62},
	{Color: s.Hex("#a78bfa"), At: 0.85},
	{Color: s.Hex("#8b5cf6"), At: 1},
}

const glowTurn = 5 * time.Second

func glowStopsForAccent(accent s.Color) []ui.GradientStop {
	if accent == (s.Color{}) || accent == DefaultDarkAccent {
		return defaultGlowStops
	}
	return []ui.GradientStop{
		{Color: accent, At: 0},
		{Color: accent.Mix(s.Hex("#3b82f6"), 0.55), At: 0.3},
		{Color: accent.Mix(s.Hex("#ec4899"), 0.55), At: 0.62},
		{Color: accent.Mix(s.Hex("#ffffff"), 0.28), At: 0.85},
		{Color: accent, At: 1},
	}
}

// WorkingGlow renders Glitched's animated rotating conic-gradient border glow
// around a card while an agent is working. On non-GPU renders it is a no-op;
// when ReduceMotion is enabled it holds still. Returns the fade progress in [0,1].
func WorkingGlow(card ui.Element, working bool, radius float32, accent s.Color) float32 {
	if !gpuAccelerated.Load() {
		return 0
	}
	target := float32(0)
	if working {
		target = 1
	}
	k := card.AnimateTo("working-glow", target, ui.Animation{Duration: 400 * time.Millisecond, Ease: Ease})
	if k < 0.01 {
		return 0
	}
	stops := glowStopsForAccent(accent)
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	for _, l := range glowLayers {
		width := l.width
		// TODO(mygo 1.0): .Opacity(k * l.alpha) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Opacity(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().
			Style(s.Position(s.Absolute), s.Top(-1), s.Left(-1), s.Right(-1), s.Bottom(-1), s.Opacity(k*l.alpha)).PassThrough(true).
			Blur(l.blur).

			// The glow turns at paint time: Painter.AnimationFrame repaints
			// without rebuilding the view, where Context.AnimationFrame would
			// rebuild the whole window every display frame (#87).
			Draw(func(p *ui.Painter, r ui.Rect) {
				if r.W <= width || r.H <= width {
					return
				}
				angle := float32(0)
				if !p.Preferences().ReduceMotion {
					angle = glowAngle(p.Now())
					p.AnimationFrame()
				}
				g := ui.ConicGradient{Stops: stops, Angle: angle, Oklab: true}
				p.StrokePathConicGradient(roundedRectPath(r, radius+1, width/2), width, g)
			})
	}
	return k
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
	if base == (s.Color{}) || shine == (s.Color{}) {
		p := Current()
		if base == (s.Color{}) {
			base = p.TextMuted
		}
		if shine == (s.Color{}) {
			shine = p.Text
		}
	}
	box := ui.Box().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Height(size*1.4), s.Overflow(s.Clip))
	box.Label(text).Draw(func(p *ui.Painter, r ui.Rect) {
		shown := fitShimmer(p, text, size, r.W)
		_, h := p.MeasureText(0, ui.Span{Text: shown, Style: s.FontSize(size)})
		y := r.Y + (r.H-h)/2
		prog, uTime, uBase, uShine := loadShimmerShader()
		if !p.Accelerated() || prog == nil {
			p.Text(r.X, y, shown, size, base)
			return
		}
		secs := float32(p.Now().Sub(shimmerStart).Seconds())
		vals := prog.NewValues().
			Float(uTime, secs).
			Color(uBase, base).
			Color(uShine, shine)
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
	if w, _ := p.MeasureText(0, ui.Span{Text: text, Style: s.FontSize(size)}); w <= maxW {
		return text
	}
	rs := []rune(text)
	lo, hi := 0, len(rs)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if w, _ := p.MeasureText(0, ui.Span{Text: string(rs[:mid]) + "…", Style: s.FontSize(size)}); w <= maxW {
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

	// TODO(mygo 1.0): .LinearGradient(ui.LinearGradient{From: bg.Mix(s.Hex("#ffffff"), 0.12), To: bg.Mix(s.Hex("#000000"), 0.15), Angle: 135, Oklab: true}) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.LinearGradient(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Row().
		Size(size, size).
		Style(s.Align(s.Center), s.Justify(s.Center), s.Radius(radius), ui.GradientFill(ui.LinearGradient{
			From:  bg.Mix(s.Hex("#ffffff"), 0.12),
			To:    bg.Mix(s.Hex("#000000"), 0.15),
			Angle: 135,
			Oklab: true,
		}), s.BorderWidth(0.5), s.BorderColor(s.RGBA(255, 255, 255, 0.16)), s.NoShrink(true)).
		Children(func() {
			ui.Icon(mark).
				Style(s.FontSize(size*0.68), s.TextColor(s.Hex("#ffffff")))
		})
}
