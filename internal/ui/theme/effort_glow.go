package theme

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// EffortSpectrum is the Oklab effort ramp from blue (Low) through violet
// (Medium) and magenta (High) to red (Max).
var EffortSpectrum = []ui.GradientStop{
	{Color: ui.Hex("#2563eb"), At: 0},
	{Color: ui.Hex("#7c3aed"), At: 0.4},
	{Color: ui.Hex("#db2777"), At: 0.72},
	{Color: ui.Hex("#ef4444"), At: 1},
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
func EffortGlow(c *ui.Context, host ui.Element, strength float32, spin, blurred bool, radius float32) {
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
		ui.Box(c).
			Absolute().
			Top(-1).
			Left(-1).
			Right(-1).
			Bottom(-1).
			PassThrough().
			Radius(radius+1).
			Border(l.width, ui.Color{}).
			BorderConicGradient(g).
			Blur(l.blur).
			Opacity(k * l.alpha)
	}
}
