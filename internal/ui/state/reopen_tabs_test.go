package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func tabRoutes(s *AppState) (ids []string, front string) {
	for _, tab := range s.Tabs {
		name := string(tab.Route.Kind)
		if tab.Route.ID != "" {
			name = tab.Route.ID
		}
		ids = append(ids, name)
		if tab.ID == s.ActiveTabID {
			front = name
		}
	}
	return ids, front
}

func hubState(threads ...string) *AppState {
	s := NewAppState(nil)
	s.ActiveHub = HubProfileView{ID: "hub"}
	var list []protocol.Thread
	for _, id := range threads {
		list = append(list, protocol.Thread{ID: id, Title: "T " + id})
	}
	s.ShowThreads(list)
	return s
}

func TestTabsReopen(t *testing.T) {
	thread := func(id string) Route { return Route{Kind: RouteThread, ID: id} }
	was := hubState("a", "b", "c")
	was.Navigate(thread("a"))
	was.NewTab(thread("b"))
	was.NewTab(thread("c"))
	was.NewTab(Route{Kind: RouteIssues})
	was.NewTab(thread("pending-1"))
	was.TogglePinTab(was.Tabs[2].ID)
	was.SelectTab(was.Tabs[slices.IndexFunc(was.Tabs, func(tab Tab) bool { return tab.Route.ID == "b" })].ID)
	saved, ok := was.OpenTabs()
	if !ok || len(saved.Tabs) != 4 {
		t.Fatalf("saved %+v, %v", saved, ok)
	}

	for _, tc := range []struct {
		name    string
		threads []string
		since   func(*AppState)
		want    []string
		front   string
	}{
		{"as it was", []string{"a", "b", "c"}, nil, []string{"c", "a", "b", "issues"}, "b"},
		{"thread in front is gone", []string{"a", "c"}, nil, []string{"c", "a", "issues", "new"}, "new"},
		{"all threads are gone", nil, nil, []string{"issues", "new"}, "new"},
		{"a link was opened", []string{"a", "b", "c", "d"}, func(s *AppState) { s.Navigate(thread("d")) }, []string{"c", "a", "b", "issues", "d"}, "d"},
		{"the same thread was opened", []string{"a", "b", "c"}, func(s *AppState) { s.Navigate(thread("a")) }, []string{"c", "b", "issues", "a"}, "a"},
		{"something was typed", []string{"a", "b", "c"}, (*AppState).StayHere, []string{"c", "a", "b", "issues", "new"}, "new"},
		{"another hub", []string{"a", "b", "c"}, func(s *AppState) { s.ActiveHub.ID = "other" }, []string{"new"}, "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := hubState()
			s.ReopenTabs(saved)
			if _, ok := s.OpenTabs(); ok {
				t.Fatal("the saved tabs would be overwritten before they are open")
			}
			if tc.since != nil {
				tc.since(s)
			}
			s.ShowThreads(hubState(tc.threads...).Threads)
			s.ShowReopened()
			if got, front := tabRoutes(s); !slices.Equal(got, tc.want) || front != tc.front {
				t.Fatalf("tabs %v with %s in front, want %v with %s", got, front, tc.want, tc.front)
			}
			if _, ok := s.OpenTabs(); !ok {
				t.Fatal("tabs aren't kept any more")
			}
			n := len(s.Tabs)
			if s.ShowReopened(); len(s.Tabs) != n {
				t.Fatal("they opened twice")
			}
		})
	}
}
