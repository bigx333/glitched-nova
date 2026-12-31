package shell

import (
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func toastItemsEqual(a, b []state.Toast) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID ||
			a[i].Kind != b[i].Kind ||
			a[i].Title != b[i].Title ||
			a[i].Body != b[i].Body ||
			a[i].ActionLabel != b[i].ActionLabel ||
			!a[i].ExpiresAt.Equal(b[i].ExpiresAt) {
			return false
		}
	}
	return true
}

// ToastStack renders Nova's bottom-right notification toast viewport with
// smooth enter, exit, and stack-reposition transitions (honoring ReduceMotion).
func ToastStack(st *state.AppState) {
	c := ui.Current()
	toasts := ui.NewMemoFunc(func() []state.Toast {
		_ = st.Track(state.DomainToasts)
		if st == nil {
			return nil
		}
		return slices.Clone(st.Toasts)
	}, toastItemsEqual)

	// Schedule next expiration wake while any toast has a pending ExpiresAt.
	ui.WatchFunc(toasts.Get, func(list, _ []state.Toast) {
		if st == nil || len(list) == 0 {
			return
		}
		now := c.Now()
		var nextWake time.Duration
		for _, t := range list {
			if !t.ExpiresAt.IsZero() {
				if rem := t.ExpiresAt.Sub(now); rem <= 0 {
					nextWake = time.Millisecond
					break
				} else if nextWake == 0 || rem < nextWake {
					nextWake = rem
				}
			}
		}
		if nextWake > 0 {
			cancel := c.After(nextWake, func() {
				st.PruneExpiredToasts(c.Now())
			})
			ui.OnCleanup(cancel)
		}
	}, toastItemsEqual)

	// Keep the pass-through toast viewport mounted even when empty so the first
	// toast animates in and the last toast animates out cleanly. It is as high
	// as the window, so a toast that goes keeps its place on the way out.
	//
	// MyGo keeps the layer of its toast viewport above all others, also above a
	// dialog that opens later. The viewport's own column, for Context.Toast,
	// stays empty. The layer outlives this component, so shown empties it.
	shown := ui.NewSignal(true)
	ui.OnCleanup(func() { shown.Set(false) })
	ui.ToastViewport(func(ui.Element) {
		ui.Show(shown.Get, func() { toastColumn(st, toasts) })
	})
}

func toastColumn(st *state.AppState, toasts *ui.Memo[[]state.Toast]) {
	c := ui.Current()
	bottom := func() float32 {
		_ = st.Track(state.DomainToasts)
		if theme.ModalOpen(c) {
			return 18 // The page is under a dialog, whose buttons are higher up.
		}
		return 18 + st.ToastInset
	}
	ui.Column().Key("nova-toast-stack").
		Style(s.Position(s.Absolute), s.Right(18), s.Top(18), s.Bottom(bottom), s.Width(340), s.Gap(8), s.Justify(s.End)).
		PassThrough(true).
		Children(func() {
			ui.For(toasts, func(t state.Toast) string { return t.ID }, func(t state.Toast) {
				renderToastCard(st, t)
			})
		})
}

func renderToastCard(st *state.AppState, t state.Toast) {
	c := ui.Current()
	reduceMotion := c != nil && ui.Untrack(c.Preferences).ReduceMotion
	fg, icon := toastVisuals(t.Kind)

	card := theme.PopoverSurface(theme.SurfaceRow(theme.Roles.Popover).Key("toast-"+t.ID), theme.Palette{}).
		Style(s.Width(s.Fill), s.Padding(10, theme.Space12), s.Align(s.Start), s.Gap(10)).
		// With a dialog open, a press beside the buttons stays with the toast,
		// or it would close the dialog. Otherwise it goes on to the page.
		OnHover(func(bool) {}).
		PassThrough(func() bool { return !theme.ModalOpen(c) }).
		KeepFocus()

	if !reduceMotion {
		card.Style(
			ui.Animate(&ui.Transition{
				Position:     true,
				Opacity:      true,
				Pose:         true,
				Animation:    ui.Animation{Duration: theme.MotionBase, Ease: theme.EaseOut},
				ExitDuration: theme.MotionFast,
				ExitEase:     theme.EaseOut,
			}),
			s.Enter(s.Y(theme.Space8), s.Scale(0.97), s.Opacity(0)),
			s.Exit(s.X(24), s.Scale(0.96), s.Opacity(0)),
		)
	}

	// With a dialog open, Tab stays in it, though the toasts are above it.
	tabStop := func(b ui.Element) {
		ui.Effect(func() { b.TabStop(!theme.ModalOpen(c)) })
	}

	card.Children(func() {
		ui.Row().Style(s.Padding(2, 0, 0, 0), s.NoShrink(true)).Children(func() {
			theme.Icon(icon, theme.IconRow, fg)
		})

		ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
			theme.Label(theme.BodyStrong, t.Title, s.Color{})
			if t.Body != "" {
				theme.Label(theme.Small, t.Body, theme.OnPopover(theme.Roles.TextMuted))
			}
			if t.ActionLabel != "" && t.OnAction != nil {
				actBtn := theme.Button("toast-act-"+t.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: t.ActionLabel}).
					Style(s.AlignSelf(s.Start), s.Margin(theme.Space6, 0, 0, 0))
				actBtn.OnClick(func() {
					t.OnAction()
					st.DismissToast(t.ID)
				})
				tabStop(actBtn)
			}
		})

		// Without a tooltip, which would open under the toasts.
		tabStop(theme.IconButton("xmark", "", false).
			Key("toast-close-" + t.ID).
			Label("Dismiss").
			OnClick(func() {
				st.DismissToast(t.ID)
			}))
	})
}

func toastVisuals(kind state.ToastKind) (s.Color, string) {
	switch kind {
	case state.ToastSuccess:
		return s.Palette.Success, "checkmark"
	case state.ToastWarning:
		return s.Palette.Warning, "exclamationmark.triangle"
	case state.ToastError:
		return s.Palette.Danger, "exclamationmark.triangle"
	default:
		return s.Palette.Accent, "sparkles"
	}
}

// GlobalModal renders an active confirmation/prompt modal when st.Modal != nil.
func GlobalModal(st *state.AppState) {
	open := ui.NewSignal(st != nil && st.Modal != nil)
	ui.Watch(func() *state.ModalState {
		_ = st.Track(state.DomainModal)
		if st == nil {
			return nil
		}
		return st.Modal
	}, func(m, _ *state.ModalState) {
		open.Set(m != nil)
	})
	ui.Watch(open.Get, func(isOpen, wasOpen bool) {
		if !isOpen && wasOpen && st != nil && st.Modal != nil {
			st.Modal = nil
			st.Touch(state.DomainModal)
		}
	})

	theme.CoverWhile(open)
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		if st == nil || st.Modal == nil {
			return
		}
		pal := watchPalette(st)
		m := st.Modal

		backdrop.Style(s.Background(func() s.Color { return pal.Get().Scrim }), s.Align(s.Center), s.Justify(s.Center), s.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).
			Key("nova-global-modal").
			Style(
				s.Width(420),
				s.Padding(theme.Space20),
				s.Gap(theme.Space8),
				theme.Enter(theme.EnterPop),
			)

		theme.Label(theme.Heading, m.Title, theme.Roles.Text)
		if m.Body != "" {
			ui.ScrollView().Key("nova-global-modal-body").Style(s.Width(s.Fill), s.MaxHeight(360)).Children(func() {
				theme.Label(theme.Body, m.Body, theme.Roles.TextSecondary).Style(s.NoShrink(true))
			})
		}

		theme.SurfaceRow(theme.Roles.Popover).Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(theme.Space8), s.Margin(theme.Space16, 0, 0, 0)).Children(func() {
			cancelLbl := m.CancelLabel
			if cancelLbl == "" {
				cancelLbl = "Cancel"
			}
			theme.Button("modal-cancel", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: cancelLbl}).OnClick(func() {
				st.Modal = nil
				st.Touch(state.DomainModal)
			})

			if m.AltLabel != "" {
				theme.Button("modal-alt", theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: m.AltLabel}).OnClick(func() {
					st.Modal = nil
					st.Touch(state.DomainModal)
					if m.OnAlt != nil {
						m.OnAlt()
					}
				})
			}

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
				st.Touch(state.DomainModal)
				if fn != nil {
					fn()
				}
			})
		})
	})
}
