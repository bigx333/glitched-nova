package mobile

import (
	"context"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/boatauth"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func (s *Shell) endBoatSignIn(message string) {
	s.boatAuthFlowID++
	s.boatAuthServerFlowID = 0
	s.boatAuthPinnedCall = nil
	s.boatChallenge.Set(nil)
	s.BoatAuthBusy = false
	s.BoatAuthError = message
	s.touch()
}

func (s *Shell) syncBoatSignIn(st *state.AppState) {
	if epoch := st.HubEpoch(); s.boatAuthEpoch != epoch {
		s.boatAuthEpoch = epoch
		s.endBoatSignIn("")
		s.boatAuthOpen.Set(false)
		s.BoatAuthEmail = ""
		s.boatAuthEmailSig.Set("")
		return
	}
	if bp := findBoatSandboxProvider(st); bp != nil {
		if bp.Credentials.Configured {
			s.boatAuthOpen.Set(false)
		}
		if s.boatChallenge.Peek() == nil {
			return
		}
		if bp.Credentials.Configured {
			s.endBoatSignIn("")
			ident := nonEmpty(bp.Credentials.MaskedHint, nonEmpty(bp.Credentials.AccountEmail, bp.Credentials.AccountLogin))
			st.PushToast(state.ToastSuccess, "Connected to boat.dev", ident)
		} else if message := boatauth.FlowError(bp.Credentials, s.boatAuthServerFlowID); message != "" {
			s.endBoatSignIn(message)
		}
	}
}

func (s *Shell) startBoatSignIn(st *state.AppState) {
	if s.BoatAuthBusy || s.boatChallenge.Peek() != nil {
		return
	}
	email := strings.TrimSpace(s.boatAuthEmailSig.Peek())
	if !boatauth.ValidEmail(email) {
		s.BoatAuthError = "Enter a valid boat.dev email address."
		s.touch()
		return
	}
	mygo.Haptics.Selection()
	s.boatAuthFlowID++
	flowID, epoch := s.boatAuthFlowID, st.HubEpoch()
	pinned := pinMobileBackendCall(st.Backend)
	s.boatAuthPinnedCall = pinned
	s.BoatAuthBusy = true
	s.BoatAuthError = ""
	s.touch()
	var res protocol.SandboxOAuthStatusResult
	runBackend(st, func(ctx context.Context) error {
		return pinned(ctx, protocol.MethodSandboxOAuthStart, protocol.SandboxOAuthStartParams{
			ProviderID: protocol.SandboxProviderBoat, Mode: "claim", Email: email,
		}, &res)
	}, func(err error) {
		if st.HubEpoch() != epoch || s.boatAuthFlowID != flowID {
			return
		}
		if err != nil {
			s.endBoatSignIn(err.Error())
			mygo.Haptics.Error()
			return
		}
		ch := boatauth.NewChallenge(res)
		if ch.URL == "" || ch.Code == "" {
			s.endBoatSignIn("Boat didn’t return a code and sign-in link. Please try again.")
			return
		}
		s.boatAuthServerFlowID = res.FlowID
		s.BoatAuthBusy = false
		s.boatChallenge.Set(ch)
		s.syncBoatSignIn(st)
		s.touch()
	})
}

func (s *Shell) disconnectBoat(st *state.AppState, cancel bool) {
	if s.BoatAuthBusy {
		return
	}
	pinned := s.boatAuthPinnedCall
	if !cancel {
		pinned = pinMobileBackendCall(st.Backend)
	}
	s.endBoatSignIn("")
	if pinned == nil {
		return
	}
	flowID, epoch := s.boatAuthFlowID, st.HubEpoch()
	s.BoatAuthBusy = true
	s.touch()
	runBackend(st, func(ctx context.Context) error {
		return pinned(ctx, protocol.MethodSandboxOAuthDisconnect, protocol.SandboxOAuthDisconnectParams{
			ProviderID: protocol.SandboxProviderBoat,
		}, nil)
	}, func(err error) {
		if st.HubEpoch() != epoch || s.boatAuthFlowID != flowID {
			return
		}
		s.BoatAuthBusy = false
		s.touch()
		if err != nil {
			if cancel {
				s.BoatAuthError = err.Error()
			} else {
				st.PushToast(state.ToastError, "Disconnect failed", err.Error())
			}
			return
		}
		if !cancel {
			s.BoatAuthEmail = ""
			s.boatAuthEmailSig.Set("")
			st.PushToast(state.ToastInfo, "Disconnected from boat.dev", "")
			fetchMobileMachines(st, s)
		}
	})
}

func renderBoatSheet(st *state.AppState, s *Shell) {
	Sheet(s.boatAuthOpen, SheetSpec{Title: "Connect boat.dev", Detents: []float32{0.48, 0.9}}, func() {
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("mach-boat-auth-box").Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, theme.Space16, ScreenMargin), style.Gap(theme.Space12)).Children(func() {
				// Keep the field mounted across keystrokes and unrelated hub updates.
				ui.DynamicOn(s.boatChallenge.Get, func(ch *boatauth.Challenge) {
					if ch != nil {
						renderBoatCode(st, s, ch)
						return
					}
					Label(Body, "Nova will show you a six-digit code to enter in your browser.", style.Color{})
					start := func() { s.startBoatSignIn(st) }
					Field("mach-boat-email-in", s.boatAuthEmailSig, FieldSpec{Label: "Boat.dev email"}).
						Placeholder("you@example.com").Capitalize(ui.CapitalizeNone).Autocorrect(false).
						Keyboard(ui.KeyboardEmail).OnChange(func() {
						if s.BoatAuthError != "" {
							s.BoatAuthError = ""
							s.touch()
						}
					}).OnSubmit(start).
						Disabled(func() bool { s.track(); return s.BoatAuthBusy })
					ui.Dynamic(func() {
						s.track()
						if s.BoatAuthError != "" {
							Notice(theme.ToneDanger, s.BoatAuthError)
						}
						Button("mach-boat-start", ButtonSpec{
							Variant: ButtonPrimary, Label: "Get code", Loading: s.BoatAuthBusy, Disabled: s.BoatAuthBusy,
						}).Style(style.Width(style.Fill)).OnClick(start)
					})
					Button("mach-boat-close", ButtonSpec{Variant: ButtonGhost, Label: "Close"}).
						Style(style.Width(style.Fill)).OnClick(func() { s.boatAuthOpen.Set(false) })
				})
			})
		})
	})
}

func renderBoatCode(st *state.AppState, s *Shell, ch *boatauth.Challenge) {
	Label(Body, "Sign in to boat.dev in your browser. Paste this code when asked for the agent code.", style.Color{})
	ui.Row().Key("mach-boat-code-card").Style(style.Width(style.Fill), style.Padding(theme.Space12),
		style.Align(style.Center), style.Justify(style.SpaceBetween), style.Radius(theme.CardRadius),
		style.Background(func() style.Color { return theme.Current().AccentSoft })).Children(func() {
		ui.Column().Style(style.Gap(theme.Space4)).Children(func() {
			Label(SheetTitle, ch.DisplayCode(), style.Color{}).Style(style.Font("monospace"), style.TextColor(func() style.Color { return theme.Current().AccentInk }))
			if ch.ExpiresAt != nil {
				Label(Meta, "Expires at "+ch.ExpiresAt.Local().Format("15:04"), style.Color{})
			}
		})
		ui.DynamicOn(ch.Copied.Get, func(copied bool) {
			icon, label := "doc.on.doc", ""
			if copied {
				icon, label = "checkmark", "Copied"
			}
			Button("mach-boat-copy-code", ButtonSpec{Variant: ButtonGhost, Compact: true, Icon: icon, Label: label, AccessLabel: "Copy code"}).
				OnClick(func() { ch.Copy(nil) })
		})
	})
	ui.Show(ch.Opened.Get, func() {
		ui.Row().Style(style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
			theme.Activity(theme.IconControl, true)
			Label(Meta, "Waiting for approval…", style.Color{})
		})
	})
	ui.DynamicOn(ch.Error.Get, func(msg string) {
		if msg != "" {
			Notice(theme.ToneDanger, msg)
		}
	})
	ui.DynamicOn(ch.ActionLabel, func(label string) {
		Button("mach-boat-open-url", ButtonSpec{Variant: ButtonPrimary, Label: label}).
			Style(style.Width(style.Fill)).OnClick(func() { ch.Continue(s.boatChallenge) })
	})
	Button("mach-boat-cancel", ButtonSpec{Variant: ButtonGhost, Label: "Cancel sign-in"}).
		Style(style.Width(style.Fill)).OnClick(func() { s.disconnectBoat(st, true) })
}
