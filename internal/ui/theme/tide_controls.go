package theme

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TideSwitch keeps the native switch's keyboard and accessibility behavior.
// The mechanical index on the thumb also identifies the on position without hue.
func TideSwitch(on *ui.Signal[bool]) ui.Element {
	c := ui.Current()
	track := ui.SwitchBase(on).Style(s.Width(38), s.Height(22), s.NoShrink(true), s.Radius(PillRadius), s.Cursor(s.CursorPointer))
	target := func() float32 {
		if on.Get() {
			return 1
		}
		return 0
	}
	position := ui.AnimateTo(target, ui.Animation{Duration: MotionBase, Ease: EaseOut})
	ui.Effect(func() { _ = position.Get(); _ = Current(); _ = c.Preferences(); track.Repaint() })
	return track.Draw(func(p *ui.Painter, r ui.Rect) {
		pal := ui.Untrack(Current)
		k := position.Peek()
		if p.Preferences().ReduceMotion {
			k = ui.Untrack(target)
		}
		base := pal.Card.Mix(pal.Text, .17).Mix(pal.Accent, k)
		p.FillGradient(r, ui.LinearGradient{Angle: 180, From: base.Mix(pal.Text, .09), To: base}, r.H/2)
		t := k
		if c.Direction() == ui.RightToLeft {
			t = 1 - k
		}
		d := r.H - 5
		thumb := ui.Rect{X: r.X + 2.5 + t*(r.W-r.H), Y: r.Y + 2.5, W: d, H: d}
		p.Shadow(thumb, d/2, 0, 1, 2, 0, pal.ShadowKey)
		p.FillGradient(thumb, ui.LinearGradient{Angle: 165, From: s.Hex("#ffffff"), To: s.Hex("#d7deef")}, d/2)
		p.Fill(ui.Rect{X: thumb.X + d/2 - 2, Y: thumb.Y + d/2 - 2, W: 4, H: 4}, pal.Accent.Mix(s.Hex("#151728"), .22).Alpha(k), 2)
	})
}

// TideTrace draws fine strands in a small space. Cards use their own preset
// colors, the activity indicator uses the full spectrum.
func TideTrace(p *ui.Painter, r ui.Rect, pal Palette, active, full bool) {
	if r.W < 10 || r.H < 4 {
		return
	}
	t := 0.
	if active && !p.Preferences().ReduceMotion {
		t = p.Now().Sub(bgEpoch).Seconds()
		p.AnimationFrameRate(24)
	}
	a, b, c := pal.Accent.Mix(pal.Blue, .58), pal.Accent, pal.Accent.Mix(pal.Text, .32)
	if full {
		a, b, c = s.Hex("#61d9ff"), s.Hex("#ac7eff"), s.Hex("#ff8865")
	}
	g := ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{{At: 0, Color: a.Alpha(.1)}, {At: .23, Color: a}, {At: .5, Color: b}, {At: .78, Color: c}, {At: 1, Color: c.Alpha(.1)}}}
	for j := -6; j <= 6; j++ {
		var path ui.Path
		for i := 0; i <= 64; i++ {
			x := float64(i) / 64
			y := .5 + .21*math.Sin(9*x+t) + .115*math.Cos(14*x-.79*t) + .026*float64(j)*math.Sin(x*10.6-t*.4)
			px, py := r.X+r.W*float32(x), r.Y+r.H*float32(y)
			if i == 0 {
				path.MoveTo(px, py)
			} else {
				path.LineTo(px, py)
			}
		}
		p.StrokePathGradient(&path, .64, g)
	}
}

// TaskProgress renders individual steps while there is space for them,
// switching to a continuous gauge on long task lists.
func TaskProgress(done, total int) ui.Element {
	return ui.Box().Style(s.Height(3), s.NoShrink(true), s.AlignSelf(s.Stretch)).PassThrough(true).Draw(func(p *ui.Painter, r ui.Rect) {
		if total <= 0 || r.W <= 0 {
			return
		}
		pal := ui.Untrack(Current)
		done = min(done, total)
		if r.W < float32(total)*10 {
			p.Fill(r, pal.Active, 1.5)
			r.W *= float32(done) / float32(total)
			if r.W > 0 {
				p.Fill(r, pal.AccentInk, 1.5)
			}
			return
		}
		pitch := (r.W + Space4) / float32(total)
		r.W = pitch - Space4
		for i := range total {
			col := pal.Text.Alpha(.16)
			if i < done {
				col = pal.AccentInk
			}
			p.Fill(r, col, 1.5)
			r.X += pitch
		}
	})
}
