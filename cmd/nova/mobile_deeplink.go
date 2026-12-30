package main

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// mobileAutoPairDispatch executes UI-thread state updates after background
// auto-pairing completes. Tests may wrap it to synchronize without sleeping.
var mobileAutoPairDispatch = func(st *state.AppState, fn func()) {
	st.Dispatch(fn)
}

func parseAllowedHubURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return nil, false
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return nil, false
	}
	return u, true
}

// applyMobileDeepLink handles nova:// and glitched-nova:// URLs on mobile.
// Any app and any website can open one, so a link only opens a page. That of a
// hub to pair with,
//
//	nova://pair?url=<HUB_URL>&code=<NOVA-XXXX-XXXX>&name=<NAME>
//
// fills in the pairing form, whose Connect is the user's to tap, whatever the
// address and whatever else the link says. hub= is an alias of url=.
func applyMobileDeepLink(rawURL string, st *state.AppState, sh *mobile.Shell) bool {
	if sh == nil {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (!strings.EqualFold(u.Scheme, "nova") && !strings.EqualFold(u.Scheme, "glitched-nova")) {
		return false
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	pathParts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(pathParts) == 1 && pathParts[0] == "" {
		pathParts = nil
	}
	id := ""
	if len(pathParts) > 0 {
		id = strings.TrimSpace(pathParts[0])
	}

	// A notification's link names its hub, as another may be in use now. That of
	// a pairing link is the one to pair with.
	_, page := state.ParseNovaEntityRoute(rawURL)
	page = page || slices.Contains([]string{"", "new", "home", "thread", "t", "inbox", "chat", "agents", "captains"}, host)
	if hub := u.Query().Get("hub"); page && hub != "" && st != nil && hub != st.ActiveHub.ID {
		what := "page"
		if (host == "thread" || host == "t") && id != "" {
			what = "thread"
		}
		sh.OpenMachines()
		st.PushToast(state.ToastInfo, "This "+what+" is on another hub", "Switch to that hub to open it.")
		return true
	}

	switch host {
	case "", "new", "home":
		sh.ActiveThreadID = ""
		sh.ComposingNew = true
		sh.Sync()
		return true
	case "thread", "t":
		if id == "" {
			sh.ShowTab(mobile.TabInbox)
			return true
		}
		sh.ActiveThreadID = id
		sh.LastThreadID = id
		sh.ComposingNew = false
		sh.Sync()
		return true
	case "threads", "inbox":
		sh.ShowTab(mobile.TabInbox)
		return true
	case "chat":
		sh.ShowTab(mobile.TabChat)
		return true
	case "agents", "captains":
		sh.ShowTab(mobile.TabAgents)
		return true
	case "machines", "hosts", "hubs":
		sh.OpenMachines()
		return true
	case "pair":
		q := u.Query()
		hubURL := strings.TrimSpace(q.Get("url"))
		if hubURL == "" {
			hubURL = strings.TrimSpace(q.Get("hub"))
		}
		if hubURL != "" {
			if _, ok := parseAllowedHubURL(hubURL); !ok {
				sh.HubStatusMsg = "Unsupported hub URL scheme (expected http or https)."
				sh.HubStatusIsErr = true
				sh.HubPairSheetOpen = true
				sh.Sync()
				return true
			}
		}
		sh.OfferHub(st, strings.TrimSpace(q.Get("name")), hubURL, strings.TrimSpace(q.Get("code")))
		return true
	default:
		return sh.OpenLink(st, rawURL)
	}
}

// triggerMobileAutoPair pairs with the hub of the app's environment, which only
// whoever starts the app sets, and never with that of a link. It starts a
// background AddAndConnectHub call on the mobile
// shell, updating busy/status state, closing the pairing sheet on success, and
// pushing a toast on completion. Must be called on the UI thread.
func triggerMobileAutoPair(ctx context.Context, st *state.AppState, sh *mobile.Shell, params state.HubConnectParams) bool {
	if st == nil || st.Hubs == nil || sh == nil || sh.HubConnectBusy {
		return false
	}
	params.Address = strings.TrimSpace(params.Address)
	params.PairingCode = strings.TrimSpace(params.PairingCode)
	params.Token = strings.TrimSpace(params.Token)
	params.Name = strings.TrimSpace(params.Name)
	if params.Address == "" || (params.PairingCode == "" && params.Token == "") {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}

	sh.HubURL = params.Address
	if params.PairingCode != "" {
		sh.HubPairingCode = params.PairingCode
		sh.HubConnectMode = 0
	}
	if params.Name != "" {
		sh.HubName = params.Name
	}
	sh.HubConnectBusy = true
	sh.HubStatusMsg = "Pairing with hub…"
	sh.HubStatusIsErr = false
	sh.Sync()
	ended := st.AskForHubSwitch()

	hubs := st.Hubs
	dispatch := mobileAutoPairDispatch

	go func() {
		added, err := hubs.AddAndConnectHub(ctx, params)
		dispatch(st, func() {
			defer sh.Sync()
			sh.HubConnectBusy = false
			ended()
			if err != nil {
				sh.HubStatusMsg = err.Error()
				sh.HubStatusIsErr = true
				st.PushToast(state.ToastError, "Hub pairing failed", err.Error())
				return
			}
			sh.HubURL = ""
			sh.HubPairingCode = ""
			sh.HubToken = ""
			sh.HubTokenHeader = ""
			sh.HubName = ""
			sh.HubStatusMsg = ""
			sh.HubStatusIsErr = false
			sh.HubPairSheetOpen = false
			sh.MachinesFetched = false

			label := strings.TrimSpace(added.Name)
			if label == "" {
				label = params.Name
			}
			if label == "" {
				label = params.Address
			}
			st.PushToast(state.ToastSuccess, "Connected to hub", label)
			st.RefreshHubs()
			st.Touch(state.DomainConnection, state.DomainData)
		})
	}()
	return true
}
