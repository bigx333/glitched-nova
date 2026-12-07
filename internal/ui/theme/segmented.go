package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// SegmentedItem is one segment: a label, an icon, or both. A segment with
	// only an icon takes its Tooltip as its accessible name.
)

type SegmentedItem struct {
	Label   string
	Icon    string // SF Symbol name
	Tooltip string
}

// segmentedThumb identifies the thumb of one control across frames, so it
// slides from the old segment to the new one.
type segmentedThumb struct{ selected *int }

// Segmented builds a segmented control of text labels, a drop-in for
// ui.Segmented: the key on c names the control, *selected is the chosen
// index, and Changed on the result reports a new choice.
func Segmented(selected *int, labels ...string) ui.Element {
	items := make([]SegmentedItem, len(labels))
	for i, l := range labels {
		items[i].Label = l
	}
	return SegmentedItems(selected, SizeDefault, items...)
}

// SegmentedItems builds a segmented control of the given size from items,
// for icon segments and compact pane toolbars.
func SegmentedItems(selected *int, size Size, items ...SegmentedItem) ui.Element {
	p := Current()
	sz := sizeTable[size]
	slide := !ReduceMotion()
	parts := ui.SegmentedBase(selected)
	track := parts.Track.
		Height(sz.height).
		Padding(2).
		Gap(2).
		AlignItems(s.Stretch).
		Radius(ControlRadius).
		Background(p.Hover)
	track.Children(func() {
		for i, it := range items {
			on := i == *selected
			// TODO(mygo 1.0): .Segment() takes no index in 1.0: the first call makes segment 0, the next segment 1, so call it in their order (it was i)
			// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Radius is an attribute now: put s.Radius(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .AlignItems is an attribute now: put s.AlignItems(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Gap is an attribute now: put s.Gap(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
			seg := parts.Segment().
				Padding(0, sz.padX).
				Gap(sz.gap).
				AlignItems(s.Center).
				Radius(ControlRadius - 2).
				Cursor(s.CursorPointer)
			if name := firstNonEmpty(it.Label, it.Tooltip); name != "" {
				seg.Label(name)
			}
			if it.Tooltip != "" {
				seg.Tooltip(it.Tooltip)
			}
			fg := p.TextMuted
			switch {
			case on:
				fg = p.Text
			case seg.Hovered():
				fg = p.TextSecondary
			}
			seg.Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if on {
					// TODO(mygo 1.0): .Background(p.Thumb) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .Border(p.Hairline) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .Shadow(p.CardShadow) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Shadow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					thumb := ui.Box().
						Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0), s.ZIndex(-1), s.Radius(ControlRadius-2), s.Background(p.Thumb), s.BorderWidth(HairlineWidth), s.BorderColor(p.Hairline), s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 2, Spread: 0, Color: p.CardShadow})).PassThrough(true)

					if slide {
						// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
						// TODO(mygo 1.0): an element's transition is the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…) in 1.0: as the old one, name Position, Size, Colors and Shadow where it named nothing, and give it Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut} where it had no Duration (see docs/ui/migration.md#animation)
						thumb.Transition(ui.ElementTransition{
							Match:    segmentedThumb{selected},
							Duration: MotionBase,
							Ease:     EaseOut,
						})
					}
				}
				if it.Icon != "" {
					Icon(it.Icon, sz.icon, fg)
				}
				if it.Label != "" {
					// TODO(mygo 1.0): .TextColor(fg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					SmallStrong.Apply(ui.Text(it.Label)).Style(s.TextColor(fg), s.SingleLine(true))
				}
			})
		}
	})
	return track
}
