package main

import (
	"context"
	"net"
	"net/url"
	"strings"

	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// mobileAutoPairDispatch executes UI-thread state updates after background
// auto-pairing completes. Tests may wrap it to synchronize without sleeping.
var mobileAutoPairDispatch = func(st *state.AppState, fn func()) {
	st.Dispatch(fn)
}

func isTruthyDeepLinkFlag(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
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

func isLoopbackHubURL(raw string) bool {
	u, ok := parseAllowedHubURL(raw)
	if !ok {
		return false
	}
	host := strings.TrimSpace(u.Hostname())
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.Equal(net.IPv4(127, 0, 0, 1)) || ip.Equal(net.IPv6loopback) || ip.Equal(net.IPv4(10, 0, 2, 2))
}

// applyMobileDeepLink handles nova:// and glitched-nova:// URLs on mobile.
// Supported pairing format:
//
//	nova://pair?url=<HUB_URL>&code=<NOVA-XXXX-XXXX>&name=<NAME>&connect=1
//
// Accepts hub= as an alias for url= and auto=1 / connect=true to trigger
// automatic pairing in the background without manual typing.
func applyMobileDeepLink(rawURL string, st *state.AppState, sh *mobile.Shell) bool {
	return applyMobileDeepLinkWithContext(context.Background(), rawURL, st, sh)
}

func applyMobileDeepLinkWithContext(ctx context.Context, rawURL string, st *state.AppState, sh *mobile.Shell) bool {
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

	switch host {
	case "", "new", "home":
		sh.ActiveThreadID = ""
		sh.ComposingNew = true
		sh.Sync()
		return true
	case "thread", "t":
		if id == "" {
			sh.ActiveThreadID = ""
			sh.ComposingNew = false
			sh.ActiveTab = mobile.TabInbox
			sh.Sync()
			return true
		}
		// A notification's link names its hub, as another may be in use now.
		if hub := u.Query().Get("hub"); hub != "" && st != nil && hub != st.ActiveHub.ID {
			sh.ActiveThreadID = ""
			sh.ComposingNew = false
			sh.ActiveTab = mobile.TabMachines
			st.PushToast(state.ToastInfo, "This thread is on another hub", "Switch to that hub to open it.")
			sh.Sync()
			return true
		}
		sh.ActiveThreadID = id
		sh.LastThreadID = id
		sh.ComposingNew = false
		sh.Sync()
		return true
	case "threads", "inbox":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabInbox
		sh.Sync()
		return true
	case "chat":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabChat
		sh.Sync()
		return true
	case "agents", "captains":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabAgents
		sh.Sync()
		return true
	case "machines", "hosts", "hubs":
		sh.ActiveThreadID = ""
		sh.ComposingNew = false
		sh.ActiveTab = mobile.TabMachines
		sh.Sync()
		return true
	case "pair":
		q := u.Query()
		hubURL := strings.TrimSpace(q.Get("url"))
		if hubURL == "" {
			hubURL = strings.TrimSpace(q.Get("hub"))
		}
		code := strings.TrimSpace(q.Get("code"))
		name := strings.TrimSpace(q.Get("name"))
		autoConnect := isTruthyDeepLinkFlag(q.Get("connect")) || isTruthyDeepLinkFlag(q.Get("auto"))

		if hubURL != "" {
			if _, ok := parseAllowedHubURL(hubURL); !ok {
				sh.HubStatusMsg = "Unsupported hub URL scheme (expected http or https)."
				sh.HubStatusIsErr = true
				sh.HubPairSheetOpen = true
				sh.Sync()
				return true
			}
			sh.HubURL = hubURL
		}
		if code != "" {
			sh.HubPairingCode = code
			sh.HubConnectMode = 0
		}
		if name != "" {
			sh.HubName = name
		}

		alreadyConnected := st != nil && (st.Connection == state.ConnConnected || st.IsRemoteHub())
		if autoConnect && hubURL != "" && code != "" {
			if isLoopbackHubURL(hubURL) && !alreadyConnected && st != nil && st.Hubs != nil {
				triggerMobileAutoPair(ctx, st, sh, state.HubConnectParams{
					Name:        name,
					Address:     hubURL,
					PairingCode: code,
					Activate:    true,
				})
				return true
			}
			sh.HubPairSheetOpen = true
			sh.HubStatusMsg = "Review hub address and tap Connect to pair."
			sh.HubStatusIsErr = false
			sh.Sync()
			return true
		}

		if alreadyConnected {
			sh.HubPairSheetOpen = true
		}
		sh.Sync()
		return true
	default:
		return false
	}
}

// triggerMobileAutoPair starts a background AddAndConnectHub call on the mobile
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
	st.HubSwitching = true
	st.Touch(state.DomainConnection)

	hubs := st.Hubs
	dispatch := mobileAutoPairDispatch

	go func() {
		added, err := hubs.AddAndConnectHub(ctx, params)
		dispatch(st, func() {
			defer sh.Sync()
			sh.HubConnectBusy = false
			st.HubSwitching = false
			if err != nil {
				sh.HubStatusMsg = err.Error()
				sh.HubStatusIsErr = true
				st.PushToast(state.ToastError, "Hub pairing failed", err.Error())
				return
			}
			if added.Kind == "" {
				added.Kind = "remote"
			}
			if added.Address == "" {
				added.Address = params.Address
			}
			added.Active = true
			st.ActiveHub = added
			st.Connection = state.ConnConnected
			st.ConnectionError = ""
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
				label = added.Address
			}
			st.PushToast(state.ToastSuccess, "Connected to hub", label)
			st.RefreshHubs()
			st.Touch(state.DomainConnection, state.DomainData)
		})
	}()
	return true
}
