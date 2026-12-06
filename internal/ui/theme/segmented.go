package theme

import "github.com/egoist/mygo/ui"

// SegmentedItem is one segment: a label, an icon, or both. A segment with
// only an icon takes its Tooltip as its accessible name.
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
func Segmented(c *ui.Context, selected *int, labels ...string) ui.Element {
	items := make([]SegmentedItem, len(labels))
	for i, l := range labels {
		items[i].Label = l
	}
	return SegmentedItems(c, selected, SizeDefault, items...)
}

// SegmentedItems builds a segmented control of the given size from items,
// for icon segments and compact pane toolbars.
func SegmentedItems(c *ui.Context, selected *int, size Size, items ...SegmentedItem) ui.Element {
	p := Current(c)
	sz := sizeTable[size]
	slide := !ReduceMotion(c)
	parts := ui.SegmentedBase(c, selected, len(items))
	track := parts.Track.
		Height(sz.height).
		Padding(2).
		Gap(2).
		AlignItems(ui.Stretch).
		Radius(ControlRadius).
		Background(p.Hover)
	track.Children(func() {
		for i, it := range items {
			on := i == *selected
			seg := parts.Segment(i).
				Padding(0, sz.padX).
				Gap(sz.gap).
				AlignItems(ui.Center).
				Radius(ControlRadius - 2).
				Cursor(ui.CursorPointer)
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
				if on {
					thumb := ui.Box(c).
						Absolute().Top(0).Left(0).Right(0).Bottom(0).
						ZIndex(-1).
						PassThrough().
						Radius(ControlRadius-2).
						Background(p.Thumb).
						Border(HairlineWidth, p.Hairline).
						Shadow(0, 1, 2, 0, p.CardShadow)
					if slide {
						thumb.Transition(ui.ElementTransition{
							Match:    segmentedThumb{selected},
							Duration: MotionBase,
							Ease:     EaseOut,
						})
					}
				}
				if it.Icon != "" {
					Icon(c, it.Icon, sz.icon, fg)
				}
				if it.Label != "" {
					SmallStrong.Apply(ui.Text(c, it.Label)).TextColor(fg).SingleLine()
				}
			})
		}
	})
	return track
}
