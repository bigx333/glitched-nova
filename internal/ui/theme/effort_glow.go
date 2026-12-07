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
	light, night := "#7c3aed", "#a78bfa"
	switch effort {
	case "instant":
		light, night = "#0284c7", "#38bdf8"
	case "minimal", "low":
		light, night = "#2563eb", "#60a5fa"
	case "high":
		light, night = "#db2777", "#f472b6"
	case "xhigh":
		light, night = "#e11d48", "#fb7185"
	case "max":
		light, night = "#dc2626", "#f87171"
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
// call it inside the control's children. host carries the fade and the turn;
// strength 0 fades the border out. spin turns the gradient (Max effort) unless
// reduce motion is on. blurred adds the soft glow layers, for GPU painters.
func EffortGlow(host ui.Element, strength float32, spin, blurred bool, radius float32) {
	c := ui.Current()
	k := host.AnimateTo("effort-glow", strength, ui.Animation{Duration: 250 * time.Millisecond, Ease: EaseOut})
	if k < 0.01 {
		return
	}
	s := EffortSpectrum
	angle := float32(0)
	if spin && !c.Preferences().ReduceMotion {
		angle = host.Loop("effort-turn", 4*time.Second, ui.Linear) * 360
	}
	g := ui.ConicGradient{Stops: []ui.GradientStop{
		{Color: s[1].Color, At: 0},
		{Color: s[2].Color, At: 0.35},
		{Color: s[3].Color, At: 0.65},
		{Color: s[1].Color, At: 1},
	}, Angle: angle, Oklab: true}
	layers := []struct{ width, blur, alpha float32 }{
		{1, 0, 0.9},
		{2.5, 3, 0.6},
		{5, 9, 0.45},
	}
	if !blurred {
		layers = layers[:1]
	}
	for _, l := range layers {
		// TODO(mygo 1.0): .Border(l.width) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Opacity(k * l.alpha) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Opacity(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): a border's gradient is an attribute in 1.0 (ui.BorderGradient(ui.ConicGradient{…}))
		ui.Box().
			Style(style.Position(style.Absolute), style.Top(-1), style.Left(-1), style.Right(-1), style.Bottom(-1), style.Radius(radius+1), style.BorderWidth(l.width), style.BorderColor(style.Transparent), style.Opacity(k*l.alpha)).PassThrough(true).
			BorderConicGradient(g).
			Blur(l.blur)

	}
}

const zapStrikeTime = 450 * time.Millisecond

// ZapIcon draws the speed bolt. With strike, a filled bolt flashes a
// lightning strike for a moment after changedAt, unless reduce motion is on.
func ZapIcon(key string, size float32, ultra, filled bool, col style.Color, changedAt time.Time, strike bool) ui.Element {
	c := ui.Current()
	box := ui.Box().Key(key).
		Size(size+1, size+1).
		Style(style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Children(func() {
			ui.Icon(ZapSVG(filled)).Size(size, size).Style(style.TextColor(col))
		})
	if strike && filled && !c.Preferences().ReduceMotion && !changedAt.IsZero() && c.Now().Sub(changedAt) < zapStrikeTime {
		box.DrawOver(func(p *ui.Painter, r ui.Rect) {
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
