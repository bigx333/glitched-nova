package theme

import (
	"time"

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

// Transitions.
var (
	// HoverFade fades background and border colors on hover and press.
	HoverFade = ui.ElementTransition{Colors: true, Duration: MotionFast, Ease: EaseOut}
	// PressFade is HoverFade plus shadows, for controls that lift on hover.
	PressFade = ui.ElementTransition{Colors: true, Shadows: true, Duration: MotionFast, Ease: EaseOut}
	// SlideTransition moves and resizes a thumb or indicator to its new place.
	SlideTransition = ui.ElementTransition{Position: true, Size: true, Duration: MotionBase, Ease: EaseOut}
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

// Enter returns the entrance and exit transition of kind for an element
// that appears in a parent that was already on screen. Under reduced motion
// every kind only fades. Set TransformOrigin, or AttachedOrigin on an
// attached overlay, to scale from the trigger.
func Enter(c *ui.Context, kind EnterKind) ui.ElementTransition {
	tr := ui.ElementTransition{
		Colors:       true,
		Duration:     MotionBase,
		ExitDuration: MotionFast,
		Ease:         EaseOut,
		Enter:        &ui.Motion{},
		Exit:         &ui.Motion{},
	}
	if kind == EnterPop && !ReduceMotion(c) {
		tr.Enter = &ui.Motion{Scale: 0.97, Y: 4}
		tr.Exit = &ui.Motion{Scale: 0.97, Y: 4}
	}
	return tr
}

// ReduceMotion reports whether the desktop asks for less motion.
func ReduceMotion(c *ui.Context) bool {
	return c != nil && c.Preferences().ReduceMotion
}

// pressAnim is the curve of a button settling into and out of its press.
var pressAnim = ui.Animation{Duration: MotionFast, Ease: EaseOut}

// pressScale shrinks a pressed control to 0.97. It only paints, so it costs
// no view rebuild; it is skipped under reduced motion.
func pressScale(c *ui.Context, el ui.Element, pressed bool) {
	if ReduceMotion(c) {
		return
	}
	pose := ui.Pose{}
	if pressed {
		pose.Scale = 0.97
	}
	el.AnimatePose(pose, pressAnim)
}
