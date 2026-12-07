package shell

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// ToastStack renders Nova's bottom-right notification toast viewport with
// smooth enter, exit, and stack-reposition transitions (honoring ReduceMotion).
func ToastStack(st *state.AppState) {
	c := ui.Current()
	p := theme.Current()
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
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(nextWake)
	}

	// Keep the pass-through toast viewport mounted even when empty so the first
	// toast animates in and the last toast animates out cleanly.
	ui.Overlay(func() {
		ui.Column().Key("nova-toast-stack").
			Style(s.Position(s.Absolute), s.Right(18), s.Bottom(18), s.Width(340), s.Gap(8)).
			PassThrough(true).
			Children(func() {
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, toast := range st.Toasts {
					t := toast
					fg, icon := toastVisuals(p, t.Kind)

					card := theme.PopoverSurface(ui.Row().Key("toast-"+t.ID), p).
						FillWidth().
						Padding(10, theme.Space12).
						AlignItems(s.Start).
						Gap(10)

					if !reduceMotion {
						// TODO(mygo 1.0): an element's transition is the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…) in 1.0: as the old one, name Position, Size, Colors and Shadow where it named nothing, and give it Animation: ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut} where it had no Duration (see docs/ui/migration.md#animation)
						// TODO(mygo 1.0): ui.Motion is gone: an element enters and exits with the attributes s.Enter(…) and s.Exit(…), animated by ui.Animate(…) (see docs/ui/migration.md#animation)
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
						ui.Row().Style(s.Padding(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
							theme.Icon(icon, theme.IconRow, fg)
						})

						ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
							theme.Label(theme.BodyStrong, t.Title, p.Text)
							if t.Body != "" {
								theme.Label(theme.Small, t.Body, p.TextSecondary)
							}
							if t.ActionLabel != "" && t.OnAction != nil {
								actBtn := theme.Button("toast-act-"+t.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: t.ActionLabel}).
									AlignSelf(s.Start).
									Margin(theme.Space6, 0, 0, 0)
								actBtn.OnClick(func() {
									t.OnAction()
									st.DismissToast(t.ID)
								})
							}
						})

						// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
						theme.IconButton(c.Key("toast-close-"+t.ID), "xmark", "Dismiss", false).
							OnClick(func() {
								st.DismissToast(t.ID)
							})
					})
				}
			})
	}).Key("nova-toast-overlay")

}

func toastVisuals(p theme.Palette, kind state.ToastKind) (s.Color, string) {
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
func GlobalModal(st *state.AppState) ui.Element {
	if st.Modal == nil {
		return ui.Element{}
	}
	p := theme.Current()
	m := st.Modal
	open := true

	// TODO(mygo 1.0): ui.DialogBase takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	el := ui.DialogBase(&open, func(backdrop, panel ui.Element) {
		backdrop.Background(p.Scrim).Center().Padding(theme.Space24)
		theme.ModalSurface(panel, p).
			Width(420).
			Padding(theme.Space20).
			Gap(theme.Space8).
			Transition(theme.Enter(theme.EnterPop))

		theme.Label(theme.Heading, m.Title, p.Text)
		if m.Body != "" {
			theme.Label(theme.Body, m.Body, p.TextSecondary)
		}

		ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(theme.Space8), s.Margin(theme.Space16, 0, 0, 0)).Children(func() {
			cancelLbl := m.CancelLabel
			if cancelLbl == "" {
				cancelLbl = "Cancel"
			}
			theme.Button("modal-cancel", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: cancelLbl}).OnClick(func() {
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
			confirmBtn := theme.Button("modal-confirm", theme.ButtonSpec{Variant: variant, Label: confirmLbl})
			confirmBtn.OnClick(func() {
				fn := m.OnConfirm
				st.Modal = nil
				if fn != nil {
					fn()
				}
			})
		})
	}).Key("nova-global-modal")

	if !open {
		st.Modal = nil
	}
	return el
}
