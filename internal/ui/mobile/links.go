package mobile

import (
	"path"
	"strings"

	"github.com/egoist/mygo"

	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
)

// routeOpener returns what shows the screen that the desktop has at r, or nil
// if the phone has none. It opens a page and does nothing else: links from
// outside the app come here too.
func (s *Shell) routeOpener(st *state.AppState, r state.Route) func() {
	page := func(key, id string) func() {
		if findPage(key) == nil {
			return nil
		}
		return func() { s.openPage(key, id) }
	}
	switch r.Kind {
	case state.RouteIssues:
		return func() { s.ShowTab(TabIssues) }
	case state.RouteIssueDetail:
		return func() {
			s.ShowTab(TabIssues)
			s.issues.open.Set(r.ID)
		}
	case state.RoutePullDetail:
		return func() {
			id := r.ID
			if pulls.Find(st, id) == nil {
				id = "" // The list, as on the desktop.
			}
			s.openPage(pullsPage, id)
		}
	case state.RouteAutomationDetail:
		return page(automationsPage, r.ID)
	case state.RouteSettings:
		return page(settingsPage(r.Section), "")
	case state.RouteDrive:
		switch r.Section {
		case "memory":
			return page(memoryPage, "")
		case "skills", "mcp":
			tab := exploreInstalled
			if r.Section == "mcp" {
				tab = exploreServers
			}
			return func() {
				perHub(s, newExploreUI).tab.Set(tab)
				s.openPage(explorePage, "")
			}
		}
		at := driveAt{volume: r.ID}
		if folder := path.Dir(strings.Trim(r.SubPath, "/")); at.volume != "" && folder != "." {
			at.folder = folder
		}
		return func() {
			perHub(s, newDriveUI).history.Set(false)
			s.openPage(drivePage, at.id())
		}
	}
	return page(string(r.Kind), "")
}

// ShowTab is openTab from a chat too, or from an issue.
func (s *Shell) ShowTab(tab int) {
	s.ActiveThreadID, s.ComposingNew = "", false
	s.issues.open.Set("")
	s.openTab(tab)
}

// OpenLink shows the page that a nova:// link names, except a thread's. It
// reports whether there is one.
func (s *Shell) OpenLink(st *state.AppState, dest string) bool {
	route, ok := state.ParseNovaEntityRoute(dest)
	if !ok || st == nil {
		return false
	}
	open := s.routeOpener(st, route)
	switch {
	case open != nil:
	case route.Kind == state.RouteThreads:
		open = func() { s.ShowTab(TabInbox) }
	case route.Kind == state.RouteSettings:
		open = func() { s.ShowTab(TabMore) } // which lists the settings
	default:
		return false
	}
	mygo.Haptics.Selection()
	open()
	return true
}
