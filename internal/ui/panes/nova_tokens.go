package panes

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

const (
	novaRadiusControl float32 = 6
	novaRadiusCard    float32 = 8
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

func hairlineH(c *ui.Context, tk novaTokens) ui.Element {
	return ui.Box(c).FillWidth().Height(0.5).Background(tk.Border1).Shrink(0)
}

func novaCard(c *ui.Context, key string, tk novaTokens) ui.Element {
	el := ui.Column(c.Key(key)).
		FillWidth().
		Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.CardBorder)
	if tk.Dark {
		el.Shadow(0, 0, 0, 1, ui.RGBA(0, 0, 0, 0.30))
	} else {
		el.Shadow(0, 1, 2, 0, ui.RGBA(0, 0, 0, 0.04))
	}
	return el
}

func novaSectionHeader(c *ui.Context, title string, tk novaTokens, trailing func()) ui.Element {
	return ui.Row(c).
		FillWidth().
		MinHeight(30).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Padding(6, 12, 4, 12).
		Gap(6).
		Children(func() {
			ui.Text(c, title).
				FontSize(12).
				FontWeight(500).
				TextColor(tk.Muted2).
				SingleLine()
			if trailing != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(trailing)
			}
		})
}
