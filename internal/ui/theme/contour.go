package theme

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Contour outlines the box r inset by in on every side: a negative in grows
// the outline, as the spread of a shadow does.
type Contour func(r ui.Rect, in float32) *ui.Path

// Notch is a piece cut out of the bottom right corner of a surface, for a
// control that sits in the corner outside of the surface.
type Notch struct {
	Width, Height float32
	// Radius rounds the inner corner of the cut. Half the control plus its
	// gap keeps the edge at the same distance all around a round control.
	Radius float32
}

// NotchedContour outlines a box with corners rounded by radius and notch cut
// out of its bottom right. A box too small for the cut stays whole.
func NotchedContour(radius float32, notch Notch) Contour {
	return func(r ui.Rect, in float32) *ui.Path {
		if r.W < notch.Width+2*radius || r.H < notch.Height+2*radius {
			return roundedRectPath(r, radius, in)
		}
		x0, y0, x1, y1 := r.X+in, r.Y+in, r.X+r.W-in, r.Y+r.H-in
		// The inner corner: the outline's inset moves it into the surface.
		nx, ny := r.X+r.W-notch.Width-in, r.Y+r.H-notch.Height-in
		out := max(radius-in, 0)
		cut := max(min(notch.Radius+in, x1-nx-out, y1-ny-out), 0)
		const kappa = 0.5523 // cubic Bézier control distance for a quarter circle
		d, dc := out*(1-kappa), cut*(1-kappa)
		return new(ui.Path).
			MoveTo(x0+out, y0).
			LineTo(x1-out, y0).
			CubeTo(x1-d, y0, x1, y0+d, x1, y0+out).
			LineTo(x1, ny-out).
			CubeTo(x1, ny-d, x1-d, ny, x1-out, ny).
			LineTo(nx+cut, ny).
			CubeTo(nx+dc, ny, nx, ny+dc, nx, ny+cut).
			LineTo(nx, y1-out).
			CubeTo(nx, y1-d, nx-d, y1, nx-out, y1).
			LineTo(x0+out, y1).
			CubeTo(x0+d, y1, x0, y1-d, x0, y1-out).
			LineTo(x0, y0+out).
			CubeTo(x0, y0+d, x0+d, y0, x0+out, y0).
			Close()
	}
}

// Path outlines r on p's pixel grid, where hairlines stay crisp.
func (c Contour) Path(p *ui.Painter, r ui.Rect, in float32) *ui.Path {
	return c(snapToPixels(r, p.Scale()), in)
}

func snapToPixels(r ui.Rect, scale float32) ui.Rect {
	if scale <= 0 {
		return r
	}
	snap := func(v float32) float32 { return float32(math.Round(float64(v*scale))) / scale }
	x, y := snap(r.X), snap(r.Y)
	return ui.Rect{X: x, Y: y, W: snap(r.X+r.W) - x, H: snap(r.Y+r.H) - y}
}

// ContourSpec is the look of a surface that is not a rounded box.
type ContourSpec struct {
	Outline Contour
	Fill    func() s.Color
	Border  func() s.Color
	Shadows func() []s.BoxShadow
}

// ContourSurface paints spec behind the element being built: call it first
// inside the element's children. The element keeps no background, border or
// shadow of its own, since those follow its box.
func ContourSurface(spec ContourSpec) {
	c := ui.Current()
	shadows := func() []s.BoxShadow {
		if spec.Shadows == nil {
			return nil
		}
		return spec.Shadows()
	}
	// Soft outer shadows take a blurred layer each, under the surface.
	soft := func() []s.BoxShadow {
		var out []s.BoxShadow
		for _, sh := range shadows() {
			if !sh.Inset && sh.Blur > 0 {
				out = append(out, sh)
			}
		}
		return out
	}
	ui.For(func() []int {
		idx := make([]int, len(soft()))
		for i := range idx {
			idx[i] = i
		}
		return idx
	}, func(i int) int { return i }, func(i int) {
		at := func() s.BoxShadow {
			if all := soft(); i < len(all) {
				return all[i]
			}
			return s.BoxShadow{}
		}
		layer := ui.Box().PassThrough(true).Style(
			s.Position(s.Absolute),
			s.Top(func() float32 { return at().Y }),
			s.Bottom(func() float32 { return -at().Y }),
			s.Left(func() float32 { return at().X }),
			s.Right(func() float32 { return -at().X }),
			// A shadow's blur is twice its Gaussian's deviation, as in CSS.
			s.Blur(func() float32 { return at().Blur / 2 }),
		)
		layer.Draw(func(p *ui.Painter, r ui.Rect) {
			sh := ui.Untrack(at)
			if sh.Color.A > 0 {
				p.FillPath(spec.Outline.Path(p, r, -sh.Spread), sh.Color)
			}
		})
		ui.Effect(func() {
			_ = at()
			layer.Repaint()
		})
	})

	face := contourLayer()
	face.Draw(func(p *ui.Painter, r ui.Rect) {
		all := ui.Untrack(shadows)
		p.FillPath(spec.Outline.Path(p, r, 0), ui.Untrack(spec.Fill))
		for _, sh := range all {
			if sh.Inset {
				drawInsetShadow(p, spec.Outline, r, sh)
			}
		}
		p.StrokePath(spec.Outline.Path(p, r, HairlineWidth/2), HairlineWidth, ui.Untrack(spec.Border))
		for _, sh := range all {
			if !sh.Inset && sh.Blur <= 0 && sh.Spread > 0 {
				p.StrokePath(spec.Outline.Path(p, r, -sh.Spread/2), sh.Spread, sh.Color)
			}
		}
	})
	ui.Effect(func() {
		_ = c.Theme()
		_, _, _ = spec.Fill(), spec.Border(), shadows()
		face.Repaint()
	})
}

// contourLayer is a box over the whole of its parent that only paints.
func contourLayer() ui.Element {
	return ui.Box().PassThrough(true).Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0), s.Left(0))
}

// drawInsetShadow paints an inner shadow along outline. A sharp one is the
// light along the top edge; a soft one is layered strokes whose widths
// follow a Gaussian's falloff.
func drawInsetShadow(p *ui.Painter, outline Contour, r ui.Rect, sh s.BoxShadow) {
	if sh.Color.A == 0 {
		return
	}
	edge := outline.Path(p, r, 0)
	p.ClipPath(edge, func() {
		if sh.Blur <= 0 {
			if sh.Y > 0 {
				b := edge.Bounds()
				p.Fill(ui.Rect{X: b.X, Y: b.Y + HairlineWidth, W: b.W, H: sh.Y}, sh.Color, 0)
			}
			return
		}
		const steps = 8
		for i := range steps {
			reach := sh.Spread + sh.Blur*float32(math.Pow(float64(i+1)/steps, 1.5))
			p.StrokePath(edge, 2*reach, sh.Color.Alpha(0.5/steps))
		}
	})
}
