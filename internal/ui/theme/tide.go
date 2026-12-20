package theme

import (
	_ "embed"
	"math"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"
)

//go:embed tide.kage
var tideSource string

var tideProgram = sync.OnceValues(func() (*shader.Shader, error) {
	return shader.Compile("package main\n" + tideSource)
})

// TideLight lives with a single composer. Typing only changes luminance.
// Keep at most two overlapping fronts, irrespective of keyboard repeat rate.
type TideLight struct{ launched [2]time.Time }

const tideDuration = 1250 * time.Millisecond

func (l *TideLight) Pulse(now time.Time) {
	if now.Sub(l.launched[0]) >= tideDuration/2 {
		l.launched[1], l.launched[0] = l.launched[0], now
	}
}

func (l *TideLight) fronts(now time.Time) (v [4]float32) {
	for i, at := range l.launched {
		age := float32(now.Sub(at)) / float32(tideDuration)
		if age < 0 || age >= 1 {
			continue
		}
		v[2*i] = .55 * (1 - float32(math.Pow(float64(1-age), 1.32)))
		v[2*i+1] = fxSmoothstep(0, .115, age) * fxSmoothstep(0, .46, 1-age)
	}
	return
}

// PaintSheet draws the whole drifting sheet.
func (l *TideLight) PaintSheet(p *ui.Painter, r ui.Rect, pal Palette) {
	l.paint(p, r, pal, 0, true)
}

// PaintKey draws the metal of the send key. Outside Tide mode (animate
// false) the metal holds still and asks for no frames.
func (l *TideLight) PaintKey(p *ui.Painter, r ui.Rect, pal Palette, animate bool) {
	l.paint(p, r, pal, 1, animate)
}

// motion is the shader's time and typing fronts at now, and whether the
// light needs another frame: while it drifts or a pulse is still running.
func (l *TideLight) motion(now time.Time, animate, reduceMotion bool) (t float32, fronts [4]float32, frames bool) {
	if reduceMotion {
		return 0, fronts, false
	}
	fronts = l.fronts(now)
	if animate {
		t = float32(now.Sub(bgEpoch).Seconds())
	}
	return t, fronts, animate || fronts != [4]float32{}
}

func (l *TideLight) paint(p *ui.Painter, r ui.Rect, pal Palette, face float32, animate bool) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	if p.Accelerated() {
		if prog, err := tideProgram(); err == nil {
			var light float32
			t, pulse, frames := l.motion(p.Now(), animate, p.Preferences().ReduceMotion)
			if frames {
				p.AnimationFrameRate(bgEffectFPS)
			}
			if !pal.Dark {
				light = 1
			}

			v := prog.NewValues().Float(prog.Uniform("Time"), t).Float(prog.Uniform("Light"), light).Float(prog.Uniform("Metal"), face).Floats(prog.Uniform("Fronts"), pulse[:]...)
			prog.Draw(p, r, shader.Options{Values: v})
			return
		}
	}
	if face == 2 {
		return
	}
	if face == 1 {
		p.FillGradient(r, ui.LinearGradient{From: s.Hex("#ffffff"), To: s.Hex("#adb8d3"), Angle: 165}, r.H/2)
		return
	}
	// Static vector fallback for software rendering.
	g := ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
		{At: 0, Color: pal.Blue.Alpha(.06)}, {At: .26, Color: pal.Blue.Alpha(.72)}, {At: .51, Color: pal.Accent.Alpha(.68)}, {At: .78, Color: pal.Red.Alpha(.54)}, {At: 1, Color: pal.Amber.Alpha(.06)},
	}}
	for j := -12; j <= 12; j++ {
		var path ui.Path
		for i := 0; i <= 120; i++ {
			x := float64(i) / 120
			y := .43 + .105*math.Sin(x*8.6+1.1) + .068*math.Sin(x*13+1) + float64(j)*.015*math.Sin(8.8*x+.95)
			px, py := r.X+float32(x)*r.W, r.Y+float32(y)*r.H
			if i == 0 {
				path.MoveTo(px, py)
			} else {
				path.LineTo(px, py)
			}
		}
		p.StrokePathGradient(&path, .8, g)
	}
}

// WindowTint is the only coat between the desktop material and the UI.
// The OS supplies the blur and edge refraction. Unsupported platforms and
// accessibility modes get a completely opaque backing.
func WindowTint(p Palette, vibrant bool, prefs ui.Preferences) s.Color {
	if !vibrant || prefs.ReduceTransparency || prefs.HighContrast {
		return p.Chrome
	}
	if p.Dark {
		return p.Chrome.Alpha(.76)
	}
	return p.Chrome.Alpha(.84)
}

// glassInk accounts for the brightest possible desktop in dark mode and
// the darkest in light mode. Only the glass window needs the extra contrast.
func glassInk(p Palette, tint s.Color) Palette {
	if tint.A == 255 {
		return p
	}
	pole := s.RGB(0, 0, 0)
	if p.Dark {
		pole = s.RGB(255, 255, 255)
	}
	worst := Over(p.Active, Over(tint, pole))
	p.Text = ensureContrast(p.Text, worst, ContrastText)
	p.TextSecondary = ensureContrast(p.TextSecondary, worst, ContrastText)
	p.TextMuted = ensureContrast(p.TextMuted, worst, ContrastText)
	p.TextFaint = ensureContrast(p.TextFaint, worst, ContrastFaint)
	p.IconMuted, p.TabInactiveText = p.TextMuted, p.TextMuted
	return p
}

// WorkspaceGlass adds a single inset edge over the window material.
// Use a light wash in both appearances to lift the surface above the chrome.
func WorkspaceGlass(el ui.Element) ui.Element {
	return el.Style(s.Radius(PanelRadius), s.Overflow(s.Clip),
		s.BorderWidth(HairlineWidth),
		s.BorderColor(func() s.Color { return Current().Border }),
		s.Background(func() s.Color {
			p := Current()
			if !p.Dark {
				return p.Panel.Alpha(.22)
			}
			return p.Text.Alpha(.027)
		}))
}

type shellGlass struct{}

func (shellGlass) PaintMaterial(p *ui.Painter, r ui.Rect, radii [4]float32) {
	pal := ui.Untrack(Current)
	if prefs := p.Preferences(); prefs.ReduceTransparency || prefs.HighContrast {
		p.Fill(r, pal.Card, radii[0])
		return
	}
	if p.Accelerated() {
		glass.Glass{Clarity: .76, Tint: pal.Card.Alpha(.23)}.PaintMaterial(p, r, radii)
	}
	p.FillGradient(r, ui.LinearGradient{Angle: 154, From: pal.Card.Alpha(.3), To: pal.Panel.Alpha(.57)}, radii[0])
}

// TideGlass gives floating controls their own local material.
func TideGlass(el ui.Element) ui.Element {
	return el.Material(shellGlass{}).Style(
		s.Radius(PanelRadius), s.BorderWidth(HairlineWidth),
		s.BorderColor(func() s.Color { return Current().Border }),
	)
}

// TideReflection samples the same folds and typing pulses as the full-size
// wave, integrated over a wider area for a soft reflection in the glass.
func (l *TideLight) Reflection(radius float32) {
	ui.Box().Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(88)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		if !p.Accelerated() || p.Preferences().ReduceTransparency {
			return
		}
		p.Clip(r, radius, func() { l.paint(p, r, ui.Untrack(Current), 2, true) })
	})
}

// OverlayGlass uses a denser tint than the chrome to keep text legible
// over a busy diff or transcript. Software draws the opaque tint.
type overlayGlass struct{ composer bool }

func (g overlayGlass) PaintMaterial(p *ui.Painter, r ui.Rect, radii [4]float32) {
	pal := ui.Untrack(Current)
	color := pal.Popover
	if g.composer {
		color = pal.Card.Mix(pal.Accent, .05)
	}
	color.A = 255
	alpha := float32(1)
	if p.Accelerated() && !p.Preferences().ReduceTransparency && !p.Preferences().HighContrast {
		glass.Glass{Clarity: .22, Tint: color.Alpha(.44)}.PaintMaterial(p, r, radii)
		alpha = .88
		if g.composer {
			alpha = .74
		}
	}
	p.FillGradient(r, ui.LinearGradient{Angle: 155, From: color.Mix(pal.Text, .046).Alpha(alpha), To: color.Alpha(alpha)}, radii[0])
}

// ComposerGlass tracks a glint along the top edge of the glass independently
// of the wave and its reflection in the send key. The last point stays lit
// on exit, just as it does on the other side of the editor's child controls.
func ComposerGlass(el ui.Element) ui.Element {
	c := ui.Current()
	const rest = float32(.22)
	center := rest
	el.OnPointerMove(func(x, _ float32) {
		prefs := c.Preferences()
		if prefs.ReduceMotion || prefs.ReduceTransparency || prefs.HighContrast {
			return
		}
		if width := el.LayoutBounds().W; width > 0 {
			next := min(1, max(0, x/width))
			if next != center {
				center = next
				el.Repaint()
			}
		}
	})
	return el.Material(overlayGlass{composer: true}).Draw(func(p *ui.Painter, r ui.Rect) {
		prefs := p.Preferences()
		if prefs.HighContrast || prefs.ReduceTransparency || r.W <= 2 || r.H <= 2 {
			return
		}
		x := center
		if prefs.ReduceMotion {
			x = rest
		}
		paintComposerRim(p, r, x, ui.Untrack(Current).Dark)
	})
}

func paintComposerRim(p *ui.Painter, r ui.Rect, x float32, dark bool) {
	white := s.RGB(255, 255, 255)
	strength, glaze := float32(.87), float32(.055)
	if !dark {
		strength, glaze = .55, .28
	}
	// The broad reflection under the edge stays behind text and controls.
	highlight := func(width, height, opacity float32) {
		cx := r.X + r.W*x
		box := ui.Rect{X: cx - width, Y: r.Y - width, W: 2 * width, H: 2 * width}
		p.Transform(ui.Scaling(1, height/width).Around(cx, r.Y), func() {
			p.FillRadialGradient(box, ui.RadialGradient{Radius: width, Stops: []ui.GradientStop{
				{At: 0, Color: white.Alpha(opacity)}, {At: 1, Color: white.Alpha(0)},
			}}, 0)
		})
	}
	p.Clip(r, ComposerRadius, func() { highlight(r.W*.72, r.H, glaze) })
	// Use an even-odd mask so the bright spot wraps the corners without
	// spilling into the editor or replacing the permission/working effects.
	ring := roundedRectPath(r, ComposerRadius, 0)
	appendRoundedRect(ring, r, ComposerRadius, HairlineWidth)
	ring.FillRule(ui.EvenOdd)
	p.ClipPath(ring, func() {
		p.FillGradient(r, ui.LinearGradient{Angle: 135, Stops: []ui.GradientStop{
			{At: 0, Color: s.Hex("#83e5ff").Alpha(.6 * strength)},
			{At: .2, Color: s.Transparent}, {At: .64, Color: s.Transparent},
			{At: .87, Color: s.Hex("#ffa1de").Alpha(.53 * strength)},
			{At: 1, Color: white.Alpha(.22 * strength)},
		}}, 0)
		highlight(150, 55, .94*strength)
	})
}

// MatrixKey confines the dot alphabet to actions that send or interrupt work.
func MatrixKey(action string) ui.Element {
	born := ui.Current().Now()
	return ui.Box().Style(s.Width(18), s.Height(18), s.NoShrink(true)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		var path ui.Path
		ink := s.Hex("#121629")
		switch action {
		case "deny":
			ink = ui.Untrack(Current).DangerInk
		case "allow":
			ink = ui.Untrack(Current).AccentText
		}
		age := float32(p.Now().Sub(born).Seconds())
		sweep := p.Accelerated() && !p.Preferences().ReduceMotion && age < .28
		if sweep {
			p.AnimationFrameRate(60)
		}
		for y := 0; y < 7; y++ {
			for x := -3; x <= 3; x++ {
				dx := max(x, -x)
				on := dx == y || x == 0
				switch action {
				case "stop":
					on = dx < 3 && y > 0 && y < 6
				case "queue":
					on = y == 0 || y == dx+2 || x == 0 && y >= 2
				case "steer":
					on = y == 6-dx && x <= 0 || x == 0 || y == dx
				case "deny":
					on = dx == max(y-3, 3-y) && dx < 3
				case "allow":
					on = y == 5-max(x+1, -x-1)
				}
				if on {
					size := float32(1.04)
					if sweep {
						k := max(0, min(1, (age-.016*float32(6-y))/.16))
						size *= .45 + .55*k + .38*float32(math.Sin(math.Pi*float64(k)))
					}
					path.Circle(r.X+r.W/2+float32(x)*2.4, r.Y+r.H/2+float32(y-3)*2.4, size)
				}
			}
		}
		p.FillPath(&path, ink)
	})
}

// WorkingMeter is used only while a thread is running.
func WorkingMeter(size float32) ui.Element {
	return ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		t := 0.0
		if !p.Preferences().ReduceMotion {
			t = p.Now().Sub(bgEpoch).Seconds() * 4
			p.AnimationFrameRate(18)
		}
		pitch := size / 6
		ink := ui.Untrack(Current).AccentInk
		for i := -2; i <= 2; i++ {
			h := 1.85 - .55*math.Abs(float64(i)) + .75*math.Sin(t+float64(i)*1.7)
			for j := -2; j <= 2; j++ {
				k := float32(min(1, max(.13, h+1-math.Abs(float64(j)))))
				d := pitch * .71
				p.Fill(ui.Rect{X: r.X + size/2 + float32(i)*pitch - d/2, Y: r.Y + size/2 + float32(j)*pitch - d/2, W: d, H: d}, ink.Alpha(k), d/2)
			}
		}
	})
}

// DrawCaptainHalo draws a family of closed filaments around the Captain.
// One shared gradient keeps the color continuous along each orbit.
func DrawCaptainHalo(p *ui.Painter, x, y, radius float32) {
	t := 0.0
	if !p.Preferences().ReduceMotion {
		t = p.Now().Sub(bgEpoch).Seconds()
		p.AnimationFrameRate(24)
	}
	gradient := ui.ConicGradient{Angle: float32(math.Mod(t*10, 360)), Stops: []ui.GradientStop{
		{At: 0, Color: s.Hex("#ac56ff").Alpha(.42)},
		{At: .21, Color: s.Hex("#ff4378").Alpha(.46)},
		{At: .45, Color: s.Hex("#ffb455").Alpha(.55)},
		{At: .72, Color: s.Hex("#ff3a6c").Alpha(.42)},
		{At: 1, Color: s.Hex("#ac56ff").Alpha(.42)},
	}}
	phase := t * .27
	for i := range 21 {
		v := float64(i) / 20
		var path ui.Path
		for j := range 97 {
			a := float64(j) * math.Pi / 48
			length := float64(radius) * (.78 + .24*v + .097*math.Sin(a*3+phase+v*3.2) + .083*math.Cos(a*5-phase*.73+v*4) + .038*math.Cos(a*8+v*6-phase))
			px, py := x+float32(math.Cos(a)*length), y+float32(math.Sin(a)*length)
			if j == 0 {
				path.MoveTo(px, py)
			} else {
				path.LineTo(px, py)
			}
		}
		p.StrokePathConicGradient(&path, .78, gradient)
	}
}
