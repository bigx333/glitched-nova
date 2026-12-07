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
	LargeTitle                  // 28 / 600 / -0.5: onboarding hero, "What should we build?"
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
	LargeTitle: {Size: 28, Weight: 600, Tracking: -0.5},
	Mono:       {Size: 13.5, Weight: 400, Mono: true},
	Prose:      {Size: 16, Weight: 400, LineHeight: 1.5},
}

// Apply sets the size, weight, tracking and family of s on el, which is a
// text element or a container whose texts inherit them.
func (s TextStyle) Apply(el ui.Element) ui.Element {
	t := typeScale[s]
	el.FontSize(t.Size).FontWeight(t.Weight).LetterSpacing(t.Tracking)
	if t.LineHeight > 0 {
		el.LineHeight(t.LineHeight)
	}
	if t.Mono {
		el.Font("monospace")
	}
	return el
}

// Label builds a text in style s and color col. A zero col takes the rank
// the style reads at: Text for titles, TextSecondary for running text,
// TextMuted for meta, caption and mono.
func Label(s TextStyle, text string, col mygostyle.Color) ui.Element {
	if col == (mygostyle.Color{}) {
		p := theme.Current()
		switch s {
		case Body, Prose:
			col = p.TextSecondary
		case Meta, MetaStrong, Caption, Mono:
			col = p.TextMuted
		default:
			col = p.Text
		}
	}
	return s.Apply(ui.Text(text)).Style(mygostyle.TextColor(col))
}

// CardFill gives el the Card surface: the fill, and in light the one edge
// hairline that separates it from the screen. Set the radius yourself.
func CardFill(el ui.Element, p theme.Palette) ui.Element {
	el.Background(p.Card)
	if !p.Dark {
		el.Border(theme.HairlineWidth, p.Border)
	}
	return el
}

// PressFill gives a tappable el the press feedback of a row: it fills while
// a finger is on it. The fill is translucent, so it reads on every surface.
func PressFill(el ui.Element, p theme.Palette) ui.Element {
	if el.Pressed() {
		el.Background(p.Active)
	}
	return el.Transition(theme.PressFade)
}

// icon draws an SF Symbol name, or svg when it is set.
func icon(name string, svg *ui.SVG, size float32, col mygostyle.Color) {
	// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	switch {
	case svg != nil:
		ui.Icon(svg).Size(size, size).Style(mygostyle.TextColor(col), mygostyle.NoShrink(true))
	case name != "":
		theme.Icon(name, size, col).Shrink(0)
	}
}

// tappable builds a button whose hit area is at least 44 points high and
// wide around a drawn face h high. face styles the face and builds its
// content. The face fills the hit area's width, so FillWidth or Grow on the
// result widens the face.
func tappable(key any, h float32, face func(face ui.Element, pressed bool)) ui.Element {
	c := ui.Current()
	if key != nil {
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		c = c.Key(key)
	}
	hit := ui.ButtonBase().
		Style(mygostyle.Height(max(h, HitMin)), mygostyle.MinWidth(HitMin), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true))
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	pressed := hit.Pressed()
	hit.Children(func() {
		// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
		face(ui.Row().
			Style(mygostyle.Height(h), mygostyle.Grow(1), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).
			Transition(theme.PressFade), pressed)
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

type buttonFace struct{ fill, pressed, ink mygostyle.Color }

func buttonFaceOf(p theme.Palette, v ButtonVariant, tone theme.Tone) buttonFace {
	switch v {
	case ButtonPrimary:
		return buttonFace{p.Accent, p.AccentPressed, p.AccentText}
	case ButtonTonal:
		if tone == theme.ToneNeutral {
			tone = theme.ToneAccent
		}
		t := p.Tone(tone)
		return buttonFace{t.Solid.Alpha(tonalAlpha), t.Solid.Alpha(0.24), t.Ink}
	case ButtonGhost:
		return buttonFace{mygostyle.Transparent, p.Active, p.TextSecondary}
	case ButtonDanger:
		return buttonFace{mygostyle.Transparent, p.DangerSoft, p.DangerInk}
	case ButtonDangerFilled:
		return buttonFace{p.DangerDeep, p.DangerDeep.Mix(mygostyle.RGB(0, 0, 0), 0.12), mygostyle.RGB(255, 255, 255)}
	}
	return buttonFace{p.Active, p.SurfacePressed, p.Text}
}

// disabledFace is the face of every disabled button: neutral, whatever the
// variant. TextFaint alone falls under 3:1 on the Hover fill in dark, so the
// ink leans a third toward TextMuted.
func disabledFace(p theme.Palette) buttonFace {
	return buttonFace{p.Hover, p.Hover, p.TextFaint.Mix(p.TextMuted, 0.35)}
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
	p := theme.Current()
	f := buttonFaceOf(p, spec.Variant, spec.Tone)
	if spec.Disabled {
		f = disabledFace(p)
	}
	h, radius, padX, gap, style := ButtonHeight, RadiusControl, float32(18), float32(8), RowTitle
	if spec.Compact {
		h, radius, padX, gap, style = CompactHeight, RadiusChip, 12, 6, MetaStrong
	}
	b := tappable(key, h, func(face ui.Element, pressed bool) {
		fill := f.fill
		if pressed {
			fill = f.pressed
		}
		// TODO(mygo 1.0): .Background(fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .TextColor(f.ink) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		style.Apply(face).Style(mygostyle.Padding(0, padX), mygostyle.Gap(gap), mygostyle.Radius(radius), mygostyle.Background(fill), mygostyle.TextColor(f.ink))
		if !spec.Disabled && (spec.Variant == ButtonPrimary || spec.Variant == ButtonDangerFilled) {
			face.InsetShadow(0, 1, 0, 0, mygostyle.RGBA(255, 255, 255, 0.18))
		}
		if square {
			face.Padding(0).Width(h).Grow(0)
		} else {
			// A caller that lets the button shrink cuts its content.
			face.MinWidth(0)
		}
		face.Children(func() { content(f.ink) })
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
	p := theme.Current()
	const size = FloatingButtonSize
	// TODO(mygo 1.0): .Background(p.Accent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Shadow(p.AccentGlow) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Shadow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Shadow(p.ShadowKey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Shadow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	b := ui.ButtonBase().
		Size(size, size).
		Style(mygostyle.Radius(size/2), mygostyle.Background(p.Accent), mygostyle.Shadow(mygostyle.BoxShadow{X: 0, Y: 1, Blur: 0, Spread: 0, Color: mygostyle.RGBA(255, 255, 255, 0.18), Inset: true}, mygostyle.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: p.AccentGlow}, mygostyle.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: 0, Color: p.ShadowKey})).
		Label(label).
		Transition(theme.PressFade)
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	if b.Pressed() {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		b.Background(p.AccentPressed)
	}
	ink := p.AccentText
	return b.Draw(func(pt *ui.Painter, r ui.Rect) {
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
	p := theme.Current()
	const inset = (HitMin - CompactHeight) / 2
	slide := !theme.ReduceMotion()
	return ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(HitMin), mygostyle.NoShrink(true)).
		Role(ui.RoleTabList).
		Children(func() {
			// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().
				Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(inset), mygostyle.Bottom(inset), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Radius(RadiusChip), mygostyle.Background(p.Hover)).
				PassThrough(true)
			for i, seg := range segments {
				on := i == selected
				segKey := seg.Key
				if segKey == nil {
					segKey = fmt.Sprintf("%s-%d", key, i)
				}
				ink := p.TextMuted
				if on {
					ink = p.Text
				}
				ui.Row().Key(segKey).
					Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Height(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Gap(4)).
					Role(ui.RoleTab).
					Label(nonEmpty(seg.AccessLabel, seg.Label)).
					Checked(on).
					OnClick(func() {
						if !on {
							mygo.Haptics.Selection()
							if onSelect != nil {
								onSelect(i)
							}
						}
					}).
					Children(func() {
						if on {
							// TODO(mygo 1.0): .Background(p.Thumb) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							// TODO(mygo 1.0): .Shadow(p.CardShadow) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Shadow(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							thumb := ui.Box().
								Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(inset+2), mygostyle.Bottom(inset+2), mygostyle.Left(2), mygostyle.Right(2), mygostyle.ZIndex(-1), mygostyle.Radius(RadiusChip-2), mygostyle.Background(p.Thumb), mygostyle.Shadow(mygostyle.BoxShadow{X: 0, Y: 1, Blur: 3, Spread: 0, Color: p.CardShadow})).PassThrough(true)

							if !p.Dark {
								// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
								thumb.Border(theme.HairlineWidth, p.Hairline)
							}
							if slide {
								// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
								// TODO(mygo 1.0): an element's transition is the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…) in 1.0: as the old one, name Position, Size, Colors and Shadow where it named nothing, and give it Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut} where it had no Duration (see docs/ui/migration.md#animation)
								thumb.Transition(ui.ElementTransition{
									Match:    segmentedThumb{key},
									Duration: theme.MotionBase,
									Ease:     theme.EaseOut,
								})
							}
						}
						Label(MetaStrong, seg.Label, ink).Style(mygostyle.SingleLine(true))
						if seg.Count != "" {
							theme.Tabular(Label(MetaStrong, seg.Count, p.TextFaint)).SingleLine().Shrink(0)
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
// selected. Put the chips in a ui.ScrollHorizontal or a wrapping row with a
// gap of 8. Ask Clicked or set OnClick on the result.
func ChoiceChip(key any, spec ChoiceChipSpec) ui.Element {
	p := theme.Current()
	fill, ink := p.Hover, p.TextSecondary
	if spec.Selected {
		fill, ink = p.Accent.Alpha(tonalAlpha), p.AccentInk
	}
	return tappable(key, CompactHeight, func(face ui.Element, pressed bool) {
		if pressed && !spec.Selected {
			fill = p.Active
		}
		// TODO(mygo 1.0): .Background(fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .TextColor(ink) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		MetaStrong.Apply(face).Style(mygostyle.Padding(0, 12), mygostyle.Gap(6), mygostyle.Radius(RadiusChip), mygostyle.Background(fill), mygostyle.TextColor(ink))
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
	p := theme.Current()
	tone := p.Tone(spec.Tone)
	if spec.Hue != (mygostyle.Color{}) {
		tone = p.Tint(spec.Hue)
	}
	ink, fill := tone.Ink, tone.Solid.Alpha(tonalAlpha)
	if spec.Kind != theme.ChipTonal || spec.Tone == theme.ToneNeutral && spec.Hue == (mygostyle.Color{}) {
		ink, fill = p.TextSecondary, p.Hover
	}
	row := ui.Row().
		Style(mygostyle.Height(24), mygostyle.Align(mygostyle.Center), mygostyle.Gap(5), mygostyle.Radius(theme.PillRadius), mygostyle.NoShrink(true))
	if spec.Kind != theme.ChipDot {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		row.Padding(0, 9).Background(fill)
	}
	return row.Children(func() {
		if spec.Kind == theme.ChipDot {
			theme.Dot(tone.Solid)
		} else if spec.Icon != "" {
			theme.Icon(spec.Icon, 13, ink)
		}
		theme.Tabular(Label(MetaStrong, spec.Label, ink)).SingleLine()
	})
}

// groupRows counts the rows of the Group being built, so RowSeparator can
// skip the first.
type groupRows struct{ n int }

type groupRowsKey struct{}

// Group builds a list on a Card surface with radius 14. Its rows are
// GroupRows, or custom rows that each start with RowSeparator.
func Group(rows func()) ui.Element {
	c := ui.Current()
	p := theme.Current()
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	count := ui.Local(c.Root(), groupRowsKey{}, func() groupRows { return groupRows{} })
	g := ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Radius(RadiusGroup), mygostyle.Overflow(mygostyle.Clip), mygostyle.NoShrink(true))
	return CardFill(g, p).Children(func() {
		count.n = 0
		rows()
	})
}

// RowSeparator draws the hairline above a row in a Group, inset points from
// the leading edge so it starts at the row's text. It draws nothing above
// the first row. GroupRow calls it; call it first in a custom row.
func RowSeparator(inset float32) {
	c := ui.Current()
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	count := ui.Local(c.Root(), groupRowsKey{}, func() groupRows { return groupRows{} })
	count.n++
	if count.n > 1 {
		theme.Divider().Margin(0, 0, 0, inset)
	}
}

// IconTile builds the 28-point leading tile of a GroupRow: an SF Symbol
// name, or svg when it is set, on a quiet fill.
func IconTile(name string, svg *ui.SVG) ui.Element {
	p := theme.Current()
	// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Row().Size(leadingSlot, leadingSlot).Style(mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(8), mygostyle.Background(p.Hover), mygostyle.NoShrink(true)).Children(func() {
		icon(name, svg, 16, p.TextSecondary)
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
	Subtitle string // a second line in Meta
	Value    string // trailing text in Meta, as a state or a count
	// Trailing builds a trailing control: a switch, a compact Button, a Chip.
	Trailing func()
	Chevron  bool // the row goes somewhere
	Checked  bool // the selected row of a list: an accent checkmark
	// AccessLabel is the accessible name. The default is "Title, Subtitle".
	AccessLabel string
	// Static makes the row not tappable, as a row that only holds a switch.
	Static bool
}

// GroupRow builds a row in a Group: 52 high, or 64 with a subtitle. Ask
// Clicked or set OnClick on the result. A nil key keeps the positional
// identity.
func GroupRow(key any, spec GroupRowSpec) ui.Element {
	c := ui.Current()
	p := theme.Current()
	inset := ScreenMargin
	if spec.Leading != nil {
		inset += leadingSlot + rowGap
	}
	RowSeparator(inset)
	if key != nil {
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		c = c.Key(key)
	}
	minH := RowHeight
	if spec.Subtitle != "" {
		minH = RowHeightTwoLine
	}
	row := ui.Row().
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(minH), mygostyle.Padding(10, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center))
	if !spec.Static {
		label := spec.AccessLabel
		if label == "" {
			label = spec.Title
			if spec.Subtitle != "" {
				label += ", " + spec.Subtitle
			}
		}
		PressFill(row.Role(ui.RoleButton).Label(label), p)
	}
	return row.Children(func() {
		if spec.Leading != nil {
			ui.Row().Style(mygostyle.Width(leadingSlot), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(spec.Leading)
		}
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
			Label(RowTitle, spec.Title, p.Text).Style(mygostyle.SingleLine(true))
			if spec.Subtitle != "" {
				Label(Meta, spec.Subtitle, p.TextMuted).Style(mygostyle.MaxLines(3))
			}
		})
		if spec.Value != "" {
			theme.Tabular(Label(Meta, spec.Value, p.TextMuted)).SingleLine().Shrink(0)
		}
		if spec.Trailing != nil {
			spec.Trailing()
		}
		if spec.Checked {
			theme.Icon("checkmark", 16, p.Accent).Shrink(0)
		}
		if spec.Chevron {
			theme.Icon("chevron.right", 13, p.TextFaint).Shrink(0)
		}
	})
}

// SectionLabel builds the caption above a Group from the theme's spec: title,
// optional count, optional trailing actions. It is inset 4 from the group
// edge and sits 8 above the group; put it in the same column as the group
// with no gap.
func SectionLabel(spec theme.SectionLabelSpec) ui.Element {
	p := theme.Current()
	return ui.Row().
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(0, 4, LabelGap, 4), mygostyle.Gap(6), mygostyle.NoShrink(true)).
		Children(func() {
			if spec.Dot.A > 0 {
				theme.Dot(spec.Dot)
			}
			Label(Caption, spec.Title, p.TextMuted).Style(mygostyle.SingleLine(true))
			if spec.Count != "" {
				theme.Tabular(Label(Caption, spec.Count, p.TextFaint)).SingleLine()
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
}

// Field builds a single-line text field 48 high on the Card surface, with
// the accent ring while focused. key names the input. The result is the
// input itself: chain Placeholder, Keyboard, Password, Changed and Submitted
// on it. The field fills the width of its parent.
func Field(key any, value *string, spec FieldSpec) ui.Element {
	p := theme.Current()
	var in ui.Element
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(LabelGap), mygostyle.NoShrink(true)).Children(func() {
		if spec.Label != "" {
			Label(Meta, spec.Label, p.TextMuted).Style(mygostyle.Padding(0, 4))
		}
		frame := ui.Row().
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(FieldHeight), mygostyle.Padding(0, 4, 0, 14), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center), mygostyle.Radius(RadiusControl))
		// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
		CardFill(frame, p).Transition(theme.PressFade)
		frame.Children(func() {
			if spec.Leading != nil {
				spec.Leading()
			}
			in = ui.TextInputBase(value).Key(key).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Height(mygostyle.Fill))
			if spec.Mono {
				Mono.Apply(in)
			} else {
				// Typed text is content, so it has the size of a row
				// title at the weight of running text.
				// TODO(mygo 1.0): .FontWeight(typeScale[Body].Weight) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontWeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				RowTitle.Apply(in).Style(mygostyle.FontWeight(mygostyle.Weight(typeScale[Body].Weight)))
			}
			in.TextColor(p.Text).PlaceholderColor(p.TextFaint)
			if spec.Label != "" {
				in.Label(spec.Label)
			}
			if spec.Trailing != nil {
				spec.Trailing()
			} else {
				ui.Box().Style(mygostyle.Width(10))
			}
		})
		if frame.FocusWithin() {
			// TODO(mygo 1.0): .Shadow is an attribute now: put s.Shadow(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
			frame.Border(theme.HairlineWidth, p.FocusRing).Shadow(0, 0, 0, 3, p.Accent.Alpha(0.16))
		}
	})
	return in
}

// Status is what the leading glyph of a thread or agent row says.
type Status uint8

const (
	StatusIdle     Status = iota // read and at rest: a faint dot
	StatusUnread                 // at rest with something new: a hollow dot
	StatusRunning                // an agent is working: the accent spinner
	StatusNeedsYou               // waiting for the user: an amber dot
	StatusSettled                // done: a check
	StatusFailed                 // a danger dot
)

// StatusGlyph builds the leading status of a thread or agent row in a fixed
// 20-point column, so titles line up down the list.
func StatusGlyph(s Status) ui.Element {
	p := theme.Current()
	dot := func(col mygostyle.Color, size float32) {
		ui.Box().Size(size, size).Style(mygostyle.Radius(size/2), mygostyle.Background(col))
	}
	return ui.Row().Size(IconRow, IconRow).Style(mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
		switch s {
		case StatusRunning:
			theme.Spinner(14, p.Accent)
		case StatusNeedsYou:
			dot(p.Warning, 8)
		case StatusSettled:
			theme.Icon("checkmark", 14, p.Success)
		case StatusFailed:
			dot(p.Danger, 8)
		case StatusUnread:
			// TODO(mygo 1.0): .Border(p.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Size(8, 8).Style(mygostyle.Radius(4), mygostyle.BorderWidth(1.5), mygostyle.BorderColor(p.TextMuted))
		default:
			dot(p.TextFaint, 6)
		}
	})
}

// Notice builds an inline status line: a small icon and Meta text in the
// ink of tone. Danger and warning show a warning triangle, success a check.
// Use it for a form error, a row warning, a result. It is never pure red.
func Notice(tone theme.Tone, text string) ui.Element {
	t := theme.Current().Tone(tone)
	name := "exclamationmark.triangle"
	if tone == theme.ToneSuccess {
		name = "checkmark"
	}
	return ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(6), mygostyle.Padding(0, 4)).Children(func() {
		theme.Icon(name, 14, t.Ink).Shrink(0).Margin(2, 0, 0, 0)
		Label(Meta, text, t.Ink).Style(mygostyle.Grow(1), mygostyle.Basis(0))
	})
}

// EmptyState builds a centered empty state at phone size from the theme's
// spec: the icon in a circle over a soft accent glow, a title, one line, and
// one action. Hints are for keyboards and are not drawn.
func EmptyState(spec theme.EmptyStateSpec) ui.Element {
	p := theme.Current()
	const badge = 64
	return ui.Column().
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(48, 32)).
		Children(func() {
			if spec.Icon != "" {
				glow := float32(0.22)
				if !p.Dark {
					glow = 0.14
				}
				accent := p.Accent
				ui.Row().
					Size(badge, badge).
					Style(mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Margin(0, 0, 20, 0)).
					Draw(func(pt *ui.Painter, r ui.Rect) {
						theme.DrawGlowDot(pt, r.X+r.W/2, r.Y+r.H/2, badge*1.15, accent, glow)
						pt.Fill(r, p.Card, badge/2)
						pt.Border(r, p.Border, theme.HairlineWidth, badge/2)
					}).
					Children(func() {
						theme.Icon(spec.Icon, IconTab, p.TextSecondary)
					})
			}
			Label(NavTitle, spec.Title, p.Text).Style(mygostyle.TextAlign(mygostyle.Center))
			if spec.Body != "" {
				Label(Body, spec.Body, p.TextSecondary).
					Style(mygostyle.TextAlign(mygostyle.Center), mygostyle.LineHeight(1.4), mygostyle.MaxWidth(300), mygostyle.Balance(true), mygostyle.Margin(6, 0, 0, 0))
			}
			if spec.Action != nil {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Margin(20, 0, 0, 0)).Children(spec.Action)
			}
		})
}

// SheetSpec describes a bottom sheet.
type SheetSpec struct {
	// Detents are the heights it rests at, as fractions of the window's.
	Detents []float32
	// Title and Subtitle draw a fixed header. Leave Title empty for a
	// sheet whose content draws its own title in SheetTitle.
	Title    string
	Subtitle string
	// Label names the sheet for assistive technology. The default is Title.
	Label string
}

// Sheet shows the phone bottom sheet while *open: the Popover surface with a
// top radius of 20, the grabber, a scrim behind, and the optional title.
// content fills the rest; give it a side padding of ScreenMargin. A sheet
// has at most one ButtonPrimary.
func Sheet(open *bool, spec SheetSpec, content func()) {
	c := ui.Current()
	p := theme.Current()
	clear := mygostyle.Transparent
	umobile.Sheet(open, umobile.SheetOptions{
		Detents:    spec.Detents,
		NoGrabber:  true,
		Background: &clear,
		Label:      nonEmpty(spec.Label, spec.Title),
	}, func() {
		// The sheet pads its content above the home indicator, so the
		// surface is painted past it, down to the screen's edge.
		// TODO(mygo 1.0): c.SafeArea() returns a ui.Reader[ui.Insets] in 1.0: read it with Get in a binding to follow it
		_, _, bottom, _ := c.SafeArea()
		radii := [4]float32{RadiusSheet, RadiusSheet, 0, 0}
		ui.Column().
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).
			Draw(func(pt *ui.Painter, r ui.Rect) {
				r.H += bottom
				pt.FillRadii(r, radii, theme.Over(p.PopoverBorder, p.Popover))
				r.Y, r.H = r.Y+theme.HairlineWidth, r.H-theme.HairlineWidth
				pt.FillRadii(r, radii, p.Popover)
			}).
			Children(func() {
				// TODO(mygo 1.0): .Background(p.TextFaint.Alpha(0.4)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().
					Size(36, 4).
					Style(mygostyle.Radius(2), mygostyle.Background(p.TextFaint.Alpha(0.4)), mygostyle.AlignSelf(mygostyle.Center), mygostyle.Margin(8, 0, 8, 0), mygostyle.NoShrink(true))
				if spec.Title != "" {
					ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(4, ScreenMargin, 16, ScreenMargin), mygostyle.Gap(4), mygostyle.NoShrink(true)).Children(func() {
						Label(SheetTitle, spec.Title, p.Text).Role(ui.RoleHeading).Level(1)
						if spec.Subtitle != "" {
							Label(Body, spec.Subtitle, p.TextSecondary)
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

type edgeScrollKey struct{}

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// edgeScrollState keeps a row's offset and the MaxX its last build used.
type edgeScrollState struct {
	scroll ui.ScrollState
	maxX   float32
}

// edgeScroll fills scroll, a ui.ScrollHorizontal, with items in one row
// inset by inset and spaced by gap. It fades an edge only while there is
// more to scroll that way, so a cut chip reads as "scroll for more".
func edgeScroll(scroll ui.Element, inset, gap float32, items func()) {
	c := ui.Current()
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	es := ui.Local(scroll, edgeScrollKey{}, func() edgeScrollState { return edgeScrollState{maxX: -1} })
	sc := &es.scroll
	// Layout writes MaxX after the build that read it: build once more
	// whenever it changed, so the fade matches the content.
	if sc.MaxX != es.maxX {
		es.maxX = sc.MaxX
		// TODO(mygo 1.0): c.Invalidate is gone: change a signal, and what reads it updates (from a goroutine, in c.Post)
		c.Invalidate()
	}
	scroll.TrackScroll(sc)
	if sc.MaxX > 0.5 {
		black := mygostyle.RGB(0, 0, 0)
		lead, trail := black, black
		if sc.X > 0.5 {
			lead = mygostyle.Transparent
		}
		if sc.X < sc.MaxX-0.5 {
			trail = mygostyle.Transparent
		}
		scroll.MaskLinearGradient(ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
			{Color: lead, At: 0}, {Color: black, At: edgeFade}, {Color: black, At: 1 - edgeFade}, {Color: trail, At: 1},
		}})
	}
	scroll.Children(func() {
		ui.Row().Style(mygostyle.Padding(0, inset), mygostyle.Gap(gap), mygostyle.Align(mygostyle.Center)).Children(items)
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
