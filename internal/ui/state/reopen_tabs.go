package state

import "slices"

// SavedTabs is what the window had open, for the next start of the app.
type SavedTabs struct {
	Hub    string     `json:"hub"`
	Tabs   []SavedTab `json:"tabs"`
	Active int        `json:"active"` // Into Tabs.
}

// SavedTab is one of the SavedTabs. Its Back and Forward aren't kept.
type SavedTab struct {
	Route  Route `json:"route"`
	Pinned bool  `json:"pinned,omitempty"`
}

// maxSavedTabs bounds what a start brings back.
const maxSavedTabs = 40

// OpenTabs returns the tabs to keep for the next start. It says no while the ones
// of the last start still wait for the hub's threads: they'd be lost.
func (s *AppState) OpenTabs() (SavedTabs, bool) {
	if s.reopen != nil || s.ActiveHub.ID == "" {
		return SavedTabs{}, false
	}
	saved := SavedTabs{Hub: s.ActiveHub.ID, Active: -1}
	for _, tab := range s.Tabs {
		active := tab.ID == s.ActiveTabID
		r := tab.Route
		if r.Kind == RouteNew { // What it was opened with was for once.
			r = Route{Kind: RouteNew}
		}
		if r.Kind == RouteThread && IsPendingLaunchID(r.ID) || len(saved.Tabs) == maxSavedTabs && !active {
			continue
		}
		if active {
			saved.Active = len(saved.Tabs)
		}
		saved.Tabs = append(saved.Tabs, SavedTab{Route: r, Pinned: tab.Pinned})
	}
	return saved, true
}

// ReopenTabs has the tabs of the last start open again as soon as the threads of
// their hub are known (ShowReopened).
func (s *AppState) ReopenTabs(saved SavedTabs) {
	if len(saved.Tabs) > 0 {
		s.reopen = &saved
	}
}

// StayHere keeps the tab on screen in front when the last start's tabs open
// again: the user has begun something in it.
func (s *AppState) StayHere() { s.stayHere = true }

// ShowReopened opens the tabs of the last start, now that the hub's threads are
// listed. Threads that are no longer there stay closed. Tabs that were opened
// since stay, and so does the one in front unless it is the untouched first page.
func (s *AppState) ShowReopened() {
	if s.reopen == nil {
		return
	}
	saved := *s.reopen
	s.reopen = nil
	if saved.Hub != s.ActiveHub.ID {
		return
	}

	untouched := !s.stayHere && len(s.Tabs) == 1 && len(s.Tabs[0].History) == 1 && s.Tabs[0].Route == Route{Kind: RouteNew}
	since := s.Tabs
	if untouched {
		since = nil
	}
	isOpen := func(r Route) bool {
		return slices.ContainsFunc(since, func(tab Tab) bool {
			return tab.Route.Key() == r.Key() || tab.Route.Kind == RouteNew && r.Kind == RouteNew
		})
	}
	var tabs []Tab
	front := ""
	for i, t := range saved.Tabs {
		if t.Route.Kind == "" || isOpen(t.Route) {
			continue
		}
		if t.Route.Kind == RouteThread {
			if _, ok := s.FindThread(t.Route.ID); !ok {
				continue
			}
		}
		tab := Tab{ID: s.nextID("tab"), Route: t.Route, Title: s.resolveRouteTitle(t.Route), Icon: t.Route.IconName(), Pinned: t.Pinned, History: []Route{t.Route}}
		if i == saved.Active {
			front = tab.ID
		}
		tabs = append(tabs, tab)
	}
	if len(tabs) == 0 {
		return
	}
	s.Tabs = append(tabs, since...)
	slices.SortStableFunc(s.Tabs, func(a, b Tab) int { // Pinned ones come first.
		switch {
		case a.Pinned == b.Pinned:
			return 0
		case a.Pinned:
			return -1
		}
		return 1
	})
	if untouched {
		if front == "" { // Its thread is gone. The other tabs are there to pick from.
			s.NewTab(Route{Kind: RouteNew})
			return
		}
		s.ActiveTabID = front
		s.syncRouteContext(s.ActiveTab().Route)
	}
	s.Touch(DomainNav)
}
