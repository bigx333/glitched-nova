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

// segmentedThumb identifies the thumb of one control across changes, so it
// slides from the old segment to the new one.
type segmentedThumb struct{ selected *ui.Signal[int] }

// Segmented builds a segmented control of text labels.
func Segmented(selected *ui.Signal[int], labels ...string) ui.Element {
	items := make([]SegmentedItem, len(labels))
	for i, l := range labels {
		items[i].Label = l
	}
	return SegmentedItems(selected, SizeDefault, items...)
}

// SegmentedItems builds a segmented control of the given size from items,
// for icon segments and compact pane toolbars.
func SegmentedItems(selected *ui.Signal[int], size Size, items ...SegmentedItem) ui.Element {
	return segmentedItems(selected, size, false, items)
}

// SegmentedToggle is SegmentedItems for a filter that may have nothing chosen,
// -1: a click on the segment that is on turns it off.
func SegmentedToggle(selected *ui.Signal[int], size Size, items ...SegmentedItem) ui.Element {
	return segmentedItems(selected, size, true, items)
}

func segmentedItems(selected *ui.Signal[int], size Size, toggle bool, items []SegmentedItem) ui.Element {
	sz := sizeTable[size]
	slide := !ReduceMotion()
	parts := ui.SegmentedBase(selected)
	track := parts.Group.Style(
		s.Height(sz.height),
		s.Padding(2),
		s.Gap(2),
		s.Align(s.Stretch),
		s.Radius(ControlRadius),
		s.Background(func() s.Color { return Current().Hover }),
	)
	track.Children(func() {
		for i, it := range items {
			idx := i
			on := func() bool { return selected.Get() == idx }
			seg := parts.Segment().Style(
				s.Padding(0, sz.padX),
				s.Gap(sz.gap),
				s.Align(s.Center),
				s.Radius(ControlRadius-2),
				s.Cursor(s.CursorPointer),
				s.TextColor(func() s.Color {
					if on() {
						return Current().Text
					}
					return Current().TextMuted
				}),
				s.Dynamic(func() s.Attr { return s.Hover(s.TextColor(Current().TextSecondary)) }),
			)
			if toggle {
				seg.OnClick(func() {
					if selected.Peek() == idx {
						selected.Set(-1)
					} else {
						selected.Set(idx)
					}
				})
			}
			if name := firstNonEmpty(it.Label, it.Tooltip); name != "" {
				seg.Label(name)
			}
			if it.Tooltip != "" {
				seg.Tooltip(it.Tooltip)
			}
			seg.Children(func() {
				ui.Show(on, func() {
					attrs := []s.Attr{
						s.Position(s.Absolute),
						s.Top(0),
						s.Left(0),
						s.Right(0),
						s.Bottom(0),
						s.ZIndex(-1),
						s.Radius(ControlRadius - 2),
						s.Background(func() s.Color { return Current().Thumb }),
						s.BorderWidth(HairlineWidth),
						s.BorderColor(func() s.Color { return Current().Hairline }),
						s.Shadow(func() []s.BoxShadow {
							return []s.BoxShadow{{X: 0, Y: 1, Blur: 2, Spread: 0, Color: Current().CardShadow}}
						}),
					}
					if slide {
						attrs = append(attrs, ui.Animate(&ui.Transition{
							Match:     segmentedThumb{selected},
							Position:  true,
							Size:      true,
							Animation: ui.Animation{Duration: MotionBase, Ease: EaseOut},
						}))
					}
					ui.Box().Style(attrs...).PassThrough(true)
				})
				if it.Icon != "" {
					ui.DynamicOn(on, func(active bool) {
						cur := Current()
						fg := cur.TextMuted
						if active {
							fg = cur.Text
						}
						Icon(it.Icon, sz.icon, fg)
					})
				}
				if it.Label != "" {
					SmallStrong.Apply(ui.Text(it.Label)).Style(s.SingleLine(true))
				}
			})
		}
	})
	return track
}
