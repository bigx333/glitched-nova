package state_test

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestNoticeTitle(t *testing.T) {
	st := state.NewAppState(nil)
	st.Projects = []protocol.Project{{ID: "p1", Name: "website"}, {ID: "p2", Name: "app"}}
	st.Threads = []protocol.Thread{
		{ID: "a", Title: "Deploy", ProjectID: "p1"}, {ID: "b", Title: "deploy ", ProjectID: "p2"},
		{ID: "c", Title: "Docs", ProjectID: "p1"}, {ID: "d", Title: "Docs", ProjectID: "p2", Archived: true},
		{ID: "e", Title: "Logo", ProjectID: "p1"}, {ID: "f", Title: "Logo", ProjectID: "p1"},
		{ID: "g", Title: "Tests"}, {ID: "h", Title: "Tests", ProjectID: "p2"}, {ID: "i"},
	}
	for id, want := range map[string]string{
		"a": "Deploy · website", "b": "deploy · app", "c": "Docs", "e": "Logo", // The project wouldn't tell those apart.
		"g": "Tests", "h": "Tests · app", "i": "",
	} {
		th, _ := st.FindThread(id)
		if got := st.NoticeTitle(*th); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
}
