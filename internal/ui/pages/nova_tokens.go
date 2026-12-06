package pages

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

const (
	novaRadiusControl = theme.ControlRadius
	novaRadiusCard    = theme.CardRadius
)

type novaTokens struct {
	Dark bool

	Card           ui.Color
	CardHover      ui.Color
	Secondary      ui.Color
	SecondaryHover ui.Color
	Section        ui.Color

	Border1    ui.Color
	Border2    ui.Color
	Border3    ui.Color
	CardBorder ui.Color

	Muted1 ui.Color
	Muted2 ui.Color
	Muted3 ui.Color

	PrimaryInk         ui.Color
	PrimarySolidBorder ui.Color
	PrimarySolidHover  ui.Color
	Destructive        ui.Color
	WarningFg          ui.Color
	Success            ui.Color
	Info               ui.Color
	Complete           ui.Color
	Progress           ui.Color

	DiffAdd     ui.Color
	DiffDel     ui.Color
	DiffAddWash ui.Color
	DiffDelWash ui.Color
}

func novaStyle(p theme.Palette) novaTokens {
	return novaTokens{
		Dark: p.Dark,

		Card:           p.Card,
		CardHover:      p.CardHover,
		Secondary:      p.SurfaceHover,
		SecondaryHover: p.SurfaceActive,
		Section:        p.Section,

		Border1:    p.BorderSubtle,
		Border2:    p.Border,
		Border3:    p.BorderStrong,
		CardBorder: p.CardHairline,

		Muted1: p.TextSecondary,
		Muted2: p.TextMuted,
		Muted3: p.TextFaint,

		PrimaryInk:         p.AccentInk,
		PrimarySolidBorder: p.Accent.Mix(ui.Hex("#000000"), 0.20),
		PrimarySolidHover:  p.AccentHover,
		Destructive:        p.Danger,
		WarningFg:          p.Warning,
		Success:            p.Success,
		Info:               p.Info,
		Complete:           p.Complete,
		Progress:           p.Progress,

		DiffAdd:     p.DiffAdd,
		DiffDel:     p.DiffDel,
		DiffAddWash: p.DiffAddBg,
		DiffDelWash: p.DiffDelBg,
	}
}

// hairlineH builds a horizontal separator inside a surface.
func hairlineH(c *ui.Context) ui.Element { return theme.Divider(c) }

// hairlineV builds a vertical separator inside a surface.
func hairlineV(c *ui.Context) ui.Element { return theme.VerticalDivider(c) }

// novaSectionHeading builds a section title with optional trailing actions.
func novaSectionHeading(c *ui.Context, title string, trailing func()) ui.Element {
	pal := theme.Current(c)
	return ui.Row(c).
		FillWidth().
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Padding(theme.Space4, 0, theme.Space2, 0).
		Gap(theme.Space8).
		Children(func() {
			theme.Title.Apply(ui.Text(c, title)).TextColor(pal.Text).SingleLine()
			if trailing != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(trailing)
			}
		})
}

// dividedSettingsCard builds a card whose rows are separated by hairlines.
func dividedSettingsCard(c *ui.Context, key string, children func()) ui.Element {
	p := theme.Current(c)
	return theme.CardSurface(
		ui.Column(c.Key(key)).
			FillWidth().
			Dividers(theme.HairlineWidth, p.Hairline).
			Clip(),
		p,
	).Children(children)
}
