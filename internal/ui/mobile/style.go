// # Phone design system
//
// style.go holds the phone tokens and primitives. Every phone screen draws
// from them and from theme.Palette. The direction is the desktop one, sized
// for a thumb: quiet surfaces, three text ranks, the accent on one thing.
//
// Rules:
//
//   - One ButtonPrimary per screen or sheet. Row actions are ButtonTonal or
//     ButtonGhost with Compact set.
//   - Every tappable thing has a hit area of at least 44 x 44 points. Button,
//     ChoiceChip, Segmented and GroupRow already have it. Give a custom
//     control MinHeight(HitMin) and MinWidth(HitMin).
//   - No control has only an outline. A fill shows a control. In light, a
//     Card surface carries one edge hairline, because Card and Panel are 2%
//     apart; CardFill adds it.
//   - A row has one Text string. Body copy is TextSecondary, meta is
//     TextMuted, time and disabled text are TextFaint. Weight 600 is for
//     NavTitle, SheetTitle and LargeTitle only.
//   - No literal font size, weight, radius or color in a view. No text is
//     smaller than Caption (12). Columns of numbers use theme.Tabular.
//
// Surfaces: Panel is the screen, the nav bar and the tab bar. Card is a
// Group, a Field and the composer. Popover is a Sheet, a takeover card and
// the toast.
//
// Primitives:
//
//	Label, TextStyle.Apply    text in the phone type scale
//	Button, ButtonFrame       Primary, Secondary, Tonal, Ghost, Danger, DangerFilled; 48 high, or Compact
//	FloatingButton            the 56-point accent circle
//	Segmented                 one of a few, all visible: modes, sizes, buckets
//	ChoiceChip                one of many, in a row that scrolls or wraps
//	Chip                      a status, count or tag; not tappable
//	Group, GroupRow           a list on a Card surface with inset hairlines
//	RowSeparator, IconTile    parts for a custom row in a Group
//	SectionLabel              the caption above a Group
//	Field                     a text input with its label
//	StatusGlyph               the leading status column of a thread or agent row
//	Notice                    an inline status line: error, warning, success
//	EmptyState                icon, title, one line, one action
//	Sheet                     the bottom sheet frame: surface, grabber, title
//	CardFill, PressFill       the Card surface and press feedback for a custom element
package mobile

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	umobile "github.com/egoist/mygo/ui/mobile"

	"glitched-nova/internal/ui/theme"
)

// Radii. theme.PillRadius is the pill.
const (
	RadiusChip     float32 = 10 // chips, compact buttons, the segmented track
	RadiusControl  float32 = 12 // buttons and fields
	RadiusGroup    float32 = 14
	RadiusComposer float32 = 20
	RadiusSheet    float32 = 20
)

// Sizes and spacing.
const (
	HitMin             float32 = 44 // the smallest hit area of a tappable thing
	ButtonHeight       float32 = 48
	CompactHeight      float32 = 36 // compact buttons, choice chips, the segmented track
	FieldHeight        float32 = 48
	RowHeight          float32 = 52 // single-line row
	RowHeightTwoLine   float32 = 64
	FloatingButtonSize float32 = 56
	NavBarHeight       float32 = 48
	TabBarHeight       float32 = 54 // plus the bottom inset

	ScreenMargin float32 = 16 // side margin of a screen and of sheet content
	GroupGap     float32 = 24 // between two groups
	LabelGap     float32 = 8  // between a section or field label and what it names

	IconRow float32 = 20 // rows and buttons
	IconNav float32 = 22
	IconTab float32 = 24
)

// tonalAlpha is the strength of a tonal fill on the phone.
const tonalAlpha = 0.14

// TextStyle is the phone type scale. Views pick a token and never pass a
// literal size or weight.
type TextStyle uint8

const (
	Body       TextStyle = iota // 15 / 400: descriptions, running text
	RowTitle                    // 16 / 500: row titles, button labels, input text
	Meta                        // 13 / 400: meta lines, secondary rows
	MetaStrong                  // 13 / 500: chips, segmented labels, compact buttons
	Caption                     // 12 / 500 / +0.3: section labels, tab bar labels, tags
	NavTitle                    // 17 / 600 / -0.2: nav bar title, empty-state title
	SheetTitle                  // 20 / 600 / -0.3: sheet and takeover titles
	LargeTitle                  // 28 / 600 / -0.9: onboarding hero, "What should we build?"
	Mono                        // 13.5 monospace: code, paths, commands
	Prose                       // 16 / 400 / line height 1.5: chat messages
)

var typeScale = [...]theme.TypeSpec{
	Body:       {Size: 15, Weight: 400},
	RowTitle:   {Size: 16, Weight: 500},
	Meta:       {Size: 13, Weight: 400},
	MetaStrong: {Size: 13, Weight: 500},
	Caption:    {Size: 12, Weight: 500, Tracking: 0.3},
	NavTitle:   {Size: 17, Weight: 600, Tracking: -0.2},
	SheetTitle: {Size: 20, Weight: 600, Tracking: -0.3},
	LargeTitle: {Size: 28, Weight: 600, Tracking: -0.9},
	Mono:       {Size: 13.5, Weight: 400, Mono: true},
	Prose:      {Size: 16, Weight: 400, LineHeight: 1.5},
}

// StyleAttr returns the style attribute for s.
func (s TextStyle) StyleAttr() mygostyle.Attr {
	t := typeScale[s]
	attrs := []mygostyle.Attr{
		mygostyle.FontSize(t.Size),
		mygostyle.FontWeight(mygostyle.Weight(t.Weight)),
		mygostyle.LetterSpacing(t.Tracking),
	}
	if t.LineHeight > 0 {
		attrs = append(attrs, mygostyle.LineHeight(t.LineHeight))
	}
	if s == NavTitle || s == SheetTitle || s == LargeTitle {
		attrs = append(attrs, theme.DisplayFace())
	}
	if t.Mono {
		attrs = append(attrs, mygostyle.Font("monospace"))
	}
	return mygostyle.Of(attrs...)
}

// Apply sets the size, weight, tracking and family of s on el, which is a
// text element or a container whose texts inherit them.
func (s TextStyle) Apply(el ui.Element) ui.Element {
	return el.Style(s.StyleAttr())
}

func labelColorAttr[C theme.ColorOrRole](s TextStyle, col C) mygostyle.Attr {
	switch ink, color := theme.Follow(col); {
	case ink != nil:
		return mygostyle.TextColor(ink)
	case color != (mygostyle.Color{}):
		return mygostyle.TextColor(color)
	}
	return mygostyle.TextColor(func() mygostyle.Color {
		p := theme.Current()
		switch s {
		case Body, Prose:
			return p.TextSecondary
		case Meta, MetaStrong, Caption, Mono:
			return p.TextMuted
		default:
			return p.Text
		}
	})
}

// Label builds a text in style s and color col, one of theme.Roles to keep to
// the theme. A zero col takes the rank
// the style reads at: Text for titles, TextSecondary for running text,
// TextMuted for meta, caption and mono.
func Label[C theme.ColorOrRole](s TextStyle, text string, col C) ui.Element {
	return s.Apply(ui.Text(text)).Style(labelColorAttr(s, col))
}

// LabelBind builds a reactive text in style s and color col.
func LabelBind[V ui.StringValue, C theme.ColorOrRole](s TextStyle, text V, col C) ui.Element {
	return s.Apply(ui.Text(text)).Style(labelColorAttr(s, col))
}

// CardFill gives el the Card surface: the fill, and in light the one edge
// hairline that separates it from the screen. Set the radius yourself.
func CardFill(el ui.Element, _ theme.Palette) ui.Element {
	return el.Style(
		mygostyle.Background(func() mygostyle.Color { return theme.Current().Card }),
		mygostyle.BorderWidth(func() float32 {
			if !theme.Current().Dark {
				return theme.HairlineWidth
			}
			return 0
		}),
		mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Border }),
	)
}

// PressFill gives a tappable el the press feedback of a row: it fills while
// a finger is on it. The fill is translucent, so it reads on every surface.
func PressFill(el ui.Element, _ theme.Palette) ui.Element {
	return el.Style(
		mygostyle.Dynamic(func() mygostyle.Attr { return mygostyle.Pressed(mygostyle.Background(theme.Current().Active)) }),
		theme.PressFade,
	)
}

// icon draws an SF Symbol name, or svg when it is set.
func icon(name string, svg *ui.SVG, size float32, col mygostyle.Color) {
	switch {
	case svg != nil:
		ui.Icon(svg).Style(mygostyle.Width(size), mygostyle.Height(size), mygostyle.TextColor(col), mygostyle.NoShrink(true))
	case name != "":
		theme.Icon(name, size, col).Style(mygostyle.NoShrink(true))
	}
}

// tappable builds a button whose hit area is at least 44 points high and
// wide around a drawn face h high. face styles the face and builds its
// content. The face fills the hit area's width, so FillWidth or Grow on the
// result widens the face.
func tappable(key any, h float32, face func(face ui.Element, pressed *ui.Signal[bool])) ui.Element {
	hit := ui.ButtonBase()
	if key != nil {
		hit.Key(key)
	}
	hit.Style(mygostyle.Height(max(h, HitMin)), mygostyle.MinWidth(HitMin), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true))
	pressed := ui.NewSignal(false)
	hit.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				pressed.Set(true)
			}
		case ui.PointerRelease, ui.PointerCancel:
			pressed.Set(false)
		}
	})
	hit.Children(func() {
		faceEl := ui.Row().
			Style(
				mygostyle.Height(h),
				mygostyle.Grow(1),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Justify(mygostyle.Center),
				theme.PressFade,
			)
		face(faceEl, pressed)
	})
	return hit
}

// ButtonVariant is the closed set of phone button looks.
type ButtonVariant uint8

const (
	// ButtonSecondary is a neutral filled button, one step above the
	// surface it sits on.
	ButtonSecondary ButtonVariant = iota
	// ButtonPrimary is the accent-filled main action. One per screen or sheet.
	ButtonPrimary
	// ButtonTonal is a 14% tint fill with tint ink: a row action, or a
	// second action that still needs weight. ButtonSpec.Tone picks the tint.
	ButtonTonal
	// ButtonGhost has no face until pressed. Toolbars, icon buttons, "Cancel".
	ButtonGhost
	// ButtonDanger is a ghost button with danger ink.
	ButtonDanger
	// ButtonDangerFilled is the final confirm of a destructive action.
	ButtonDangerFilled
)

// ButtonSpec describes a phone button. With no Label it is a square icon
// button and needs AccessLabel.
type ButtonSpec struct {
	Variant ButtonVariant
	// Compact draws a 36-point face in a 44-point hit area, for an action
	// inside a row, a field or a nav bar. The default is 48 high.
	Compact bool
	// Tone tints a ButtonTonal. The zero value is the accent.
	Tone  theme.Tone
	Icon  string  // SF Symbol name
	SVG   *ui.SVG // an app icon, in place of Icon
	Label string
	// AccessLabel is the accessible name when it is not Label, as for an
	// icon button or a label that changes while busy.
	AccessLabel string
	Loading     bool // a spinner takes the icon's place
	Disabled    bool
}

type buttonFace struct{ fill, ink mygostyle.Color }

func buttonFaceOf(p theme.Palette, spec ButtonSpec, pressed bool, surface mygostyle.Color) buttonFace {
	if spec.Disabled {
		return disabledFace(p, surface)
	}
	fill, down, ink := p.Active, p.SurfacePressed, p.Text
	switch spec.Variant {
	case ButtonPrimary:
		fill, down, ink = p.Accent, p.AccentPressed, p.AccentText
	case ButtonTonal:
		tone := spec.Tone
		if tone == theme.ToneNeutral {
			tone = theme.ToneAccent
		}
		t := p.Tone(tone)
		fill, down, ink = t.Solid.Alpha(tonalAlpha), t.Solid.Alpha(0.24), t.Ink
	case ButtonGhost:
		fill, down, ink = mygostyle.Transparent, p.Active, p.TextSecondary
	case ButtonDanger:
		fill, down, ink = mygostyle.Transparent, p.DangerSoft, p.DangerInk
	case ButtonDangerFilled:
		fill, down, ink = p.DangerDeep, p.DangerDeep.Mix(mygostyle.RGB(0, 0, 0), 0.12), mygostyle.RGB(255, 255, 255)
	}
	if pressed {
		fill = down
	}
	return buttonFace{fill, theme.InkOn(ink, fill, surface)}
}

// disabledFace is neutral for every variant, as on the desktop.
func disabledFace(p theme.Palette, surface mygostyle.Color) buttonFace {
	return buttonFace{p.Hover, theme.InkOn(p.TextMuted, p.Hover, surface)}
}

// ButtonFrame builds a button of spec's variant and size around content the
// caller lays out, as a model chip with a provider tile. content gets the
// ink color; texts inside inherit the label style and ink. Icon, Label and
// Loading of spec are not drawn. Ask Clicked or set OnClick on the result. A
// nil key keeps the positional identity.
func ButtonFrame(key any, spec ButtonSpec, content func(ink mygostyle.Color)) ui.Element {
	return button(key, spec, false, content)
}

// Button builds a phone button from spec. Ask Clicked or set OnClick on the
// result; add FillWidth or Grow for a wide button.
func Button(key any, spec ButtonSpec) ui.Element {
	size := IconRow
	if spec.Compact && spec.Label != "" {
		size = 16
	}
	return button(key, spec, spec.Label == "", func(ink mygostyle.Color) {
		if spec.Loading {
			theme.Spinner(size, ink)
		} else {
			icon(spec.Icon, spec.SVG, size, ink)
		}
		if spec.Label != "" {
			ui.Text(spec.Label).Style(mygostyle.SingleLine(true))
		}
	})
}

func button(key any, spec ButtonSpec, square bool, content func(ink mygostyle.Color)) ui.Element {
	surface := theme.ButtonSurface()
	h, radius, padX, gap, ts := ButtonHeight, RadiusControl, float32(18), float32(8), RowTitle
	if spec.Compact {
		h, radius, padX, gap, ts = CompactHeight, RadiusChip, 12, 6, MetaStrong
	}
	b := tappable(key, h, func(face ui.Element, pressed *ui.Signal[bool]) {
		current := func() buttonFace {
			p := theme.Current()
			return buttonFaceOf(p, spec, pressed.Get(), surface(p))
		}
		ink := func() mygostyle.Color { return current().ink }
		faceAttrs := []mygostyle.Attr{
			mygostyle.Padding(0, padX),
			mygostyle.Gap(gap),
			mygostyle.Radius(radius),
			mygostyle.Background(func() mygostyle.Color { return current().fill }),
			mygostyle.TextColor(ink),
		}
		if !spec.Disabled && (spec.Variant == ButtonPrimary || spec.Variant == ButtonDangerFilled) {
			faceAttrs = append(faceAttrs, mygostyle.Shadow(mygostyle.BoxShadow{Y: 1, Color: mygostyle.RGBA(255, 255, 255, 0.18), Inset: true}))
		}
		if square {
			faceAttrs = append(faceAttrs, mygostyle.Padding(0), mygostyle.Width(h), mygostyle.Grow(0))
		} else {
			// A caller that lets the button shrink cuts its content.
			faceAttrs = append(faceAttrs, mygostyle.MinWidth(0))
		}
		ts.Apply(face).Style(faceAttrs...)
		// An icon takes its color as it is made.
		face.Children(func() { ui.DynamicOn(ink, content) })
	})
	if name := nonEmpty(spec.AccessLabel, spec.Label); name != "" {
		b.Label(name)
	}
	// The disabled face above replaces MyGo's half-opacity dimming.
	return b.Disabled(spec.Disabled).DimDisabled(false)
}

// FloatingButton builds the 56-point accent circle of a screen's one
// floating action, with the accent glow as its shadow. Place it with
// Absolute, 16 from the edges. draw paints the icon in a 24-point box.
func FloatingButton(label string, draw func(pt *ui.Painter, r ui.Rect, color mygostyle.Color)) ui.Element {
	const size = FloatingButtonSize
	b := ui.ButtonBase().
		Style(
			mygostyle.Width(size),
			mygostyle.Height(size),
			mygostyle.Radius(size/2),
			mygostyle.Background(func() mygostyle.Color { return theme.Current().Accent }),
			mygostyle.Dynamic(func() mygostyle.Attr { return mygostyle.Pressed(mygostyle.Background(theme.Current().AccentPressed)) }),
			mygostyle.Shadow(func() []mygostyle.BoxShadow {
				cur := theme.Current()
				return []mygostyle.BoxShadow{
					{X: 0, Y: 1, Blur: 0, Spread: 0, Color: mygostyle.RGBA(255, 255, 255, 0.18), Inset: true},
					{X: 0, Y: 8, Blur: 24, Spread: 0, Color: cur.AccentGlow},
					{X: 0, Y: 2, Blur: 6, Spread: 0, Color: cur.ShadowKey},
				}
			}),
			theme.PressFade,
		).
		Label(label)
	return b.Draw(func(pt *ui.Painter, r ui.Rect) {
		ink := theme.Current().AccentText
		draw(pt, ui.Rect{X: r.X + (r.W-IconTab)/2, Y: r.Y + (r.H-IconTab)/2, W: IconTab, H: IconTab}, ink)
	})
}

// Segment is one segment of a Segmented control.
type Segment struct {
	Label string
	Count string // shown after the label, faint and tabular; "" hides it
	// AccessLabel is the accessible name when it is not Label.
	AccessLabel string
	// Key is the segment's element key. The default is "<key>-<index>".
	Key any
}

// segmentedThumb identifies the thumb of one control across frames, so it
// slides from the old segment to the new one.
type segmentedThumb struct{ key string }

// Segmented builds a one-of-a-few switch whose choices are all visible and
// equally wide: a quiet track and a raised neutral thumb that slides. The
// thumb is never the accent. key names the control, selected is the chosen
// index, and onSelect runs for a new choice, after the selection haptic.
func Segmented(key string, selected int, segments []Segment, onSelect func(int)) ui.Element {
	return segmented(key, selected, segments, mygostyle.Basis(0), false, onSelect)
}

// SegmentedFit is Segmented with segments as wide as what they hold and an
// equal share of the rest, for labels and counts too long for equal widths on
// a small phone.
func SegmentedFit(key string, selected int, segments []Segment, onSelect func(int)) ui.Element {
	return segmented(key, selected, segments, mygostyle.Of(mygostyle.Basis(mygostyle.Auto), mygostyle.Padding(0, 4)), false, onSelect)
}

// SegmentedToggle is SegmentedFit for a filter that may have nothing chosen, -1:
// a tap on the segment that is on calls onSelect with -1. It scrolls sideways
// where it doesn't fit, and scroll keeps its place when it is built again.
func SegmentedToggle(key string, scroll *ui.ScrollState, segments func() []Segment, selected func() int, onSelect func(int)) {
	edgeScrollAt(scroll, ui.ScrollView().Key(key+"-scroll").Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX), mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)), 0, 0, func() {
		ui.Dynamic(func() {
			segmented(key, selected(), segments(), mygostyle.Of(mygostyle.Basis(mygostyle.Auto), mygostyle.Padding(0, 10)), true, onSelect).
				Style(mygostyle.Width(mygostyle.Auto), mygostyle.Grow(1))
		})
	})
}

func segmented(key string, selected int, segments []Segment, width mygostyle.Attr, toggle bool, onSelect func(int)) ui.Element {
	const inset = (HitMin - CompactHeight) / 2
	slide := !theme.ReduceMotion()
	group, item := ui.RoleTabList, ui.RoleTab
	if toggle { // of which none may be on
		group, item = ui.RoleGroup, ui.RoleToggleButton
	}
	return ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(HitMin), mygostyle.NoShrink(true)).
		Role(group).
		Children(func() {
			ui.Box().
				Style(
					mygostyle.Position(mygostyle.Absolute),
					mygostyle.Top(inset),
					mygostyle.Bottom(inset),
					mygostyle.Left(0),
					mygostyle.Right(0),
					mygostyle.Radius(RadiusChip),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().Hover }),
				).
				PassThrough(true)
			for i, seg := range segments {
				idx := i
				on := idx == selected
				segKey := seg.Key
				if segKey == nil {
					segKey = fmt.Sprintf("%s-%d", key, idx)
				}
				inkFn := func() mygostyle.Color {
					cur := theme.Current()
					if on {
						return cur.Text
					}
					return cur.TextMuted
				}
				ui.Row().Key(segKey).
					Style(mygostyle.Grow(1), width, mygostyle.MinWidth(0), mygostyle.Height(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Gap(4)).
					Role(item).
					Label(nonEmpty(seg.AccessLabel, seg.Label)).
					Checked(on).
					OnClick(func() {
						choice := idx
						if on {
							if !toggle {
								return
							}
							choice = -1
						}
						mygo.Haptics.Selection()
						if onSelect != nil {
							onSelect(choice)
						}
					}).
					Children(func() {
						if on {
							thumbAttrs := []mygostyle.Attr{
								mygostyle.Position(mygostyle.Absolute),
								mygostyle.Top(inset + 2),
								mygostyle.Bottom(inset + 2),
								mygostyle.Left(2),
								mygostyle.Right(2),
								mygostyle.ZIndex(-1),
								mygostyle.Radius(RadiusChip - 2),
								mygostyle.Background(func() mygostyle.Color { return theme.Current().Thumb }),
								mygostyle.Shadow(func() []mygostyle.BoxShadow {
									return []mygostyle.BoxShadow{{X: 0, Y: 1, Blur: 3, Spread: 0, Color: theme.Current().CardShadow}}
								}),
								mygostyle.BorderWidth(func() float32 {
									if !theme.Current().Dark {
										return theme.HairlineWidth
									}
									return 0
								}),
								mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Hairline }),
							}
							if slide {
								thumbAttrs = append(thumbAttrs, ui.Animate(&ui.Transition{
									Match:     segmentedThumb{key},
									Position:  true,
									Size:      true,
									Animation: ui.Animation{Duration: theme.MotionBase, Ease: theme.EaseOut},
								}))
							}
							ui.Box().Style(thumbAttrs...).PassThrough(true)
						}
						MetaStrong.Apply(ui.Text(seg.Label)).Style(mygostyle.TextColor(inkFn), mygostyle.SingleLine(true))
						if seg.Count != "" {
							theme.Tabular(MetaStrong.Apply(ui.Text(seg.Count))).Style(
								mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextFaint }),
								mygostyle.SingleLine(true),
								mygostyle.NoShrink(true),
							)
						}
					})
			}
		})
}

// ChoiceChipSpec describes one choice in a row of many.
type ChoiceChipSpec struct {
	Label    string
	Selected bool
	// Leading builds what goes before the label, as a provider tile.
	Leading func()
	// AccessLabel is the accessible name when it is not Label.
	AccessLabel string
}

// ChoiceChip builds one choice of a one-of-many row (host, project, provider
// filter): a quiet fill at rest, the accent tint and accent ink when
// selected. Put the chips in a horizontal ScrollView or a wrapping row with a
// gap of 8. Set OnClick on the result.
func ChoiceChip(key any, spec ChoiceChipSpec) ui.Element {
	return tappable(key, CompactHeight, func(face ui.Element, pressed *ui.Signal[bool]) {
		MetaStrong.Apply(face).Style(
			mygostyle.Padding(0, 12),
			mygostyle.Gap(6),
			mygostyle.Radius(RadiusChip),
			mygostyle.Background(func() mygostyle.Color {
				cur := theme.Current()
				if spec.Selected {
					return cur.Accent.Alpha(tonalAlpha)
				}
				if pressed.Get() {
					return cur.Active
				}
				return cur.Hover
			}),
			mygostyle.TextColor(func() mygostyle.Color {
				cur := theme.Current()
				if spec.Selected {
					return cur.AccentInk
				}
				return cur.TextSecondary
			}),
		)
		face.Children(func() {
			if spec.Leading != nil {
				spec.Leading()
			}
			ui.Text(spec.Label).Style(mygostyle.SingleLine(true))
		})
	}).Label(nonEmpty(spec.AccessLabel, spec.Label)).Checked(spec.Selected)
}

// Chip builds a status, count or tag at phone size from the theme's chip
// spec: tonal for a status, neutral for a count or plain property, dot for a
// label. It is not tappable; a tappable choice is a ChoiceChip.
func Chip(spec theme.ChipSpec) ui.Element {
	colors := func(p theme.Palette) (ink, fill, solid mygostyle.Color) {
		tone := p.Tone(spec.Tone)
		if spec.Hue != (mygostyle.Color{}) {
			tone = p.Tint(spec.Hue)
		}
		if spec.Kind != theme.ChipTonal || spec.Tone == theme.ToneNeutral && spec.Hue == (mygostyle.Color{}) {
			return p.TextSecondary, p.Hover, tone.Solid
		}
		return tone.Ink, tone.Solid.Alpha(tonalAlpha), tone.Solid
	}
	attrs := []mygostyle.Attr{
		mygostyle.Height(24),
		mygostyle.Align(mygostyle.Center),
		mygostyle.Gap(5),
		mygostyle.Radius(theme.PillRadius),
		mygostyle.NoShrink(true),
	}
	if spec.Kind != theme.ChipDot {
		attrs = append(attrs, mygostyle.Padding(0, 9), mygostyle.Background(func() mygostyle.Color { _, fill, _ := colors(theme.Current()); return fill }))
	}
	row := ui.Row().Style(attrs...)
	return row.Children(func() {
		if spec.Kind == theme.ChipDot {
			ui.Box().Style(mygostyle.Width(6), mygostyle.Height(6), mygostyle.Radius(3), mygostyle.Background(func() mygostyle.Color { _, _, solid := colors(theme.Current()); return solid }), mygostyle.NoShrink(true))
		} else if spec.Icon != "" {
			theme.Icon(spec.Icon, 13, theme.Role(func(p theme.Palette) mygostyle.Color { ink, _, _ := colors(p); return ink })).Style(mygostyle.NoShrink(true))
		}
		theme.Tabular(Label(MetaStrong, spec.Label, mygostyle.Color{})).Style(
			mygostyle.TextColor(func() mygostyle.Color { ink, _, _ := colors(theme.Current()); return ink }),
			mygostyle.SingleLine(true),
		)
	})
}

// groupRowStack tracks the row count of the currently building Group so
// nested Groups and RowSeparators work without ui.Local.
var groupRowStack []int

// Group builds a list on a Card surface with radius 14. Its rows are
// GroupRows, or custom rows that each start with RowSeparator.
func Group(rows func()) ui.Element {
	g := theme.SurfaceColumn(theme.Roles.Card).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Radius(RadiusGroup), mygostyle.Overflow(mygostyle.Clip), mygostyle.NoShrink(true))
	return CardFill(g, theme.Palette{}).Children(func() {
		groupRowStack = append(groupRowStack, 0)
		defer func() {
			if len(groupRowStack) > 0 {
				groupRowStack = groupRowStack[:len(groupRowStack)-1]
			}
		}()
		rows()
	})
}

// RowSeparator draws the hairline above a row in a Group, inset points from
// the leading edge so it starts at the row's text. It draws nothing above
// the first row. GroupRow calls it; call it first in a custom row.
func RowSeparator(inset float32) {
	if len(groupRowStack) == 0 {
		return
	}
	idx := len(groupRowStack) - 1
	groupRowStack[idx]++
	if groupRowStack[idx] > 1 {
		theme.Divider().Style(mygostyle.Margin(0, 0, 0, inset))
	}
}

// IconTile builds the 28-point leading tile of a GroupRow: an SF Symbol
// name, or svg when it is set, on a quiet fill.
func IconTile(name string, svg *ui.SVG) ui.Element {
	return ui.Row().Style(
		mygostyle.Width(leadingSlot),
		mygostyle.Height(leadingSlot),
		mygostyle.Align(mygostyle.Center),
		mygostyle.Justify(mygostyle.Center),
		mygostyle.Radius(8),
		mygostyle.Background(func() mygostyle.Color { return theme.Current().Hover }),
		mygostyle.NoShrink(true),
	).Children(func() {
		icon(name, svg, 16, mygostyle.Palette.TextMuted)
	})
}

// leadingSlot is the width of a row's leading slot and rowGap the gap after
// it, so the titles of a group line up whatever leads each row.
const (
	leadingSlot float32 = 28
	rowGap      float32 = 12
)

// GroupRowSpec describes a row in a Group.
type GroupRowSpec struct {
	// Leading builds the leading slot, 28 wide and centered: an IconTile,
	// a theme.ProviderTile at 28 or a StatusGlyph.
	Leading  func()
	Title    string
	Wrap     bool   // a long title takes two lines instead of being cut short
	Subtitle string // a second line in Meta
	Value    string // trailing text in Meta, as a state or a count; a long one is cut
	// Trailing builds a trailing control: a switch, a compact Button, a Chip.
	Trailing func()
	Chevron  bool // the row goes somewhere
	Checked  bool // the selected row of a list: an accent checkmark
	// AccessLabel is the accessible name. The default is "Title, Subtitle".
	AccessLabel string
	// Static makes the row not tappable, as a row that only holds a switch.
	Static bool
}

// GroupRow builds a row in a Group: 52 high, or 64 with a subtitle. Set
// OnClick on the result. A nil key keeps the positional identity.
func GroupRow(key any, spec GroupRowSpec) ui.Element {
	inset := ScreenMargin
	if spec.Leading != nil {
		inset += leadingSlot + rowGap
	}
	RowSeparator(inset)
	minH := RowHeight
	if spec.Subtitle != "" {
		minH = RowHeightTwoLine
	}
	row := ui.Row().
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(minH), mygostyle.Padding(10, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center))
	if key != nil {
		row.Key(key)
	}
	if !spec.Static {
		label := spec.AccessLabel
		if label == "" {
			label = spec.Title
			if spec.Subtitle != "" {
				label += ", " + spec.Subtitle
			}
		}
		PressFill(row.Role(ui.RoleButton).Label(label), theme.Palette{})
	}
	return row.Children(func() {
		if spec.Leading != nil {
			ui.Row().Style(mygostyle.Width(leadingSlot), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(spec.Leading)
		}
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
			title := Label(RowTitle, spec.Title, mygostyle.Color{})
			if spec.Wrap {
				title.Style(mygostyle.MaxLines(2))
			} else {
				title.Style(mygostyle.SingleLine(true))
			}
			if spec.Subtitle != "" {
				Label(Meta, spec.Subtitle, mygostyle.Color{}).Style(mygostyle.MaxLines(3))
			}
		})
		if spec.Value != "" {
			theme.Tabular(Label(Meta, spec.Value, mygostyle.Color{})).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true), mygostyle.MaxWidth(mygostyle.Percent(40)))
		}
		if spec.Trailing != nil {
			spec.Trailing()
		}
		if spec.Checked {
			theme.Icon("checkmark", 16, mygostyle.Palette.Accent).Style(mygostyle.NoShrink(true))
		}
		if spec.Chevron {
			theme.Icon("chevron.right", 13, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
		}
	})
}

// SectionLabel builds the caption above a Group from the theme's spec: title,
// optional count, optional trailing actions. It is inset 4 from the group
// edge and sits 8 above the group; put it in the same column as the group
// with no gap.
func SectionLabel(spec theme.SectionLabelSpec) ui.Element {
	return ui.Row().
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, 4, LabelGap, 4), mygostyle.Gap(6), mygostyle.NoShrink(true)).
		Children(func() {
			if spec.Dot.A > 0 {
				theme.Dot(spec.Dot)
			}
			Label(Caption, spec.Title, mygostyle.Color{}).Style(mygostyle.SingleLine(true))
			if spec.Count != "" {
				theme.Tabular(Label(Caption, spec.Count, mygostyle.Color{})).Style(
					mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextFaint }),
					mygostyle.SingleLine(true),
				)
			}
			if spec.Trailing != nil {
				ui.Box().Style(mygostyle.Grow(1))
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(4), mygostyle.NoShrink(true)).Children(spec.Trailing)
			}
		})
}

// FieldSpec describes a text field.
type FieldSpec struct {
	Label string // shown above the field; also the accessible name
	// Leading builds what goes before the text, as a magnifier.
	Leading func()
	// Trailing builds what goes inside the trailing edge, as a compact
	// ghost Button reading "Show" or "Clear".
	Trailing func()
	Mono     bool
	// OnCard is for a field inside a card, which has the same color: it shows
	// its edge in dark mode too.
	OnCard bool
}

// Field builds a single-line text field 48 high on the Card surface, with
// the accent ring while focused. key names the input. The result is the
// input itself: chain Placeholder, Keyboard, Password, OnChange and OnSubmit
// on it before calling Element methods. The field fills the width of its parent.
func Field(key any, value *ui.Signal[string], spec FieldSpec) *ui.TextInputElement {
	var in *ui.TextInputElement
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(LabelGap), mygostyle.NoShrink(true)).Children(func() {
		if spec.Label != "" {
			Label(Meta, spec.Label, mygostyle.Color{}).Style(mygostyle.Padding(0, 4))
		}
		frame := ui.Row().
			Style(
				mygostyle.Width(mygostyle.Fill),
				mygostyle.Height(FieldHeight),
				mygostyle.Padding(0, 4, 0, 14),
				mygostyle.Gap(10),
				mygostyle.Align(mygostyle.Center),
				mygostyle.Radius(RadiusControl),
				mygostyle.Background(func() mygostyle.Color { return theme.Current().Card }),
				mygostyle.BorderWidth(func() float32 {
					if spec.OnCard || !theme.Current().Dark {
						return theme.HairlineWidth
					}
					return 0
				}),
				mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Border }),
				mygostyle.Dynamic(func() mygostyle.Attr {
					p := theme.Current()
					return mygostyle.FocusWithin(
						mygostyle.BorderWidth(theme.HairlineWidth),
						mygostyle.BorderColor(p.FocusRing),
						mygostyle.Shadow(mygostyle.BoxShadow{Spread: 3, Color: p.Accent.Alpha(0.16)}),
					)
				}),
				theme.PressFade,
			)
		frame.Children(func() {
			if spec.Leading != nil {
				spec.Leading()
			}
			in = ui.TextInputBase(value)
			if key != nil {
				in.Key(key)
			}
			textAttr := mygostyle.Of(RowTitle.StyleAttr(), mygostyle.FontWeight(mygostyle.Weight(typeScale[Body].Weight)))
			if spec.Mono {
				textAttr = Mono.StyleAttr()
			}
			in.Style(
				mygostyle.Grow(1),
				mygostyle.Basis(0),
				mygostyle.MinWidth(0),
				mygostyle.Height(mygostyle.Fill),
				textAttr,
				mygostyle.TextColor(func() mygostyle.Color { return theme.Current().Text }),
				mygostyle.PlaceholderColor(func() mygostyle.Color { return theme.Current().TextMuted }),
			)
			if spec.Label != "" {
				in.Label(spec.Label)
			}
			if spec.Trailing != nil {
				spec.Trailing()
			} else {
				ui.Box().Style(mygostyle.Width(10))
			}
		})
	})
	return in
}

// Status is what the leading glyph of a thread or agent row says.
type Status uint8

const (
	StatusIdle       Status = iota // read and at rest: a faint dot
	StatusUnread                   // at rest with something new: a hollow dot in the accent
	StatusOff                      // switched off: a hollow dot
	StatusRunning                  // an agent is working: activity display
	StatusBackground               // its work in the background runs: the display stands still
	StatusNeedsYou                 // waiting for the user: an amber dot
	StatusSettled                  // done: a check
	StatusFailed                   // a danger dot
)

// StatusGlyph builds the leading status of a thread or agent row in a fixed
// 20-point column, so titles line up down the list.
func StatusGlyph(s Status) ui.Element {
	return ui.Row().Style(mygostyle.Width(IconRow), mygostyle.Height(IconRow), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
		switch s {
		case StatusRunning:
			theme.Activity(16, true)
		case StatusBackground:
			theme.Activity(16, false)
		case StatusNeedsYou:
			theme.Lamp(mygostyle.Palette.Warning)
		case StatusSettled:
			theme.Icon("checkmark", 14, mygostyle.Palette.Success)
		case StatusFailed:
			theme.Lamp(mygostyle.Palette.Danger)
		case StatusUnread, StatusOff:
			ui.Box().Style(
				mygostyle.Width(8),
				mygostyle.Height(8),
				mygostyle.Radius(4),
				mygostyle.BorderWidth(1.5),
				mygostyle.BorderColor(func() mygostyle.Color {
					if s == StatusUnread {
						return theme.Current().Accent
					}
					return theme.Current().TextMuted
				}),
			)
		default:
			ui.Box().Style(mygostyle.Width(6), mygostyle.Height(6), mygostyle.Radius(3), mygostyle.Background(func() mygostyle.Color { return theme.Current().TextFaint }))
		}
	})
}

// Notice builds an inline status line: a small icon and Meta text in the
// ink of tone. Danger and warning show a warning triangle, success a check.
// Use it for a form error, a row warning, a result. It is never pure red.
func Notice(tone theme.Tone, text string) ui.Element {
	name := "exclamationmark.triangle"
	if tone == theme.ToneSuccess {
		name = "checkmark"
	}
	return ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Align(mygostyle.Start), mygostyle.Padding(0, 4)).Children(func() {
		theme.Icon(name, 14, theme.ToneInk(tone)).Style(mygostyle.NoShrink(true), mygostyle.Margin(2, 0, 0, 0))
		Label(Meta, text, mygostyle.Color{}).Style(
			mygostyle.TextColor(func() mygostyle.Color { return theme.Current().Tone(tone).Ink }),
			mygostyle.Grow(1),
			mygostyle.Basis(0),
		)
	})
}

// sheetNotice says in a sheet what came of its button, such as why nothing was
// saved. It goes beside the part that scrolls, never in it: there the user may
// have scrolled past it, and the button would seem to do nothing. top is the room
// above it. A long text scrolls in it, so that it leaves the form its room and
// its button, also above a keyboard.
func sheetNotice(top float32, says func() (tone theme.Tone, text string)) {
	type said struct {
		tone theme.Tone
		text string
	}
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	ui.DynamicOn(func() said {
		tone, text := says()
		return said{tone, text}
	}, func(now said) {
		if now.text != "" {
			sheetInset().Style(mygostyle.Padding(top, ScreenMargin, 8, ScreenMargin)).Children(func() {
				line := ui.ShapeText("x", Meta.StyleAttr(), 0).Height
				ui.ScrollView().Key("mobile-sheet-notice").Style(mygostyle.Dynamic(func() mygostyle.Attr {
					// Half a line at the end shows that there is more.
					lines := float32(int((window.Get().Height - safe.Get().Bottom) / 4 / line))
					return mygostyle.Of(mygostyle.Width(mygostyle.Fill), mygostyle.MaxHeight(max(lines-0.5, 1.5)*line))
				})).Children(func() { Notice(now.tone, now.text) })
			})
		}
	})
}

// notSaved is the sheetNotice of a form with a problem, or "".
func notSaved(problem *ui.Signal[string]) func() (theme.Tone, string) {
	return func() (theme.Tone, string) {
		why := problem.Get()
		if why != "" {
			why = "Not saved. " + why
		}
		return theme.ToneDanger, why
	}
}

// EmptyState builds a centered empty state at phone size from the theme's
// spec: the icon in a circle over a soft accent glow, a title, one line, and
// one action. Hints are for keyboards and are not drawn.
func EmptyState(spec theme.EmptyStateSpec) ui.Element {
	return ui.Column().
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(48, 32)).
		Children(func() {
			if spec.Icon != "" {
				theme.OrbitIcon(spec.Icon, 108, IconTab).Style(mygostyle.Margin(0, 0, 20, 0))
			}
			Label(NavTitle, spec.Title, mygostyle.Color{}).Style(mygostyle.TextAlign(mygostyle.Center))
			if spec.Body != "" {
				Label(Body, spec.Body, mygostyle.Color{}).
					Style(mygostyle.TextAlign(mygostyle.Center), mygostyle.LineHeight(1.4), mygostyle.MaxWidth(300), mygostyle.Balance(true), mygostyle.Margin(6, 0, 0, 0))
			}
			if spec.Action != nil {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Margin(20, 0, 0, 0)).Children(spec.Action)
			}
		})
}

// searchField is a Field to search a list, with a button that clears it.
func searchField(key string, value *ui.Signal[string], placeholder, label string) *ui.TextInputElement {
	in := Field(key, value, FieldSpec{
		Leading: func() {
			theme.Icon("magnifyingglass", IconRow, mygostyle.Palette.TextMuted).Style(mygostyle.NoShrink(true))
		},
		Trailing: func() {
			ui.Show(func() bool { return strings.TrimSpace(value.Get()) != "" }, func() {
				Button(key+"-clear", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear", AccessLabel: "Clear search"}).
					OnClick(func() { value.Set("") })
			}, func() { ui.Box().Style(mygostyle.Width(10)) })
		},
	})
	in.Placeholder(placeholder).ReturnKey(ui.ReturnSearch).Label(label)
	return in
}

// loadingState stands for a list that the hub has not sent yet.
func loadingState(text string) {
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(12), mygostyle.Padding(48, 0)).Children(func() {
		theme.Spinner(IconTab, theme.Current().TextMuted)
		Label(Body, text, mygostyle.Color{})
	})
}

// SheetSpec describes a bottom sheet.
type SheetSpec struct {
	// Detents are the heights it rests at, as fractions of the window's.
	// While the keyboard is up they are as high as it takes to write.
	Detents []float32
	// DetentsFunc returns them instead, for a sheet that fits its content.
	DetentsFunc func() []float32
	// Title and Subtitle draw a fixed header. Leave Title empty for a
	// sheet whose content draws its own title in SheetTitle.
	Title    string
	Subtitle string
	// Label names the sheet for assistive technology. The default is Title.
	Label string
}

// detentsAbove returns detents, raised so that above a keyboard as high as
// bottom there is room for a title and a field.
func detentsAbove(detents []float32, bottom, window float32) []float32 {
	const keyboard, room, most = 120, 280, 0.92
	if bottom <= keyboard {
		return detents
	}
	least := min((bottom+room)/max(window, 1), most)
	out := make([]float32, len(detents))
	for i, d := range detents {
		out[i] = max(d, least)
	}
	return out
}

// sheetGrabberHeight is the room the grabber takes, with its margins.
const sheetGrabberHeight float32 = 20

// openSheet is a sheet that is open, for the toasts, which stay above it.
type openSheet struct {
	tall func() float32 // the part of the window that it takes at most
}

// openSheets are the sheets that are open in a Shell's window.
type openSheets struct {
	list   []*openSheet
	opened int // how often one did
}

// noteSheet has s.sheets list a sheet while it is open.
func (s *Shell) noteSheet(open *ui.Signal[bool], detents func() []float32) {
	c := ui.Current()
	ui.Effect(func() {
		if !open.Get() {
			return
		}
		sheet, gone := &openSheet{func() float32 { return slices.Max(detents()) }}, false
		c.Post(func() { // once the sheet is there, for the toasts to go above it
			if !gone {
				was := s.sheets.Peek()
				s.sheets.Set(openSheets{append(slices.Clone(was.list), sheet), was.opened + 1})
			}
		})
		ui.OnCleanup(func() {
			gone = true
			was := s.sheets.Peek()
			if i := slices.Index(was.list, sheet); i >= 0 {
				s.sheets.Set(openSheets{slices.Delete(slices.Clone(was.list), i, i+1), was.opened})
			}
		})
	})
}

// Sheet shows the phone bottom sheet of s while open is true: the Popover surface with a
// top radius of 20, the grabber, a scrim behind, and the optional title.
// content fills the rest; give it a side padding of ScreenMargin. A sheet
// has at most one ButtonPrimary.
func Sheet(s *Shell, open *ui.Signal[bool], spec SheetSpec, content func()) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	detents := spec.DetentsFunc
	if detents == nil && len(spec.Detents) > 0 {
		detents = func() []float32 { return detentsAbove(spec.Detents, safe.Get().Bottom, window.Get().Height) }
	}
	if detents == nil {
		detents = func() []float32 { return []float32{0.5} } // MyGo's default
	}
	theme.CoverWhile(open)
	s.noteSheet(open, detents)
	umobile.Sheet(open, umobile.SheetOptions{
		DetentsFunc: detents,
		NoGrabber:   true,
		Background:  mygostyle.Transparent,
		Label:       nonEmpty(spec.Label, spec.Title),
	}, func() {
		// The sheet pads its content above the home indicator, so the
		// surface is painted past it, down to the screen's edge.
		radii := [4]float32{RadiusSheet, RadiusSheet, 0, 0}
		panel := theme.SurfaceColumn(theme.Roles.Popover).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Background(mygostyle.Transparent)).
			Draw(func(pt *ui.Painter, r ui.Rect) {
				p := theme.Current()
				bottom := safe.Peek().Bottom
				r.H += bottom
				pt.FillRadii(r, radii, theme.Over(p.PopoverBorder, p.Popover))
				r.Y, r.H = r.Y+theme.HairlineWidth, r.H-theme.HairlineWidth
				pt.FillRadii(r, radii, p.Popover)
			})
		ui.Effect(func() {
			safe.Get()
			panel.Repaint()
		})
		panel.Children(func() {
			ui.Box().
				Style(
					mygostyle.Width(36),
					mygostyle.Height(4),
					mygostyle.Radius(2),
					mygostyle.Background(func() mygostyle.Color { return theme.Current().TextFaint.Alpha(0.4) }),
					mygostyle.AlignSelf(mygostyle.Center),
					mygostyle.Margin(8, 0, 8, 0),
					mygostyle.NoShrink(true),
				)
			if spec.Title != "" {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(4, ScreenMargin, 16, ScreenMargin), mygostyle.Gap(4), mygostyle.NoShrink(true)).Children(func() {
					// It has the focus first. A field would open the keyboard
					// over the sheet; one that should asks for it (AutoFocus).
					Label(SheetTitle, spec.Title, mygostyle.Color{}).Role(ui.RoleHeading).Level(1).TabStop(false)
					if spec.Subtitle != "" {
						Label(Body, spec.Subtitle, mygostyle.Color{})
					}
				})
			}
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(content)
		})
	})
}

// edgeFade is how much of a sideways row's width fades at an edge that has
// more to scroll.
const edgeFade float32 = 0.12

// edgeScroll fills scroll, a horizontal ui.ScrollView, with items in one row
// inset by inset and spaced by gap. It fades an edge only while there is
// more to scroll that way, so a cut chip reads as "scroll for more".
func edgeScroll(scroll ui.Element, inset, gap float32, items func()) {
	edgeScrollAt(ui.NewScrollState(), scroll, inset, gap, items)
}

// edgeScrollAt is edgeScroll with its place in sc, which can outlive the row.
func edgeScrollAt(sc *ui.ScrollState, scroll ui.Element, inset, gap float32, items func()) {
	scroll.TrackScroll(sc)
	ui.Effect(func() {
		x := sc.X()
		black := mygostyle.RGB(0, 0, 0)
		lead, trail := black, black
		if x > 0.5 {
			lead = mygostyle.Transparent
		}
		if x < sc.MaxX()-0.5 {
			trail = mygostyle.Transparent
		}
		if lead == black && trail == black {
			scroll.Mask()
			return
		}
		scroll.Mask(ui.Mask{Image: ui.LinearGradient{
			Angle: 90,
			Stops: []ui.GradientStop{
				{Color: lead, At: 0},
				{Color: black, At: edgeFade},
				{Color: black, At: 1 - edgeFade},
				{Color: trail, At: 1},
			},
		}})
	})
	scroll.Children(func() {
		ui.Row().Style(mygostyle.Padding(0, inset, 0, inset), mygostyle.Gap(gap), mygostyle.Align(mygostyle.Center)).Children(items)
	})
}

// groupSection draws a SectionLabel over a Group, keyed by key. count is the
// label's faint count, or "" for none.
func groupSection(key, title, count string, rows func()) {
	ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.NoShrink(true)).Children(func() {
		SectionLabel(theme.SectionLabelSpec{Title: title, Count: count})
		Group(rows)
	})
}

// sheetInset builds a column that holds sheet content at the screen margin.
// Rows that scroll sideways sit outside it, so they run to the sheet's edges.
func sheetInset() ui.Element {
	return ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, ScreenMargin), mygostyle.NoShrink(true))
}
