package pages

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/boatauth"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// renderBoatProvider builds the row of boat.dev. Its account opens in a dialog,
// and on the phone on a screen of its own (RenderPhoneBoat).
func (ss *settingsPageState) renderBoatProvider(st *state.AppState, cred func() protocol.SandboxCredentialStatus, pal *ui.Memo[theme.Palette]) {
	kit := phoneKit()
	open := ss.ShowBoat
	connected := func() bool { return cred().Configured }
	if kit == nil {
		ui.OnCleanup(func() { open.Set(false) })
		ss.closeBoatOnceSettled(st, connected)
	}

	show := func() {
		if ss.BoatOAuthEmail.Peek() == "" {
			ss.BoatOAuthEmail.Set(cred().AccountEmail)
		}
		open.Set(true)
		if kit != nil {
			kit.OpenBoat()
		}
		if !connected() && ss.BoatChallenge.Peek() == nil {
			ss.askBoatClient(st)
		}
	}

	ss.followBoatStarts(st, connected)

	ui.Row().Key("sb-prov-row-boat").Style(style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16),
		style.Align(style.Center), style.Gap(theme.Space16), style.Wrap(kit != nil)).Children(func() {
		ui.Column().Style(style.Grow(1), setBeside(180), style.Gap(theme.Space4)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				theme.BodyStrong.Apply(ui.Text("boat.dev"))
				ui.Show(connected, func() { theme.TonalChip(theme.ToneSuccess, "Connected") })
			})
			theme.Small.Apply(ui.Text(func() string {
				c := cred()
				switch {
				case c.Configured:
					return nonEmpty(boatIdentity(c), "Connected to this hub")
				case ss.BoatChallenge.Get() != nil:
					return "Finish signing in to connect this hub."
				case c.Revoked:
					return "Your connection expired. Sign in again to resume your sandboxes."
				default:
					return "Run Ubuntu sandboxes in the cloud with your boat.dev account."
				}
			})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			ui.Show(func() bool { return connected() && boatStartsLine(ss.boatStarts.Get()) != "" }, func() {
				theme.Small.Apply(ui.Text(func() string { return boatStartsLine(ss.boatStarts.Get()) })).Key("sb-boat-starts").
					Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
			boatError(func() string {
				c := cred()
				if c.Revoked || ss.BoatChallenge.Get() != nil {
					return ""
				}
				return c.Error
			})
		})
		type action struct{ label, access string }
		ui.DynamicOn(func() action {
			switch {
			case connected():
				return action{"Manage", "Manage boat.dev"}
			case ss.BoatChallenge.Get() != nil:
				return action{"Resume sign-in", "Resume boat.dev sign-in"}
			case cred().Revoked:
				return action{"Sign in again", "Sign in to boat.dev again"}
			default:
				return action{"Sign in", "Sign in to boat.dev"}
			}
		}, func(a action) {
			setButton("sb-prov-cfg-boat", "", a.label, false, show).Label(a.access)
		})
	})

	if kit != nil {
		return
	}
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(style.Background(func() style.Color { return pal.Get().Scrim }), style.Padding(theme.Space24))
		theme.ModalSurface(panel, theme.Palette{}).Key("sb-boat-oauth-box").Label("boat.dev account").
			Style(style.Width(432), style.Padding(theme.Space24), style.Gap(theme.Space20), theme.Enter(theme.EnterPop))
		ss.renderBoatAccount(st, cred)
	})
}

// followBoatStarts asks the hub how many starts are left at boat.dev, once the
// account shows and after each change of it or of the hub.
func (ss *settingsPageState) followBoatStarts(st *state.AppState, connected func() bool) {
	type of struct {
		epoch     uint64
		connected bool
	}
	ui.Watch(func() of {
		st.Track(state.DomainConnection, state.DomainData)
		return of{st.HubEpoch(), connected()}
	}, func(now, _ of) {
		ss.boatStarts.Set(protocol.SandboxStarts{})
		if !now.connected || st.Backend == nil {
			return
		}
		pinned := pinBackendCall(st.Backend)
		var starts protocol.SandboxStarts
		runRPC(st, func(ctx context.Context) error {
			return pinned(ctx, protocol.MethodSandboxStarts, protocol.SandboxStartsParams{ProviderID: boatID}, &starts)
		}, func(err error) {
			if err == nil && now.epoch == st.HubEpoch() && ui.Untrack(connected) {
				ss.boatStarts.Set(starts)
			}
		})
	})
}

// boatStartsLine says what the account has left, or nothing if that isn't known.
func boatStartsLine(s protocol.SandboxStarts) string {
	var parts []string
	if s.PerDay > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d starts left today", s.Left, s.PerDay))
	}
	if s.WalletDollars != nil {
		parts = append(parts, "Wallet "+dollars(*s.WalletDollars))
	}
	return strings.Join(parts, " · ")
}

func dollars(v float64) string {
	if v < 0 {
		return fmt.Sprintf("-$%.2f", -v)
	}
	return fmt.Sprintf("$%.2f", v)
}

// askBoatClient asks whether the hub has an OAuth client, which can skip the
// agent code entirely. A failed lookup must never block the normal email path.
func (ss *settingsPageState) askBoatClient(st *state.AppState) {
	pinned, epoch, saves := pinBackendCall(st.Backend), st.HubEpoch(), ss.boatClientSaves
	var status protocol.SandboxOAuthStatusResult
	runRPC(st, func(ctx context.Context) error {
		return pinned(ctx, protocol.MethodSandboxOAuthStatus, protocol.SandboxOAuthStatusParams{ProviderID: boatID}, &status)
	}, func(err error) {
		if err == nil && epoch == st.HubEpoch() && saves == ss.boatClientSaves {
			ss.boatClient.Set(status.ClientConfigured)
		}
	})
}

// closeBoatOnceSettled closes the account when it gets connected or
// disconnected, and when the hub changes.
func (ss *settingsPageState) closeBoatOnceSettled(st *state.AppState, connected func() bool) {
	type of struct {
		epoch     uint64
		connected bool
	}
	now := func() of {
		st.Track(state.DomainConnection, state.DomainData)
		return of{st.HubEpoch(), connected()}
	}
	opened := ui.Untrack(now)
	ui.Watch(now, func(v, _ of) {
		if v != opened {
			opened = v
			ss.ShowBoat.Set(false)
		}
	})
}

// renderBoatAccount builds the sign-in at boat.dev, or the account that is
// signed in, with its settings.
func (ss *settingsPageState) renderBoatAccount(st *state.AppState, cred func() protocol.SandboxCredentialStatus) {
	connected := func() bool { return cred().Configured }
	ss.boatShown = true
	ui.OnCleanup(func() { ss.boatShown = false })
	advanced := ui.NewSignal(false)
	closeDialog := func() { ss.ShowBoat.Set(false) }
	showAdvanced := func() {
		setAction("sb-boat-advanced", theme.ButtonGhost, "gearshape", "Advanced", func() {
			advanced.Set(true)
		}).Disabled(ss.BoatOAuthBusy)
	}
	ui.DynamicOn(advanced.Get, func(editing bool) {
		if editing {
			ss.renderBoatAdvanced(st, ui.Untrack(connected), ss.boatClient, func() { advanced.Set(false) })
			return
		}
		if ui.Untrack(connected) {
			boatHeader("boat.dev account", "")
			theme.BodyStrong.Apply(ui.Text(func() string { return boatIdentity(cred()) }))
			boatDescription("Boat bills your account directly for sandboxes on this hub.")
			boatError(ss.BoatOAuthStatusErr.Get)
			boatActions(style.End).Children(func() {
				showAdvanced()
				boatSpace()
				setButton("sb-test-key-boat", "", "Test", false, func() {
					ss.testBoat(st)
				}).Label("Test boat.dev").Disabled(ss.BoatOAuthBusy)
				setButton("sb-boat-oauth-disconnect", "", "Disconnect", true, func() {
					ss.disconnectBoat(st, false)
				}).Label("Disconnect Boat").Disabled(ss.BoatOAuthBusy)
				if phoneKit() == nil {
					setButton("sb-boat-done", "", "Done", false, closeDialog)
				}
			})
			return
		}
		ui.DynamicOn(ss.BoatChallenge.Get, func(ch *boatauth.Challenge) {
			if ch != nil {
				ss.renderBoatApproval(st, ch)
				return
			}
			ss.renderBoatEmail(st, ss.boatClient, showAdvanced, closeDialog)
		})
	})
}

// boatActions builds the line of buttons under the account, which wraps on the
// phone. boatSpace parts those at its start from those at its end.
func boatActions(justify style.Alignment) ui.Element {
	return ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(justify), style.Gap(theme.Space8), style.Wrap(phoneKit() != nil))
}

func boatSpace() {
	if phoneKit() == nil {
		ui.Box().Style(style.Grow(1))
	}
}

func boatHeader(title, step string) {
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space12)).Children(func() {
		if phoneKit() == nil { // whose screen has a title already
			theme.OrbitIcon("sailboat.fill", theme.RowHeightTwoLine, theme.IconEmpty)
		}
		theme.Heading.Apply(ui.Text(title)).Role(ui.RoleHeading).Level(1)
		if step != "" {
			ui.Box().Style(style.Grow(1))
			theme.SmallStrong.Apply(ui.Text(step)).Style(style.NoShrink(true), style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
		}
	})
}

func boatDescription(text string) {
	theme.Body.Apply(ui.Text(text)).Style(style.Width(style.Fill), style.LineHeight(1.4),
		style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
}

func boatError(message func() string) {
	ui.Show(func() bool { return message() != "" }, func() {
		theme.Body.Apply(ui.Text(message)).Style(style.Width(style.Fill), style.TextColor(func() style.Color { return theme.Current().DangerInk }))
	})
}

func (ss *settingsPageState) renderBoatEmail(st *state.AppState, configured *ui.Signal[bool], advanced, closeDialog func()) {
	// The browser's answer goes to this app, which a phone may have put to
	// sleep by then. The code needs no answer, so it comes first there.
	phone := phoneKit() != nil
	useEmail := ui.NewSignal(phone)
	browser := func() bool {
		return configured.Get() && !useEmail.Get()
	}
	start := func() { ss.startBoatSignIn(st, ui.Untrack(browser)) }
	ui.DynamicOn(browser, func(skipCode bool) {
		if skipCode {
			boatHeader("Connect boat.dev", "")
			boatDescription("This hub supports browser sign-in. Approve access on boat.dev, then return to Nova.")
			setAction("sb-boat-use-email", theme.ButtonGhost, "", "Use an email and code instead", func() { useEmail.Set(true) }).Disabled(ss.BoatOAuthBusy)
			return
		}
		boatHeader("Connect boat.dev", "Step 1 of 2")
		boatDescription("Enter your boat.dev email. Nova will show you a six-digit code to enter in your browser.")
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
			theme.BodyStrong.Apply(ui.Text("Account email"))
			email := setFieldOf(ss.BoatOAuthEmail, theme.FieldSpec{Size: theme.SizeLarge})
			email.Placeholder("you@example.com").Autocorrect(false).Capitalize(ui.CapitalizeNone).Keyboard(ui.KeyboardEmail).
				OnChange(func() {
					useEmail.Set(true)
					ss.BoatOAuthStatusErr.Set("")
				}).OnSubmit(start).Key("sb-boat-oauth-email").Label("Boat.dev email").
				Style(style.Width(style.Fill)).Disabled(ss.BoatOAuthBusy)
			if !phone {
				email.AutoFocus()
			}
		})
		if phone {
			ui.Show(configured.Get, func() {
				setAction("sb-boat-use-browser", theme.ButtonGhost, "", "Sign in without a code instead", func() { useEmail.Set(false) }).Disabled(ss.BoatOAuthBusy)
			})
		}
	})
	boatError(ss.BoatOAuthStatusErr.Get)
	boatActions(style.SpaceBetween).Children(func() {
		advanced()
		boatSpace()
		if !phone { // Back does it
			setAction("sb-boat-close", theme.ButtonGhost, "", "Cancel", closeDialog).Disabled(ss.BoatOAuthBusy)
		}
		ui.Dynamic(func() {
			label := "Get code"
			if browser() {
				label = "Continue in browser"
			}
			busy := ss.BoatOAuthBusy.Get()
			setSpecButton("sb-boat-oauth-start", theme.ButtonSpec{Label: label, Variant: theme.ButtonPrimary,
				Size: theme.SizeLarge, Loading: busy, Disabled: busy}).OnClick(start)
		})
	})
}

func (ss *settingsPageState) renderBoatApproval(st *state.AppState, ch *boatauth.Challenge) {
	phone := phoneKit() != nil
	if ch.Code != "" {
		boatHeader("Approve on boat.dev", "Step 2 of 2")
		boatDescription("Sign in to boat.dev in your browser. When asked for the agent code, paste these six digits.")
		ui.Row().Key("sb-boat-claim-pending").Style(style.Width(style.Fill), style.Padding(theme.Space16),
			style.Radius(theme.CardRadius), style.Align(style.Center), style.Justify(style.SpaceBetween),
			style.Background(func() style.Color { return theme.Current().Tone(theme.ToneAccent).Soft })).Children(func() {
			ui.Column().Style(style.Gap(theme.Space6)).Children(func() {
				theme.Heading.Apply(ui.Text(ch.DisplayCode())).Style(style.Font("monospace"),
					style.TextColor(func() style.Color { return theme.Current().Tone(theme.ToneAccent).Ink }))
				if ch.ExpiresAt != nil {
					theme.Small.Apply(ui.Text("Expires at " + ch.ExpiresAt.Local().Format("15:04"))).
						Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
				}
			})
			ui.DynamicOn(ch.Copied.Get, func(copied bool) {
				icon, label := "doc.on.doc", ""
				if copied {
					icon, label = "checkmark", "Copied"
				}
				setSpecButton("sb-boat-copy-code", theme.ButtonSpec{
					Variant: theme.ButtonGhost, Icon: icon, Label: label, Tooltip: "Copy code",
				}).Label("Copy Boat code").OnClick(func() { ch.Copy(nil) })
			})
		})
	} else {
		boatHeader("Continue in your browser", "")
		boatDescription("Approve access on boat.dev. Nova will connect automatically when you finish.")
	}
	ui.Show(ch.Opened.Get, func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
			theme.Activity(theme.IconControl, true)
			theme.Small.Apply(ui.Text("Waiting for approval on boat.dev…")).Style(style.TextColor(func() style.Color { return theme.Current().TextSecondary }))
		})
	})
	boatError(ch.Error.Get)
	boatActions(style.SpaceBetween).Children(func() {
		cancel := func() {
			setAction("sb-boat-cancel-claim", theme.ButtonGhost, "", "Cancel sign-in", func() {
				ss.disconnectBoat(st, true)
			}).Label("Cancel Boat sign-in")
		}
		if !phone {
			cancel()
		}
		ui.DynamicOn(ch.ActionLabel, func(label string) {
			reopen := setSpecButton("sb-boat-oauth-reopen", theme.ButtonSpec{Variant: theme.ButtonPrimary, Size: theme.SizeLarge,
				Icon: "arrow.up.right.square", Label: label}).OnClick(func() { ch.Continue(ss.BoatChallenge) })
			if !phone {
				reopen.AutoFocus()
			}
		})
		if phone { // under the other, where they don't fit beside each other
			cancel()
		}
	})
}

func (ss *settingsPageState) renderBoatAdvanced(st *state.AppState, connected bool, configured *ui.Signal[bool], back func()) {
	boatHeader("Advanced settings", "")
	saved := sandboxCredStatus(st, boatID)
	org := ui.NewSignal(saved.Org)
	baseURL := ui.NewSignal(saved.BaseURL)
	clientID := ui.NewSignal("")
	field := func(value *ui.Signal[string], key, label, access string) {
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
			setFieldLabel(label)
			setField(value).Key(key).Label(access).Style(style.Width(style.Fill)).Disabled(ss.BoatOAuthBusy)
		})
	}
	field(org, "sb-org-boat", "Organization wallet", "boat.dev organization")
	field(baseURL, "sb-url-boat", "Custom base URL", "boat.dev base URL")
	if !connected {
		field(clientID, "sb-boat-oauth-client-id", "OAuth client ID", "Boat OAuth Client ID")
		if ui.Untrack(configured.Get) {
			boatDescription("All fields are optional. This hub has a client ID, which stays unless you enter another one.")
		} else {
			boatDescription("All fields are optional. A client ID enables browser sign-in without a code.")
		}
	} else {
		boatDescription("Changing the server address may require signing in again.")
	}
	saveError, left := ui.NewSignal(""), false
	ui.OnCleanup(func() { left = true })
	boatError(saveError.Get)
	boatActions(style.End).Children(func() {
		setButton("sb-boat-back", "", "Back", false, back).Disabled(ss.BoatOAuthBusy)
		setPrimaryButton("sb-save-opts-boat", "", "Save settings", func() {
			params := protocol.SandboxSetCredentialsParams{ProviderID: boatID, BaseURL: strings.TrimSpace(baseURL.Peek()), Extra: map[string]string{"org": strings.TrimSpace(org.Peek())}}
			if v := strings.TrimSpace(clientID.Peek()); v != "" {
				params.Extra["oauth_client_id"] = v
			}
			ss.saveBoat(st, params, func(err error) {
				switch {
				case err == nil:
					back()
				case left:
					st.PushToast(state.ToastError, "Boat settings not saved", err.Error())
				default:
					saveError.Set(err.Error())
				}
			})
		}).Label("Save boat.dev settings").Disabled(ss.BoatOAuthBusy)
	})
}

func (ss *settingsPageState) saveBoat(st *state.AppState, params protocol.SandboxSetCredentialsParams, done func(error)) {
	pinned, epoch := pinBackendCall(st.Backend), st.HubEpoch()
	ss.BoatOAuthBusy.Set(true)
	var status protocol.SandboxCredentialStatus
	runRPC(st, func(ctx context.Context) error {
		return pinned(ctx, protocol.MethodSandboxSetCredentials, params, &status)
	}, func(err error) {
		if st.HubEpoch() != epoch {
			return
		}
		ss.BoatOAuthBusy.Set(false)
		if err == nil {
			status.Org = nonEmpty(status.Org, params.Extra["org"])
			if params.Extra["oauth_client_id"] != "" {
				ss.boatClientSaves++
				ss.boatClient.Set(true)
			}
			ss.BoatOAuthStatusErr.Set("")
			updateSandboxProviderCredStatus(st, boatID, status)
			st.Touch(state.DomainData)
			st.PushToast(state.ToastSuccess, "Boat settings saved", "")
		}
		done(err)
	})
}

func (ss *settingsPageState) testBoat(st *state.AppState) {
	// Of what the hub has: see startBoatSignIn.
	params := protocol.SandboxTestCredentialsParams{ProviderID: boatID}
	var status protocol.SandboxCredentialStatus
	pinned, epoch := pinBackendCall(st.Backend), st.HubEpoch()
	ss.BoatOAuthBusy.Set(true)
	ss.BoatOAuthStatusErr.Set("")
	runRPC(st, func(ctx context.Context) error {
		return pinned(ctx, protocol.MethodSandboxTestCredentials, params, &status)
	}, func(err error) {
		if st.HubEpoch() != epoch {
			return
		}
		ss.BoatOAuthBusy.Set(false)
		if err != nil {
			ss.BoatOAuthStatusErr.Set(err.Error())
			return
		}
		status.Org = nonEmpty(status.Org, sandboxCredStatus(st, boatID).Org)
		updateSandboxProviderCredStatus(st, boatID, status)
		st.Touch(state.DomainData)
		if status.Valid != nil && !*status.Valid {
			ss.BoatOAuthStatusErr.Set(nonEmpty(status.Error, "Couldn’t verify this session."))
		} else {
			st.PushToast(state.ToastSuccess, "boat.dev connected", nonEmpty(status.MaskedHint, "Boat session verified"))
		}
	})
}

// sandboxCredStatus is what the hub last said of a provider's credentials.
func sandboxCredStatus(st *state.AppState, id protocol.SandboxProviderID) protocol.SandboxCredentialStatus {
	for _, sp := range st.SandboxProviders {
		if sp.ID == id {
			return sp.Credentials
		}
	}
	return protocol.SandboxCredentialStatus{}
}
