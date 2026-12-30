package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

// The search finds subagents by title at any depth, and with them their thread.
func TestSubagentSearch(t *testing.T) {
	st := NewAppState(nil)
	st.Threads = []protocol.Thread{{ID: "t", Title: "Login"}, {ID: "other", Title: "Other"}}
	st.Captains = []protocol.Thread{{ID: "cap", Kind: protocol.ThreadKindCaptain, Title: "Kirk"}}
	sub := func(id, parent, title string, archived bool) protocol.Thread {
		return protocol.Thread{ID: id, Kind: protocol.ThreadKindSubagent, ParentThreadID: parent, Title: title, Branch: "topic", Archived: archived}
	}
	st.Subagents = []protocol.Thread{
		sub("a", "t", "Review the parser", false), sub("a.a", "a", "Parser fuzzing", false),
		sub("gone", "t", "Old parser", true), sub("c", "cap", "Captain's parser", false),
	}
	for query, want := range map[string][]string{
		"PARSER": {"a", "a.a"}, "parser review": {"a"}, " fuzz ": {"a.a"}, "topic": nil, "prsr": nil, "": nil, "  ": nil,
	} {
		find := st.SubagentSearch(query, "")
		var got []string
		for _, s := range find(st.Threads[0]) {
			got = append(got, s.ID)
		}
		if !slices.Equal(got, want) || len(find(st.Threads[1])) != 0 || len(find(st.Captains[0])) != 0 {
			t.Errorf("%q finds %q, want %q; with others %v, %v", query, got, want, find(st.Threads[1]), find(st.Captains[0]))
		}
	}
	st.Subagents[1].Status = protocol.ThreadStatusWorking
	for _, query := range []string{"", "parser"} {
		if got := st.SubagentSearch(query, "working")(st.Threads[0]); len(got) != 1 || got[0].ID != "a.a" {
			t.Errorf("working ones with %q: %+v", query, got)
		}
	}
	st.Sidebar.ThreadFilter = "fuzzing"
	if got := st.SidebarThreads(); len(got) != 1 || got[0].ID != "t" {
		t.Errorf("the sidebar shows %+v", got)
	}
}
