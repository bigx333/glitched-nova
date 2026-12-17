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
			a[i].Kind != b[i].Kind || a[i].Effect != b[i].Effect ||
			a[i].Title != b[i].Title || a[i].Beats != b[i].Beats ||
			a[i].Body != b[i].Body ||
			a[i].ActionLabel != b[i].ActionLabel ||
			!a[i].ExpiresAt.Equal(b[i].ExpiresAt) {
			return false
		}
	}
	return true
}

// ToastStack renders Nova's bottom-center notification toast viewport with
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
	// toast animates in and the last toast animates out cleanly.
	ui.Overlay(func() {
		ui.Column().Key("nova-toast-stack").
			Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(82), s.Align(s.Center), s.Padding(0, theme.Space16), s.Gap(theme.Space8)).
			PassThrough(true).
			Children(func() {
				ui.For(toasts, func(t state.Toast) string { return t.ID }, func(t state.Toast) {
					renderToastCard(st, t)
				})
			})
	})
}

func renderToastCard(st *state.AppState, t state.Toast) {
	c := ui.Current()
	reduceMotion := c != nil && ui.Untrack(c.Preferences).ReduceMotion
	tone, icon := toastVisuals(t)
	colors := func() theme.ToneColors { return theme.Current().Tone(tone) }
	ink := func() s.Color { return colors().Ink }

	card := theme.PopoverSurface(ui.Row().Key("toast-"+t.ID), theme.Palette{}).
		Style(s.MaxWidth(440), s.Radius(theme.PanelRadius), s.Padding(10, theme.Space8, 10, theme.Space12), s.Align(s.Center), s.Gap(theme.Space12))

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
			s.Exit(s.Y(-5), s.Scale(.98), s.Opacity(0)),
		)
	}

	card.Children(func() {
		badge := ui.Box().Style(s.Width(28), s.Height(28), s.Radius(theme.PillRadius), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), s.Background(func() s.Color { return colors().Soft })).Children(func() {
			ui.DynamicOn(ink, func(color s.Color) { theme.Icon(icon, theme.IconRow, color) })
		})
		if !reduceMotion && t.Effect == state.ToastSleep {
			applyTileGag(badge, rowGagFx{kind: gagSnooze})
		}
		if !t.ExpiresAt.IsZero() && !reduceMotion {
			badge.Draw(func(p *ui.Painter, r ui.Rect) {
				span := t.ExpiresAt.Sub(t.CreatedAt)
				if p.Preferences().ReduceMotion || span <= 0 {
					return
				}
				k := min(1, max(0, float32(t.ExpiresAt.Sub(p.Now()))/float32(span)))
				if k <= 0 {
					return
				}
				var path ui.Path
				x, y := r.X+r.W/2, r.Y+r.H/2
				path.Circle(x, y, r.W/2).Cap(ui.RoundCap).Trim(0, k)
				p.Transform(ui.Rotation(-90).Around(x, y), func() { p.StrokePath(&path, 1.25, ui.Untrack(ink).Alpha(.68)) })
				p.AnimationFrameRate(20)
			})
		}
		ui.Column().Style(s.Shrink(1), s.MinWidth(0), s.Gap(theme.Space4)).Children(func() {
			theme.Label(theme.BodyStrong, t.Title, s.Color{})
			if t.Body != "" {
				theme.Label(theme.Small, t.Body, s.Palette.TextMuted)
			}
			if t.Beats[0] != "" {
				toastReceipt(c, t, ink)
			}
			if t.ActionLabel != "" && t.OnAction != nil {
				actBtn := theme.Button("toast-act-"+t.ID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Size: theme.SizeCompact, Label: t.ActionLabel}).
					Style(s.AlignSelf(s.Start), s.Margin(theme.Space6, 0, 0, 0))
				actBtn.OnClick(func() {
					t.OnAction()
					st.DismissToast(t.ID)
				})
			}
		})

		theme.IconButton("xmark", "Dismiss", false).
			Key("toast-close-" + t.ID).
			OnClick(func() {
				st.DismissToast(t.ID)
			})
	})
}

func toastReceipt(c *ui.Context, t state.Toast, ink func() s.Color) {
	last := 0
	for i, text := range t.Beats {
		if text != "" {
			last = i
		}
	}
	index := ui.NewSignal(0)
	if !ui.Untrack(c.Preferences).ReduceMotion {
		for i := 1; i <= last; i++ {
			ui.OnCleanup(c.After(time.Duration(i)*540*time.Millisecond, func() { index.Set(i) }))
		}
	}
	ui.DynamicOn(func() int {
		if c.Preferences().ReduceMotion {
			return last
		}
		return index.Get()
	}, func(i int) {
		line := theme.Mono.Apply(ui.Text(t.Beats[i])).Style(s.TextColor(ink), s.AlignSelf(s.Start), s.SingleLine(true))
		still := ui.Untrack(c.Preferences).ReduceMotion
		if t.Effect == state.ToastStamp {
			line.Style(s.Radius(theme.KbdRadius), s.BorderWidth(1), s.BorderColor(ink), s.Padding(2, theme.Space6))
			if !still {
				angle := [...]float32{-3, 2, -2}
				scale := ui.Keyframes([]ui.Keyframe{{Value: 1.27}, {At: 95 * time.Millisecond, Value: .92, Ease: theme.EaseOut}, {At: 210 * time.Millisecond, Value: 1, Ease: theme.EaseOut}}, ui.KeyframeOptions{})
				line.Style(s.Rotate(angle[i%len(angle)]), s.Scale(scale.Get))
			}
		} else if !still {
			rise := ui.Keyframes([]ui.Keyframe{{Value: 6}, {At: theme.MotionBase, Value: 0, Ease: theme.EaseOut}}, ui.KeyframeOptions{})
			line.Style(s.Y(rise.Get), theme.Enter(theme.EnterFade))
		}
	})
}

func toastVisuals(t state.Toast) (theme.Tone, string) {
	if t.Effect == state.ToastSleep {
		return theme.ToneWarning, "moon.zzz"
	}
	switch t.Kind {
	case state.ToastSuccess:
		return theme.ToneSuccess, "checkmark"
	case state.ToastWarning:
		return theme.ToneWarning, "exclamationmark.triangle"
	case state.ToastError:
		return theme.ToneDanger, "exclamationmark.triangle"
	default:
		return theme.ToneAccent, "info.circle"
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

	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		if st == nil || st.Modal == nil {
			return
		}
		p := ui.Untrack(theme.Current)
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
				st.Touch(state.DomainModal)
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
				st.Touch(state.DomainModal)
				if fn != nil {
					fn()
				}
			})
		})
	})
}
