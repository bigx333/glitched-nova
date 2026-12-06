package shell

import (
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// ToastStack renders Nova's bottom-right notification toast viewport with
// smooth enter, exit, and stack-reposition transitions (honoring ReduceMotion).
func ToastStack(c *ui.Context, st *state.AppState) {
	p := theme.Current(c)
	reduceMotion := c.Preferences().ReduceMotion
	now := c.Now()

	// Schedule next expiration wake while any toast has a pending ExpiresAt.
	var nextWake time.Duration
	for _, t := range st.Toasts {
		if !t.ExpiresAt.IsZero() {
			if rem := t.ExpiresAt.Sub(now); rem > 0 && (nextWake == 0 || rem < nextWake) {
				nextWake = rem
			}
		}
	}
	if nextWake > 0 {
		c.After(nextWake)
	}

	// Keep the pass-through toast viewport mounted even when empty so the first
	// toast animates in and the last toast animates out cleanly.
	ui.Overlay(c.Key("nova-toast-overlay"), func() {
		ui.Column(c.Key("nova-toast-stack")).
			Absolute().
			Right(18).
			Bottom(18).
			Width(340).
			Gap(8).
			PassThrough().
			Children(func() {
				for _, toast := range st.Toasts {
					t := toast
					fg, icon := toastVisuals(p, t.Kind)

					card := theme.PopoverSurface(ui.Row(c.Key("toast-"+t.ID)), p).
						FillWidth().
						Padding(10, theme.Space12).
						AlignItems(ui.Start).
						Gap(10)

					if !reduceMotion {
						card.Transition(ui.ElementTransition{
							Position:     true,
							Duration:     theme.MotionBase,
							Ease:         theme.EaseOut,
							ExitDuration: theme.MotionFast,
							ExitEase:     theme.EaseOut,
							Enter: &ui.Motion{
								Y:       theme.Space8,
								Scale:   0.97,
								Opacity: 0,
							},
							Exit: &ui.Motion{
								X:       24,
								Scale:   0.96,
								Opacity: 0,
							},
						})
					}

					card.Children(func() {
						ui.Row(c).Padding(2, 0, 0, 0).Shrink(0).Children(func() {
							theme.Icon(c, icon, theme.IconRow, fg)
						})

						ui.Column(c).Grow(1).Gap(2).Children(func() {
							theme.Label(c, theme.BodyStrong, t.Title, p.Text)
							if t.Body != "" {
								theme.Label(c, theme.Small, t.Body, p.TextSecondary)
							}
							if t.ActionLabel != "" && t.OnAction != nil {
								actBtn := theme.Button(c, "toast-act-"+t.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: t.ActionLabel}).
									AlignSelf(ui.Start).
									Margin(theme.Space6, 0, 0, 0)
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
		backdrop.Background(p.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, p).
			Width(420).
			Padding(theme.Space20).
			Gap(theme.Space8).
			Transition(theme.Enter(c, theme.EnterPop))

		theme.Label(c, theme.Heading, m.Title, p.Text)
		if m.Body != "" {
			theme.Label(c, theme.Body, m.Body, p.TextSecondary)
		}

		ui.Row(c).FillWidth().Justify(ui.End).Gap(theme.Space8).Margin(theme.Space16, 0, 0, 0).Children(func() {
			cancelLbl := m.CancelLabel
			if cancelLbl == "" {
				cancelLbl = "Cancel"
			}
			theme.Button(c, "modal-cancel", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: cancelLbl}).OnClick(func() {
				st.Modal = nil
			})

			confirmLbl := m.ConfirmLabel
			if confirmLbl == "" {
				confirmLbl = "Confirm"
			}
			variant := theme.ButtonPrimary
			if m.Danger {
				variant = theme.ButtonDangerFilled
			}
			confirmBtn := theme.Button(c, "modal-confirm", theme.ButtonSpec{Variant: variant, Label: confirmLbl})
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
