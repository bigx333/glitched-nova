package theme

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Motion durations.
const (
	MotionFast = 120 * time.Millisecond // hover, press, exits
	MotionBase = 180 * time.Millisecond // entrances, sliding thumbs and indicators
	MotionSlow = 260 * time.Millisecond // large surfaces
)

// Easing curves.
var (
	// EaseOut is the standard curve: every entrance, slide and fade.
	EaseOut = ui.CubicBezier(0.22, 1, 0.36, 1)
	// Ease is a symmetric curve for long color and glow fades.
	Ease = ui.CubicBezier(0.25, 0.1, 0.25, 1)
	// EaseInOut is the glide curve for an indicator that travels far.
	EaseInOut = ui.CubicBezier(0.77, 0, 0.175, 1)
)

// Transitions as MyGo 1.0 style attributes.
var (
	// HoverFade fades background, border, and text colors on hover and press.
	HoverFade = ui.Animate(&ui.Transition{Colors: true, Animation: ui.Animation{Duration: MotionFast, Ease: EaseOut}})
	// RowFade is HoverFade for rows, and the controls in them, of lists that
	// are made anew while the pointer rests on them, as each update of an agent
	// at work does to the sidebar. Hover shows at once and only fades away: a
	// row made under the pointer would otherwise fade in from nothing each
	// time, which flickers.
	RowFade = s.Of(HoverFade, s.Hover(ui.Animate(nil)))
	// PressFade is HoverFade plus shadows and pose, for controls that lift or scale on hover and press.
	PressFade = ui.Animate(&ui.Transition{Colors: true, Shadow: true, Pose: true, Animation: ui.Animation{Duration: MotionFast, Ease: EaseOut}})
	// SlideTransition moves and resizes a thumb or indicator to its new place.
	SlideTransition = ui.Animate(&ui.Transition{Position: true, Size: true, Animation: ui.Animation{Duration: MotionBase, Ease: EaseOut}})
)

// EnterKind is the closed set of entrances.
type EnterKind uint8

const (
	// EnterPop is for popovers, menus, the palette and modals: fade in,
	// scale from 0.97 and rise 4. The exit is faster and reverses it.
	EnterPop EnterKind = iota
	// EnterFade only fades, for content that swaps in place.
	EnterFade
)

// Enter returns the entrance and exit transition style attributes of kind for
// an element that appears in a parent that was already on screen. Under reduced
// motion every kind only fades. Set TransformOrigin (s.Origin) to scale from
// the trigger.
func Enter(kind EnterKind) s.Attr {
	tr := &ui.Transition{
		Colors:       true,
		Opacity:      true,
		Pose:         true,
		Animation:    ui.Animation{Duration: MotionBase, Ease: EaseOut},
		ExitDuration: MotionFast,
	}
	if kind == EnterPop && !ReduceMotion() {
		return s.Of(
			ui.Animate(tr),
			s.Enter(s.Opacity(0), s.Scale(0.97), s.Y(4)),
			s.Exit(s.Opacity(0), s.Scale(0.97), s.Y(4)),
		)
	}
	return s.Of(
		ui.Animate(tr),
		s.Enter(s.Opacity(0)),
		s.Exit(s.Opacity(0)),
	)
}

// ReduceMotion reports whether the desktop asks for less motion.
func ReduceMotion() bool {
	c := ui.Current()
	return c != nil && ui.Untrack(c.Preferences).ReduceMotion
}
