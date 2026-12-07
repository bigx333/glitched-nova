package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// The charge of a ButtonDangerCharged: a red glow that fades in on hover
	// with a glitch flicker on the way, and a strike that fires on press. Both
	// ride AnimateTo, so frames come only while a value moves and stop once it
	// settles: a resting or steadily hovered button asks for none.
)

const (
	dangerChargeKey = "danger-charge"
	dangerBurstKey  = "danger-burst"
)

var (
	// dangerChargeAnim drives the hover glitch flicker. PressFade handles
	// the border and glow color transition on its own, including reduced motion.
	dangerChargeAnim = ui.Animation{Duration: MotionFast, Ease: EaseOut}
	// dangerBurstAnim runs the strike. It is linear because fxStrobe reads
	// it as time; under reduced motion it lands at once and draws nothing.
	dangerBurstAnim = ui.Animation{Duration: MotionBase, Ease: ui.Linear}
)

// dangerStrikeCore is the white-hot center of the strike on dark themes.
var dangerStrikeCore = s.Hex("#fff1f1")

// dangerCharge wires ButtonDangerCharged's hover glitch flicker and press
// lightning strike on b and returns the charge animation in [0, 1].
func dangerCharge(b ui.Element, p Palette) *ui.Animated {
	still := ReduceMotion()
	hovered := ui.NewSignal(false)
	pressed := ui.NewSignal(false)

	charge := ui.AnimateTo(func() float32 {
		if hovered.Get() || pressed.Get() {
			return 1
		}
		return 0
	}, dangerChargeAnim)

	burst := ui.NewAnimated(1, dangerBurstAnim)

	b.OnHover(func(in bool) {
		hovered.Set(in)
	})
	b.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				pressed.Set(true)
				burst.Jump(0)
				burst.Set(1)
			}
		case ui.PointerRelease, ui.PointerCancel:
			pressed.Set(false)
		}
	})

	b.Style(
		s.Hover(
			s.BorderColor(p.Danger),
			s.Shadow(s.BoxShadow{Blur: 12, Color: p.Danger.Alpha(0.45)}),
		),
		s.Pressed(
			s.BorderColor(p.Danger),
			s.Shadow(s.BoxShadow{Blur: 12, Color: p.Danger.Alpha(0.45)}),
		),
	)

	ui.Effect(func() {
		_ = charge.Get()
		_ = burst.Get()
		b.Repaint()
	})

	b.DrawOver(func(pt *ui.Painter, r ui.Rect) {
		if still {
			return
		}
		ch := charge.Peek()
		bu := burst.Peek()
		if hovered.Peek() && ch > 0 && ch < 1 {
			drawDangerGlitch(pt, r, p, ch)
		}
		if pressed.Peek() && bu < 1 {
			drawDangerStrike(pt, r, p, bu)
		}
	})
	return charge
}

// drawDangerGlitch draws the flicker of a charge at k in (0, 1): the edge
// splits into two offset red outlines and torn scanlines cross the face.
func drawDangerGlitch(p *ui.Painter, r ui.Rect, pal Palette, k float32) {
	lit := fxStrobe(k)
	if lit <= 0.01 {
		return
	}
	step := int(k * 10)
	dx := (2 + 2*fxHash(step, 0, 80)) * lit
	shifted := r
	shifted.X += dx
	p.Border(shifted, pal.Danger.Alpha(0.85*lit), 1.5, ControlRadius)
	shifted.X = r.X - dx
	p.Border(shifted, pal.DangerInk.Alpha(0.6*lit), 1, ControlRadius)
	for i := range 3 {
		y := r.Y + r.H*fxHash(step, i, 81)
		w := r.W * (0.25 + 0.5*fxHash(step, i, 82))
		x := r.X + (r.W-w)*fxHash(step, i, 83) + (fxHash(step, i, 84)-0.5)*8*lit
		p.Fill(ui.Rect{X: x, Y: y, W: w, H: 1.5}, pal.Danger.Alpha(0.7*lit), 0)
	}
}

// drawDangerStrike draws the press burst at k in [0, 1): a red flash on
// the face, a ring kicked out from the edge and a red lightning strike.
func drawDangerStrike(p *ui.Painter, r ui.Rect, pal Palette, k float32) {
	fade := 1 - k
	p.Fill(r, pal.Danger.Alpha(0.35*fade*fade), ControlRadius)
	grow := 8 * (1 - fade*fade*fade)
	ring := ui.Rect{X: r.X - grow, Y: r.Y - grow, W: r.W + 2*grow, H: r.H + 2*grow}
	p.Border(ring, pal.Danger.Alpha(0.8*fade), 1.5, ControlRadius+grow)
	core := dangerStrikeCore
	if !pal.Dark {
		core = pal.DangerDeep
	}
	drawStrike(p, r.X+r.W/2, r.Y+r.H/2, r.H, k, 5, pal.Danger, core)
}
