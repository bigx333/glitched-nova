package pages

import (
	"context"
	"strings"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/boatauth"
	"glitched-nova/internal/ui/state"
)

const boatID = protocol.SandboxProviderBoat

func (ss *settingsPageState) endBoatSignIn(message string) {
	ss.stopBoatSignIn()
	ss.BoatChallenge.Set(nil)
	ss.BoatOAuthBusy.Set(false)
	ss.BoatOAuthStatusErr.Set(message)
}

// stopBoatSignIn ends a sign-in without changing what is shown, so a build can
// call it.
func (ss *settingsPageState) stopBoatSignIn() {
	ss.boatOAuthFlowID++
	if listener := ss.boatOAuthLocalListener; listener != nil {
		ss.boatOAuthLocalListener = nil
		go listener.stop()
	}
	ss.boatOAuthServerFlowID = 0
	ss.boatOAuthPinnedCall = nil
}

func (ss *settingsPageState) syncBoatSignIn(st *state.AppState) {
	if epoch := st.HubEpoch(); ss.boatOAuthEpoch != epoch {
		ss.boatOAuthEpoch = epoch
		ss.endBoatSignIn("")
		ss.BoatOAuthEmail.Set("")
		ss.BoatOAuthClientID.Set("")
		delete(ss.SandboxDrafts, boatID)
		return
	}
	if ss.BoatChallenge.Peek() == nil {
		return
	}
	for _, provider := range st.SandboxProviders {
		if provider.ID != boatID {
			continue
		}
		cred := provider.Credentials
		if cred.Configured {
			ss.endBoatSignIn("")
			st.PushToast(state.ToastSuccess, "Connected to boat.dev", boatIdentity(cred))
		} else if msg := boatauth.FlowError(cred, ss.boatOAuthServerFlowID); msg != "" {
			ss.endBoatSignIn(msg)
		}
		return
	}
}

func boatIdentity(cred protocol.SandboxCredentialStatus) string {
	return nonEmpty(cred.AccountEmail, nonEmpty(cred.AccountLogin, cred.MaskedHint))
}

func (ss *settingsPageState) startBoatSignIn(st *state.AppState, draft *sandboxCredDraft, browser bool) {
	if ss.BoatOAuthBusy.Peek() || ss.BoatChallenge.Peek() != nil {
		return
	}
	params := protocol.SandboxOAuthStartParams{
		ProviderID: boatID,
		BaseURL:    strings.TrimSpace(draft.BaseURL.Peek()),
		Org:        strings.TrimSpace(draft.Org.Peek()),
	}
	if browser {
		params.ClientID = strings.TrimSpace(ss.BoatOAuthClientID.Peek())
	} else {
		params.Email = strings.TrimSpace(ss.BoatOAuthEmail.Peek())
		if !boatauth.ValidEmail(params.Email) {
			ss.BoatOAuthStatusErr.Set("Enter a valid boat.dev email address.")
			return
		}
		ss.BoatOAuthEmail.Set(params.Email)
	}
	ss.boatOAuthFlowID++
	flowID, epoch := ss.boatOAuthFlowID, st.HubEpoch()
	pinned := pinBackendCall(st.Backend)
	ss.boatOAuthPinnedCall = pinned
	ss.BoatOAuthBusy.Set(true)
	ss.BoatOAuthStatusErr.Set("")
	bindLocal := st.Window() != nil
	var listener *boatLocalOAuthListener
	var res protocol.SandboxOAuthStatusResult
	runRPC(st, func(ctx context.Context) error {
		var err error
		params.Mode, params.Email, params.RedirectURI, listener, err = prepareBoatDesktopOAuthStart(
			ctx, st, ss, epoch, flowID, pinned, params.ClientID, params.Email, "", bindLocal,
		)
		if err != nil {
			return err
		}
		return pinned(ctx, protocol.MethodSandboxOAuthStart, params, &res)
	}, func(err error) {
		if st.HubEpoch() != epoch || ss.boatOAuthFlowID != flowID {
			if listener != nil {
				go listener.stop()
			}
			return
		}
		ss.boatOAuthLocalListener = listener
		if err != nil {
			ss.endBoatSignIn(err.Error())
			return
		}
		ch := boatauth.NewChallenge(res)
		if ch.URL == "" || (params.Mode == "claim" && ch.Code == "") {
			ss.endBoatSignIn("Boat didn’t return a sign-in link. Please try again.")
			return
		}
		ss.BoatOAuthBusy.Set(false)
		ss.boatOAuthServerFlowID = res.FlowID
		ss.BoatChallenge.Set(ch)
		// A provider update can arrive before the start RPC returns.
		ss.syncBoatSignIn(st)
		if ss.BoatChallenge.Peek() == ch && ch.Code == "" {
			// PKCE goes straight to the browser. With a code the user
			// explicitly chooses when to copy it and switch to the browser.
			ch.Continue(ss.BoatChallenge)
		}
	})
}

func (ss *settingsPageState) disconnectBoat(st *state.AppState, cancel bool) {
	if ss.BoatOAuthBusy.Peek() {
		return
	}
	pinned := ss.boatOAuthPinnedCall
	if !cancel {
		pinned = pinBackendCall(st.Backend)
	}
	ss.endBoatSignIn("")
	if pinned == nil {
		return
	}
	epoch, flowID := st.HubEpoch(), ss.boatOAuthFlowID
	ss.BoatOAuthBusy.Set(true)
	runRPC(st, func(ctx context.Context) error {
		return pinned(ctx, protocol.MethodSandboxOAuthDisconnect, protocol.SandboxOAuthDisconnectParams{ProviderID: boatID}, nil)
	}, func(err error) {
		if st.HubEpoch() != epoch || ss.boatOAuthFlowID != flowID {
			return
		}
		ss.BoatOAuthBusy.Set(false)
		if err != nil {
			ss.BoatOAuthStatusErr.Set(err.Error())
			return
		}
		if !cancel {
			ss.BoatOAuthEmail.Set("")
			updateSandboxProviderCredStatus(st, boatID, protocol.SandboxCredentialStatus{Source: "none"})
			st.Touch(state.DomainData)
			st.PushToast(state.ToastInfo, "Disconnected from boat.dev", "")
		}
	})
}
