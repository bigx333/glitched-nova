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
	return ui.Row().
		Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Padding(theme.Space12, theme.Space4, 0, theme.Space4), s.Gap(theme.Space8)).
		Children(func() {
			theme.Label(theme.Title, title, s.Color{}).SingleLine()
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if trailing != nil {
				ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(trailing)
			}
		})
}

// setCard builds a group card whose rows are separated by hairlines.
func setCard(key string, children func()) ui.Element {
	p := theme.Current()
	return theme.CardSurface(ui.Column().Key(key), p).
		FillWidth().
		Dividers(theme.HairlineWidth, p.Hairline).
		Clip().
		Children(children)
}

// setBox builds a padded card for free-form content: lists, charts, forms.
func setBox(key string) ui.Element {
	return theme.CardSurface(ui.Column().Key(key), theme.Current()).
		FillWidth().
		Padding(theme.Space16).
		Gap(theme.Space12)
}

// setInset builds a well inside a card: a sub-form or a nested list.
func setInset(key string) ui.Element {
	p := theme.Current()
	// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Border(p.Hairline) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	return ui.Column().Key(key).
		Style(s.Width(s.Fill), s.Padding(theme.Space12), s.Gap(theme.Space8), s.Radius(theme.RowRadius), s.Background(p.Hover), s.BorderWidth(theme.HairlineWidth), s.BorderColor(p.Hairline))
}

// setBoxHeader builds the title line of a setBox: a BodyStrong title, an
// optional Small description, and actions on the right.
func setBoxHeader(title, desc string, trailing func()) ui.Element {
	return ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space12)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space2)).Children(func() {
			theme.Label(theme.BodyStrong, title, s.Color{}).SingleLine()
			if desc != "" {
				theme.Label(theme.Small, desc, theme.Current().TextSecondary).MaxWidth(settingsDescWidth)
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if trailing != nil {
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space8), s.NoShrink(true)).Children(trailing)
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
	b := theme.Button(key, theme.ButtonSpec{Variant: v, Icon: icon, Label: label})
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// setField builds a settings text input; the key on c names it.
func setField(value *string) ui.Element {
	return theme.Field(value, theme.FieldSpec{})
}

// setMonoField builds a text input for paths, commands and hex values.
func setMonoField(value *string) ui.Element {
	return theme.Field(value, theme.FieldSpec{Mono: true})
}

// setFieldLabel builds the Caption label above a stacked form field.
func setFieldLabel(text string) ui.Element {
	return theme.Label(theme.Caption, text, s.Color{})
}

// setRows builds a list whose rows are separated by hairlines, for use
// inside a setBox.
func setRows(key string, children func()) ui.Element {
	return ui.Column().Key(key).
		Style(s.Width(s.Fill)).
		Dividers(s.Rule{Width: theme.HairlineWidth, Color: theme.Current().Hairline}).
		Children(children)
}

// setListItem builds one row of a setRows list: content on the left,
// trailing values and actions on the right.
func setListItem(key string) ui.Element {
	return ui.Row().Key(key).
		Style(s.Width(s.Fill), s.MinHeight(theme.RowHeightPage), s.Padding(theme.Space8, 0), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space12))
}
