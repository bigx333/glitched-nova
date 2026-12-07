package theme

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// FieldSpec describes a text field.
)

type FieldSpec struct {
	Size Size
	Bare bool // no fill, edge or ring: the surface around it is the field
	Mono bool
}

// Field builds a single-line text input, a drop-in for ui.TextInput: the key
// on c names it, and Placeholder, Label, Changed and Submitted work on the
// result. It has a card fill, a surface edge, and an accent edge plus a soft
// ring while focused. A bare field is only the text, for the command palette
// and other surfaces that are the field themselves.
func Field(value *string, spec FieldSpec) ui.Element {
	p := Current()
	sz := sizeTable[spec.Size]
	style := Body
	if spec.Mono {
		style = Mono
	}
	if spec.Bare {
		// TODO(mygo 1.0): .Height(sz.height) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		in := ui.TextInputBase(value).Style(s.Height(sz.height))
		// TODO(mygo 1.0): .TextColor(p.Text) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .PlaceholderColor(p.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.PlaceholderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		return style.Apply(in).Style(s.TextColor(p.Text), s.PlaceholderColor(p.TextMuted))
	}
	in := ui.TextInput(value)
	// TODO(mygo 1.0): .TextColor(p.Text) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .PlaceholderColor(p.TextMuted) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.PlaceholderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	style.Apply(in).Style(s.TextColor(p.Text), s.PlaceholderColor(p.TextMuted))
	return FieldFrame(in, p, spec.Size, in.Focused())
}

// FieldFrame gives the field look to a container that holds a bare Field
// beside an icon or a keycap. Pass FocusWithin of the container as focused.
func FieldFrame(el ui.Element, p Palette, size Size, focused bool) ui.Element {
	sz := sizeTable[size]
	el.Height(sz.height).
		Padding(0, sz.padX).
		Radius(ControlRadius).
		Background(p.Card).
		Border(HairlineWidth, p.Border)
	switch {
	case focused:
		el.BorderColor(p.FocusRing).Shadow(0, 0, 0, 3, p.Accent.Alpha(0.16))
	case el.Hovered():
		el.BorderColor(p.BorderStrong)
	}
	return el.Transition(PressFade)
}
