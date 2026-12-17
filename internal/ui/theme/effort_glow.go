package theme

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// EffortSpectrum is the Oklab effort ramp from blue (Low) through violet
// (Medium) and magenta (High) to red (Max).
var EffortSpectrum = []ui.GradientStop{
	{Color: style.Hex("#2563eb"), At: 0},
	{Color: style.Hex("#7c3aed"), At: 0.4},
	{Color: style.Hex("#db2777"), At: 0.72},
	{Color: style.Hex("#ef4444"), At: 1},
}

// EffortColor is the tint of a reasoning effort level, for its chip and its
// slider stop. An unknown level takes the Medium violet.
func EffortColor(effort string, dark bool) style.Color {
	light, night := "#7c3aed", "#b297ff"
	switch effort {
	case "instant":
		light, night = "#0284c7", "#38bdf8"
	case "minimal":
		light, night = "#0369a1", "#61acff"
	case "low":
		light, night = "#2563eb", "#829bff"
	case "high":
		light, night = "#db2777", "#eb94ff"
	case "xhigh":
		light, night = "#e11d48", "#ff8cb6"
	case "max":
		light, night = "#dc2626", "#ff8e72"
	}
	if dark {
		return style.Hex(night)
	}
	return style.Hex(light)
}

// EffortGlowStrength is how strongly a model control glows at a reasoning
// effort: nothing below High, full at Max.
func EffortGlowStrength(effort string) float32 {
	switch effort {
	case "high":
		return 0.55
	case "xhigh":
		return 0.8
	case "max":
		return 1
	}
	return 0
}

// EffortGlow paints the conic effort border around the control being built:
// call it inside the control's children. strength returns the target glow in
// [0, 1] (0 fades out). spin turns the gradient (Max effort) unless reduce
// motion is on. blurred adds the soft glow layers, for GPU painters.
func EffortGlow(_ ui.Element, strength func() float32, spin func() bool, blurred bool, radius float32) {
	k := ui.AnimateTo(func() float32 {
		if strength == nil {
			return 0
		}
		return strength()
	}, ui.Animation{Duration: 250 * time.Millisecond, Ease: EaseOut})
	s := EffortSpectrum
	stops := []ui.GradientStop{
		{Color: s[1].Color, At: 0},
		{Color: s[2].Color, At: 0.35},
		{Color: s[3].Color, At: 0.65},
		{Color: s[1].Color, At: 1},
	}
	layers := []struct{ width, blur, alpha float32 }{
		{1, 0, 0.9},
		{2.5, 3, 0.6},
		{5, 9, 0.45},
	}
	if !blurred {
		layers = layers[:1]
	}
	ui.Show(func() bool { return k.Get() >= 0.01 }, func() {
		for _, l := range layers {
			layer := l
			ui.Box().
				Style(
					style.Position(style.Absolute),
					style.Top(0),
					style.Left(0),
					style.Right(0),
					style.Bottom(0),
					style.Blur(layer.blur),
					style.Opacity(func() float32 { return k.Get() * layer.alpha }),
				).
				PassThrough(true).
				Draw(func(p *ui.Painter, r ui.Rect) {
					if r.W <= layer.width || r.H <= layer.width {
						return
					}
					angle := float32(0)
					if spin != nil && spin() && !p.Preferences().ReduceMotion {
						angle = glowAngle(p.Now()) * (float32(glowTurn.Seconds()) / 4.0)
						p.AnimationFrame()
					}
					g := ui.ConicGradient{Stops: stops, Angle: angle, Oklab: true}
					p.StrokePathConicGradient(roundedRectPath(r, radius, layer.width/2), layer.width, g)
				})
		}
	})
}

const zapStrikeTime = 450 * time.Millisecond

// ZapIcon draws the speed bolt. With strike, a filled bolt flashes a
// lightning strike for a moment after changedAt, unless reduce motion is on.
func ZapIcon(key string, size float32, ultra, filled bool, col style.Color, changedAt time.Time, strike bool) ui.Element {
	c := ui.Current()
	box := ui.Box().Key(key).
		Style(
			style.Width(size+1),
			style.Height(size+1),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.NoShrink(true),
		).
		Children(func() {
			ui.Icon(ZapSVG(filled)).Style(style.Width(size), style.Height(size), style.TextColor(col))
		})
	if strike && filled && !changedAt.IsZero() && c != nil && c.Now().Sub(changedAt) < zapStrikeTime {
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if p.Preferences().ReduceMotion {
				return
			}
			since := p.Now().Sub(changedAt)
			if since < 0 || since >= zapStrikeTime {
				return
			}
			DrawBoltStrike(p, r.X+r.W/2, r.Y+r.H/2, size, float32(since)/float32(zapStrikeTime), ultra)
			p.AnimationFrame()
		})
	}
	return box
}
