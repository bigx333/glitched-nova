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

// Field builds a single-line text input, a drop-in for ui.TextInput. It has
// a card fill, a surface edge, and an accent edge plus a soft ring while
// focused. A bare field is only the text, for the command palette and other
// surfaces that are the field themselves.
func Field(value *ui.Signal[string], spec FieldSpec) *ui.TextInputElement {
	p := Current()
	sz := sizeTable[spec.Size]
	ts := Body
	if spec.Mono {
		ts = Mono
	}
	if spec.Bare {
		in := ui.TextInputBase(value)
		in.Style(
			ts.StyleAttr(),
			s.Height(sz.height),
			s.TextColor(func() s.Color { return Current().Text }),
			s.PlaceholderColor(func() s.Color { return Current().TextMuted }),
		)
		return in
	}
	in := ui.TextInput(value)
	in.Style(
		ts.StyleAttr(),
		s.TextColor(func() s.Color { return Current().Text }),
		s.PlaceholderColor(func() s.Color { return Current().TextMuted }),
	)
	FieldFrame(in.Element, p, spec.Size)
	return in
}

// FieldFrame gives the field look to a container that holds a bare Field
// beside an icon or a keycap.
func FieldFrame(el ui.Element, p Palette, size Size) ui.Element {
	sz := sizeTable[size]
	focusAttrs := []s.Attr{
		s.BorderColor(p.FocusRing),
		s.Shadow(s.BoxShadow{Spread: 3, Color: p.Accent.Alpha(0.16)}),
	}
	return el.Style(
		s.Height(sz.height),
		s.Padding(0, sz.padX),
		s.Radius(ControlRadius),
		s.Background(p.Card),
		s.BorderWidth(HairlineWidth),
		s.BorderColor(p.Border),
		s.Hover(s.BorderColor(p.BorderStrong)),
		s.Focused(focusAttrs...),
		s.FocusWithin(focusAttrs...),
		PressFade,
	)
}
