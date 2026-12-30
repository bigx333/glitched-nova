package shell

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// A subagent that the search finds shows below its thread, which shows too.
func TestPaletteFindsSubagents(t *testing.T) {
	st := state.NewAppState(nil)
	st.Projects = []protocol.Project{{ID: "p", Name: "web"}}
	st.Threads = []protocol.Thread{
		{ID: "t", Title: "Login", ProjectID: "p", Status: protocol.ThreadStatusIdle},
		{ID: "ask", Title: "Parser choice", Status: protocol.ThreadStatusWaiting, NeedsAttention: true},
		{ID: "none", Title: "Zzz", Status: protocol.ThreadStatusIdle},
		{ID: "gone", Title: "Gone", Archived: true},
	}
	for id, parent := range map[string]string{"a": "t", "b": "ask", "c": "gone"} {
		st.Subagents = append(st.Subagents, protocol.Thread{ID: id, Kind: protocol.ThreadKindSubagent, ParentThreadID: parent, Title: "Review the parser", Status: protocol.ThreadStatusWorking})
	}
	// One that waits for the user is under "Needs you" already.
	st.Subagents = append(st.Subagents, protocol.Thread{ID: "waits", Kind: protocol.ThreadKindSubagent, ParentThreadID: "none", Title: "Run the linter", Status: protocol.ThreadStatusWaiting})
	st.ActiveRequests["waits"] = []protocol.RuntimeRequest{{ID: "r", ThreadID: "waits", Status: protocol.RequestStatusPending}}
	for query, want := range map[string][]string{
		"review parser":                     {"thr-t", "sub-a", "thr-ask", "sub-b"},
		"parser":                            {"needs-you-ask", "thr-t", "sub-a", "sub-b"},
		"kind:thread":                       {"needs-you-ask", "needs-you-waits", "thr-t", "thr-none"},
		"parser kind:pr":                    nil,
		"parser project:web kind:thread":    {"thr-t", "sub-a"},
		"review status:working kind:thread": {"thr-t", "sub-a", "thr-ask", "sub-b"},
		"linter":                            {"needs-you-waits"},
		"status:working kind:thread":        {"thr-t", "sub-a", "thr-ask", "sub-b"},
		"project:web kind:thread":           {"thr-t"},
		"review status:idle kind:thread":    nil,
	} {
		var got []string
		for _, it := range buildPaletteItemsForQuery(st, query) {
			if it.Category != "Threads" && it.Category != "Needs you" {
				continue
			}
			got = append(got, it.ID)
			if it.ID == "sub-a" && (it.Subtitle != "Subagent of Login" || it.Route != (state.Route{Kind: state.RouteThread, ID: "a"})) {
				t.Errorf("%q: %+v", query, it)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q finds %q, want %q", query, got, want)
		}
	}
}
