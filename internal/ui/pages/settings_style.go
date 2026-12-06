package pages

import (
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
func setGroupTitle(c *ui.Context, title string, trailing func()) ui.Element {
	return ui.Row(c).
		FillWidth().
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Padding(theme.Space12, theme.Space4, 0, theme.Space4).
		Gap(theme.Space8).
		Children(func() {
			theme.Label(c, theme.Title, title, ui.Color{}).SingleLine()
			if trailing != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(trailing)
			}
		})
}

// setCard builds a group card whose rows are separated by hairlines.
func setCard(c *ui.Context, key string, children func()) ui.Element {
	p := theme.Current(c)
	return theme.CardSurface(ui.Column(c.Key(key)), p).
		FillWidth().
		Dividers(theme.HairlineWidth, p.Hairline).
		Clip().
		Children(children)
}

// setBox builds a padded card for free-form content: lists, charts, forms.
func setBox(c *ui.Context, key string) ui.Element {
	return theme.CardSurface(ui.Column(c.Key(key)), theme.Current(c)).
		FillWidth().
		Padding(theme.Space16).
		Gap(theme.Space12)
}

// setInset builds a well inside a card: a sub-form or a nested list.
func setInset(c *ui.Context, key string) ui.Element {
	p := theme.Current(c)
	return ui.Column(c.Key(key)).
		FillWidth().
		Padding(theme.Space12).
		Gap(theme.Space8).
		Radius(theme.RowRadius).
		Background(p.Hover).
		Border(theme.HairlineWidth, p.Hairline)
}

// setBoxHeader builds the title line of a setBox: a BodyStrong title, an
// optional Small description, and actions on the right.
func setBoxHeader(c *ui.Context, title, desc string, trailing func()) ui.Element {
	return ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space12).Children(func() {
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(theme.Space2).Children(func() {
			theme.Label(c, theme.BodyStrong, title, ui.Color{}).SingleLine()
			if desc != "" {
				theme.Label(c, theme.Small, desc, theme.Current(c).TextSecondary).MaxWidth(settingsDescWidth)
			}
		})
		if trailing != nil {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Shrink(0).Children(trailing)
		}
	})
}

// setButton builds a secondary button, or a danger ghost button when danger
// is set. A destructive action fills only on its final confirm.
func setButton(c *ui.Context, key, icon, label string, danger bool, onClick func()) ui.Element {
	v := theme.ButtonSecondary
	if danger {
		v = theme.ButtonDanger
	}
	return setAction(c, key, v, icon, label, onClick)
}

// setPrimaryButton builds the accent button of a form or section.
func setPrimaryButton(c *ui.Context, key, icon, label string, onClick func()) ui.Element {
	return setAction(c, key, theme.ButtonPrimary, icon, label, onClick)
}

// setAction builds a default-size button of any variant.
func setAction(c *ui.Context, key string, v theme.ButtonVariant, icon, label string, onClick func()) ui.Element {
	b := theme.Button(c, key, theme.ButtonSpec{Variant: v, Icon: icon, Label: label})
	if onClick != nil {
		b.OnClick(onClick)
	}
	return b
}

// setField builds a settings text input; the key on c names it.
func setField(c *ui.Context, value *string) ui.Element {
	return theme.Field(c, value, theme.FieldSpec{})
}

// setMonoField builds a text input for paths, commands and hex values.
func setMonoField(c *ui.Context, value *string) ui.Element {
	return theme.Field(c, value, theme.FieldSpec{Mono: true})
}

// setFieldLabel builds the Caption label above a stacked form field.
func setFieldLabel(c *ui.Context, text string) ui.Element {
	return theme.Label(c, theme.Caption, text, ui.Color{})
}

// setRows builds a list whose rows are separated by hairlines, for use
// inside a setBox.
func setRows(c *ui.Context, key string, children func()) ui.Element {
	return ui.Column(c.Key(key)).
		FillWidth().
		Dividers(theme.HairlineWidth, theme.Current(c).Hairline).
		Children(children)
}

// setListItem builds one row of a setRows list: content on the left,
// trailing values and actions on the right.
func setListItem(c *ui.Context, key string) ui.Element {
	return ui.Row(c.Key(key)).
		FillWidth().
		MinHeight(theme.RowHeightPage).
		Padding(theme.Space8, 0).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space12)
}
