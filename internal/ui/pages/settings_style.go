package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

// The Settings row language: a Title group heading over one card per group,
// hairline-separated rows inside, a BodyStrong label with a Small description
// on the left and the control right-aligned.

// settingsDescWidth keeps row descriptions to a readable line length.
const settingsDescWidth float32 = 440

// setGroupTitle builds the Title heading above a settings group, with
// optional actions at its right edge.
func setGroupTitle(title string, trailing func()) ui.Element {
	if k := phoneKit(); k != nil {
		return k.GroupTitle(title, trailing)
	}
	return ui.Row().
		Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(theme.Space12, theme.Space4, 0, theme.Space4), s.Gap(theme.Space8)).
		Children(func() {
			theme.Label(theme.Title, title, s.Color{}).Style(s.SingleLine(true))
			if trailing != nil {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(trailing)
			}
		})
}

// setCard builds a group card whose rows are separated by hairlines.
func setCard(key string, children func()) ui.Element {
	pal := pagePalette(nil)
	el := setSurface(ui.Column().Key(key)).
		Style(s.Width(s.Fill), s.Overflow(s.Clip)).
		Children(children)
	ui.Effect(func() {
		el.Dividers(s.Rule{Width: theme.HairlineWidth, Color: pal.Get().Hairline})
	})
	return el
}

// setBox builds a padded card for free-form content: lists, charts, forms.
func setBox(key string) ui.Element {
	return setSurface(ui.Column().Key(key)).
		Style(s.Width(s.Fill), s.Padding(theme.Space16), s.Gap(theme.Space12))
}

// setInset builds a well inside a card: a sub-form or a nested list.
func setInset(key string) ui.Element {
	pal := pagePalette(nil)
	return ui.Column().Key(key).
		Style(
			s.Width(s.Fill),
			s.Padding(theme.Space12),
			s.Gap(theme.Space8),
			s.Radius(theme.RowRadius),
			s.Background(func() s.Color { return pal.Get().Hover }),
			s.BorderWidth(theme.HairlineWidth),
			s.BorderColor(func() s.Color { return pal.Get().Hairline }),
		)
}

// setBoxHeader builds the title line of a setBox: a BodyStrong title, an
// optional Small description, and actions on the right.
func setBoxHeader(title, desc string, trailing func()) ui.Element {
	pal := pagePalette(nil)
	phone := phoneKit() != nil
	return ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space12), s.Wrap(phone)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Shrink(1), setBeside(220), s.Gap(theme.Space2)).Children(func() {
			theme.Label(theme.BodyStrong, title, s.Color{}).Style(s.SingleLine(!phone))
			if desc != "" {
				theme.Label(theme.Small, desc, s.Color{}).Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }), s.MaxWidth(settingsDescWidth))
			}
		})
		if trailing != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(!phone), s.Wrap(phone)).Children(trailing)
		}
	})
}

// setButton builds a secondary button, or a danger ghost button when danger
// is set. A destructive action fills only on its final confirm.
func setButton(key, icon, label string, danger bool, onClick func()) ui.Element {
	v := theme.ButtonSecondary
	if danger {
		v = theme.ButtonDanger
	}
	return setAction(key, v, icon, label, onClick)
}

// setPrimaryButton builds the accent button of a form or section.
func setPrimaryButton(key, icon, label string, onClick func()) ui.Element {
	return setAction(key, theme.ButtonPrimary, icon, label, onClick)
}

// setAction builds a default-size button of any variant.
func setAction(key string, v theme.ButtonVariant, icon, label string, onClick func()) ui.Element {
	b := setSpecButton(key, theme.ButtonSpec{Variant: v, Icon: icon, Label: label})
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// setField builds a settings text input.
func setField(value *ui.Signal[string]) *ui.TextInputElement {
	return setFieldOf(value, theme.FieldSpec{})
}

// setMonoField builds a text input for paths, commands and hex values.
func setMonoField(value *ui.Signal[string]) *ui.TextInputElement {
	return setFieldOf(value, theme.FieldSpec{Mono: true})
}

// setFieldLabel builds the Caption label above a stacked form field.
func setFieldLabel(text string) ui.Element {
	return theme.Label(theme.Caption, text, s.Color{})
}

// setRows builds a list whose rows are separated by hairlines, for use
// inside a setBox.
func setRows(key string, children func()) ui.Element {
	pal := pagePalette(nil)
	el := ui.Column().Key(key).
		Style(s.Width(s.Fill)).
		Children(children)
	ui.Effect(func() {
		el.Dividers(s.Rule{Width: theme.HairlineWidth, Color: pal.Get().Hairline})
	})
	return el
}

// setListItem builds one row of a setRows list: content on the left,
// trailing values and actions on the right.
// On the phone what has no room beside the content goes under it.
func setListItem(key string) ui.Element {
	phone := phoneKit() != nil
	return ui.Row().Key(key).
		Style(s.Wrap(phone), s.Width(s.Fill), s.MinHeight(theme.RowHeightPage), s.Padding(theme.Space8, 0), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space12))
}
