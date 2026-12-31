package shell_test

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
)

// What is called just that comes first, then what starts with it.
func TestPaletteOrdersByName(t *testing.T) {
	st := seedTestState()
	for _, title := range []string{"Fix the add project dialog", "Settings", "Settings of the phone", "Export settings"} {
		st.Threads = append(st.Threads, protocol.Thread{ID: "t-" + title, Title: title, Status: protocol.ThreadStatusIdle})
	}
	items := func(query string) (titles []string) {
		for _, it := range shell.PaletteItems(st, query, func(shell.PaletteItem) bool { return true }) {
			titles = append(titles, it.Title)
		}
		return titles
	}
	if got := items("add project"); len(got) < 2 || got[0] != "Add Project" {
		t.Errorf("\"add project\" lists %q", got)
	}
	got := items("settings")
	at := map[string]int{}
	for i, title := range got {
		at[title] = i
	}
	if len(got) < 4 || got[0] != "Settings" || at["Settings of the phone"] > at["Export settings"] {
		t.Errorf("\"settings\" lists %q", got)
	}

	// A subagent whose thread is under "Needs you" doesn't take another up.
	st.Threads = append(st.Threads,
		protocol.Thread{ID: "old", Title: "Old settings audit", Status: protocol.ThreadStatusIdle},
		protocol.Thread{ID: "asks", Title: "Settings audit plan", Status: protocol.ThreadStatusWaiting, NeedsAttention: true})
	st.Subagents = append(st.Subagents,
		protocol.Thread{ID: "s", Kind: protocol.ThreadKindSubagent, ParentThreadID: "asks", Title: "Settings audit", Status: protocol.ThreadStatusWorking})
	st.ActiveRequests["asks"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "asks", Status: protocol.RequestStatusPending}}
	got = items("settings audit")
	if len(got) == 0 || got[0] != "Settings audit" {
		t.Errorf("\"settings audit\" lists %q", got)
	}
}
