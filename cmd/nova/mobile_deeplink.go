package main

import (
	"net/url"
	"slices"
	"strings"

	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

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
		if st == nil {
			return false
		}
		_, message, _ := state.ParseThreadLinkTarget(rawURL)
		if message == "" {
			st.ShowNewest(id) // A notification is about what is new.
		}
		sh.OpenThreadAt(st, id, message)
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
		sh.OfferHub(st, strings.TrimSpace(q.Get("name")), hubURL, strings.TrimSpace(q.Get("code")))
		return true
	default:
		return sh.OpenLink(st, rawURL)
	}
}
