package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// SavedTabs is what the window had open, for the next start of the app.
type SavedTabs struct {
	Hub    string     `json:"hub"`
	Tabs   []SavedTab `json:"tabs"`
	Active int        `json:"active"` // Into Tabs.
}

// SavedTab is one of the SavedTabs. Its Back and Forward aren't kept.
type SavedTab struct {
	Route  Route  `json:"route"`
	Title  string `json:"title"` // Until the hub's threads are known.
	Pinned bool   `json:"pinned,omitempty"`
}

// maxSavedTabs bounds what a start brings back.
const maxSavedTabs = 40

// OpenTabs returns the tabs to keep for the next start.
func (s *AppState) OpenTabs() SavedTabs {
	saved := SavedTabs{Hub: s.ActiveHub.ID}
	for _, tab := range s.Tabs {
		active := tab.ID == s.ActiveTabID
		r := tab.Route
		if r.Kind == RouteNew { // What it was opened with was for once.
			r = Route{Kind: RouteNew}
		}
		if r.Kind == RouteThread && IsPendingLaunchID(r.ID) || len(saved.Tabs) >= maxSavedTabs && !active {
			continue
		}
		if active {
			saved.Active = len(saved.Tabs)
		}
		saved.Tabs = append(saved.Tabs, SavedTab{Route: r, Title: tab.Title, Pinned: tab.Pinned})
	}
	return saved
}

// ReopenTabs opens the tabs of the last start, if they are of the hub that the
// app starts with. It is for before the first frame, when no thread needs to be
// known yet: see ReopenedUnlisted.
func (s *AppState) ReopenTabs(saved SavedTabs) {
	if len(saved.Tabs) == 0 || saved.Hub != s.ActiveHub.ID {
		return
	}
	s.Tabs, s.reopened = nil, nil
	for i, t := range saved.Tabs {
		tab := Tab{ID: s.nextID("tab"), Route: t.Route, Title: t.Title, Icon: t.Route.IconName(), Pinned: t.Pinned, History: []Route{t.Route}}
		s.Tabs = append(s.Tabs, tab)
		if i == 0 || i == saved.Active {
			s.ActiveTabID = tab.ID
		}
		if t.Route.Kind == RouteThread {
			s.reopened = append(s.reopened, t.Route.ID)
		}
	}
	s.syncRouteContext(s.ActiveTab().Route)
	s.Touch(DomainNav)
}

// ReopenedUnlisted returns the threads of reopened tabs that the hub's lists
// don't have. That doesn't mean that they are gone, as lists leave out archived
// threads and are cut: the hub has to be asked (ReopenedIs,
// ReopenedNoAnswer, or RemoveThread).
func (s *AppState) ReopenedUnlisted() []string {
	var ids []string
	for _, id := range s.reopened {
		if _, ok := s.KnownThread(id); !ok {
			ids = append(ids, id)
		}
	}
	s.reopened = ids
	return ids
}

// AwaitsReopened reports whether the thread is of a reopened tab and nothing is
// known about it yet, before StopAwaitingReopened.
func (s *AppState) AwaitsReopened(id string) bool {
	if s.reopenedLate || !slices.Contains(s.reopened, id) {
		return false
	}
	_, known := s.KnownThread(id)
	return !known
}

// StopAwaitingReopened is for a hub that takes long or is away: the chats then show
// the messages that this computer keeps. The hub is still asked once it answers.
func (s *AppState) StopAwaitingReopened() {
	if len(s.reopened) > 0 {
		s.reopenedLate = true
		s.Touch(DomainThreads)
	}
}

// ReopenedNoAnswer is for one of the ReopenedUnlisted that the hub couldn't tell
// about, as its machine is away. Its chat says so itself.
func (s *AppState) ReopenedNoAnswer(id string) {
	s.reopened = slices.DeleteFunc(s.reopened, func(r string) bool { return r == id })
	s.Touch(DomainThreads)
}

// ReopenedIs records what the hub said about one of the ReopenedUnlisted.
func (s *AppState) ReopenedIs(th protocol.Thread) {
	s.noteRead(th)
	for i := range s.Tabs {
		if t := &s.Tabs[i]; t.Route.Kind == RouteThread && t.Route.ID == th.ID && th.Title != "" {
			t.Title = th.Title
		}
	}
	s.Touch(DomainThreads, DomainNav)
}
