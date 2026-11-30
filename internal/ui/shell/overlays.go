package shell

import (
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// ToastStack renders Nova's bottom-right notification toast viewport.
func ToastStack(c *ui.Context, st *state.AppState) {
	if len(st.Toasts) == 0 {
		return
	}
	p := theme.Current(c)

	ui.Overlay(c.Key("nova-toast-overlay"), func() {
		ui.Column(c.Key("nova-toast-stack")).
			Absolute().
			Right(18).
			Bottom(18).
			Width(340).
			Gap(8).
			Children(func() {
				for _, toast := range st.Toasts {
					t := toast
					fg, icon := toastVisuals(p, t.Kind)

					card := ui.Row(c.Key("toast-"+t.ID)).
						FillWidth().
						Padding(10, 12).
						Radius(theme.CardRadius).
						Background(p.Popover).
						Border(theme.HairlineWidth, p.Border).
						Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.14)).
						AlignItems(ui.Start).
						Gap(10)

					card.Children(func() {
						ui.Row(c).Padding(2, 0, 0, 0).Shrink(0).Children(func() {
							theme.Icon(c, icon, 15, fg)
						})

						ui.Column(c).Grow(1).Gap(2).Children(func() {
							ui.Text(c, t.Title).FontSize(12.5).Bold().TextColor(p.Text)
							if t.Body != "" {
								ui.Text(c, t.Body).FontSize(12).TextColor(p.TextMuted)
							}
							if t.ActionLabel != "" && t.OnAction != nil {
								actBtn := ui.Button(c.Key("toast-act-"+t.ID), t.ActionLabel)
								actBtn.OnClick(func() {
									t.OnAction()
									st.DismissToast(t.ID)
								})
							}
						})

						theme.IconButton(c.Key("toast-close-"+t.ID), "xmark", "Dismiss", false).
							OnClick(func() {
								st.DismissToast(t.ID)
							})
					})
				}
			})
	})
}

func toastVisuals(p theme.Palette, kind state.ToastKind) (ui.Color, string) {
	switch kind {
	case state.ToastSuccess:
		return p.Success, "checkmark"
	case state.ToastWarning:
		return p.Warning, "exclamationmark.triangle"
	case state.ToastError:
		return p.Danger, "exclamationmark.triangle"
	default:
		return p.Accent, "sparkles"
	}
}

// GlobalModal renders an active confirmation/prompt modal when st.Modal != nil.
func GlobalModal(c *ui.Context, st *state.AppState) ui.Element {
	if st.Modal == nil {
		return ui.Element{}
	}
	p := theme.Current(c)
	m := st.Modal
	open := true

	el := ui.DialogBase(c.Key("nova-global-modal"), &open, func(backdrop, panel ui.Element) {
		scrim := ui.RGBA(0, 0, 0, 0.40)
		if p.Dark {
			scrim = ui.RGBA(0, 0, 0, 0.55)
		}
		backdrop.Background(scrim).Center().Padding(24)
		panel.
			Width(420).
			Radius(theme.PanelRadius).
			Background(p.Popover).
			Border(theme.HairlineWidth, p.Border).
			Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.16)).
			Padding(20).
			Gap(12)

		ui.Text(c, m.Title).FontSize(15).Bold().TextColor(p.Text)
		if m.Body != "" {
			ui.Text(c, m.Body).FontSize(13).TextColor(p.TextSecondary)
		}

		ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Margin(8, 0, 0, 0).Children(func() {
			cancelLbl := m.CancelLabel
			if cancelLbl == "" {
				cancelLbl = "Cancel"
			}
			ui.Button(c.Key("modal-cancel"), cancelLbl).OnClick(func() {
				st.Modal = nil
			})

			confirmLbl := m.ConfirmLabel
			if confirmLbl == "" {
				confirmLbl = "Confirm"
			}
			confirmBtn := ui.PrimaryButton(c.Key("modal-confirm"), confirmLbl)
			if m.Danger {
				confirmBtn.Background(p.Danger)
			}
			confirmBtn.OnClick(func() {
				fn := m.OnConfirm
				st.Modal = nil
				if fn != nil {
					fn()
				}
			})
		})
	})

	if !open {
		st.Modal = nil
	}
	return el
}
