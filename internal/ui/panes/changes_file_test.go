package panes

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// An agent names a file by its whole path or from its folder, the hub from the
// folder. What is outside the folder isn't taken for a file in it.
func TestChangedPathOfWhatAnAgentNames(t *testing.T) {
	for _, tc := range []struct{ folder, name, want string }{
		{"/r/work", "web/a.go", "web/a.go"},
		{"/r/work", "./web//a.go", "web/a.go"},
		{"/r/work", "/r/work/web/a.go", "web/a.go"},
		{"/r/work/", "/r/work/x/../a.go", "a.go"},
		{"/r/work", "/r/tools/a.go", ""},
		{"/r/work", "/r/work2/a.go", ""},
		{"/r/work", "/r/work/../tools/a.go", ""},
		{"/r/work", "../tools/a.go", ""},
		{"/r/work", "/r/work", ""},
		{"/r/work", ".", ""},
		{"", "/r/work/a.go", ""},
		{"", "a.go", "a.go"},
	} {
		st := state.NewAppState(nil)
		st.UpsertThread(protocol.Thread{ID: "th", WorktreePath: tc.folder})
		if got, ok := ChangedPath(st, "th", tc.name); ok != (tc.want != "") || ok && got != tc.want {
			t.Errorf("%s in %s is %q, %v, not %q", tc.name, tc.folder, got, ok, tc.want)
		}
	}
}
