package pages

import (
	"fmt"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/theme"
)

const (
	novaRadiusControl float32 = 6
	novaRadiusCard    float32 = 8
	novaRadiusPanel   float32 = 12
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

func hairlineH(c *ui.Context, tk novaTokens) ui.Element {
	return ui.Box(c).FillWidth().Height(0.5).Background(tk.Border1).Shrink(0)
}

func hairlineV(c *ui.Context, tk novaTokens) ui.Element {
	return ui.Box(c).Width(0.5).FillHeight().Background(tk.Border1).Shrink(0)
}

func applyCardChrome(el ui.Element, tk novaTokens) ui.Element {
	el.Radius(novaRadiusCard).
		Background(tk.Card).
		Border(0.5, tk.CardBorder)
	if tk.Dark {
		el.Shadow(0, 0, 0, 1, ui.RGBA(0, 0, 0, 0.30))
	} else {
		el.Shadow(0, 1, 2, 0, ui.RGBA(0, 0, 0, 0.04))
	}
	return el
}

// sectionGroupBar renders Nova's 36px bg-section 8px-radius group header bar
// used in Threads, Pull Requests, and Issues list groups.
func sectionGroupBar(c *ui.Context, key, title string, count int, dotColor ui.Color, trailing func()) ui.Element {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	return ui.Row(c.Key(key)).
		FillWidth().
		Height(36).
		Padding(0, 10).
		Radius(novaRadiusCard).
		Background(tk.Section).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				if dotColor != (ui.Color{}) {
					ui.Box(c).Size(8, 8).Radius(4).Background(dotColor).Shrink(0)
				}
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(pal.Text).SingleLine()
				if count >= 0 {
					ui.Text(c, fmt.Sprintf("%d", count)).
						FontSize(12).
						TextColor(tk.Muted2).
						FontFeatures("tnum").
						SingleLine()
				}
			})
			if trailing != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(trailing)
			}
		})
}

// novaSectionHeading renders a sentence-case 14px section heading with optional trailing actions.
func novaSectionHeading(c *ui.Context, title string, trailing func()) ui.Element {
	pal := theme.Current(c)
	return ui.Row(c).
		FillWidth().
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Padding(4, 2, 2, 2).
		Gap(8).
		Children(func() {
			ui.Text(c, title).FontSize(14).FontWeight(500).TextColor(pal.Text).SingleLine()
			if trailing != nil {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(trailing)
			}
		})
}

// dividedSettingsCard renders Nova's Card (bg-card, 8px radius, 0.5px border,
// --sh-card shadow, internal 0.5px row dividers) for Settings sections.
func dividedSettingsCard(c *ui.Context, key string, children func()) ui.Element {
	tk := novaStyle(theme.Current(c))
	return applyCardChrome(
		ui.Column(c.Key(key)).
			FillWidth().
			Dividers(0.5, tk.Border1).
			Clip(),
		tk,
	).Children(children)
}
