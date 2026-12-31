package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func tabNames(s *AppState) (names []string, front string) {
	for _, tab := range s.Tabs {
		names = append(names, tab.Title)
		if tab.ID == s.ActiveTabID {
			front = tab.Title
		}
	}
	return names, front
}

func TestTabsReopen(t *testing.T) {
	thread := func(id string) Route { return Route{Kind: RouteThread, ID: id} }
	was := NewAppState(nil)
	was.ActiveHub = HubProfileView{ID: "hub"}
	was.ShowThreads([]protocol.Thread{{ID: "a", Title: "A"}, {ID: "b", Title: "B"}, {ID: "c", Title: "C"}})
	was.Navigate(thread("a"))
	was.NewTab(thread("b"))
	was.NewTab(thread("c"))
	was.NewTab(Route{Kind: RouteIssues})
	was.NewTab(thread("pending-1"))
	was.TogglePinTab(was.Tabs[2].ID)
	was.SelectTab(was.Tabs[slices.IndexFunc(was.Tabs, func(tab Tab) bool { return tab.Route.ID == "b" })].ID)
	saved := was.OpenTabs()

	s := NewAppState(nil)
	s.ActiveHub = HubProfileView{ID: "other"}
	s.ReopenTabs(saved)
	if got, _ := tabNames(s); !slices.Equal(got, []string{"New thread"}) {
		t.Fatalf("tabs of another hub opened: %v", got)
	}

	s.ActiveHub.ID = "hub"
	s.ReopenTabs(saved)
	want := []string{"C", "A", "B", "Issues"}
	if got, front := tabNames(s); !slices.Equal(got, want) || front != "B" || !s.Tabs[0].Pinned || s.LastThreadID != "b" {
		t.Fatalf("tabs %v with %s in front, last thread %s", got, front, s.LastThreadID)
	}
	if again := s.OpenTabs(); !slices.Equal(again.Tabs, saved.Tabs) || again.Active != saved.Active {
		t.Fatalf("saved %+v, then %+v", saved, again)
	}

	// The hub lists A, says that C is archived, and that B is gone.
	s.ShowThreads([]protocol.Thread{{ID: "a", Title: "A"}})
	if got := s.ReopenedUnlisted(); !slices.Equal(got, []string{"c", "b"}) {
		t.Fatalf("to ask about: %v", got)
	}
	if got, _ := tabNames(s); !slices.Equal(got, want) {
		t.Fatalf("a list alone closed tabs: %v", got)
	}
	if s.AwaitsReopened("a") || !s.AwaitsReopened("b") || !s.AwaitsReopened("c") || s.AwaitsReopened("d") {
		t.Fatal("wrong threads awaited")
	}
	s.StopAwaitingReopened() // The hub is slow.
	if s.AwaitsReopened("b") || !slices.Equal(s.ReopenedUnlisted(), []string{"c", "b"}) {
		t.Fatal("the pages still wait, or the hub isn't asked any more")
	}
	s.ReopenedIs(protocol.Thread{ID: "c", Title: "C renamed", Archived: true})
	s.RemoveThread("b")
	if got, front := tabNames(s); !slices.Equal(got, []string{"C renamed", "A", "New thread", "Issues"}) || front != "New thread" {
		t.Fatalf("tabs %v with %s in front", got, front)
	}
	if got := s.ReopenedUnlisted(); slices.Contains(got, "c") || slices.Contains(got, "a") || s.AwaitsReopened("c") {
		t.Fatalf("asks again about %v", got)
	}
}
