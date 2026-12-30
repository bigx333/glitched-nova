package panes

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// An agent names a file by its whole path or from its folder, the hub from the
// top of the repository. What is outside it isn't taken for a file in it.
func TestChangedPathOfWhatAnAgentNames(t *testing.T) {
	for _, tc := range []struct{ folder, in, name, want string }{
		{"/r", "", "web/a.go", "web/a.go"},
		{"/r", "", "./web//a.go", "web/a.go"},
		{"/r", "", "/r/web/a.go", "web/a.go"},
		{"/r/", "", "/r/x/../a.go", "a.go"},
		{"/r", "", "/tools/a.go", "../tools/a.go"},
		{"/r", "", "/r2/a.go", "../r2/a.go"},
		{"/r", "", "../tools/a.go", "../tools/a.go"},
		// in a folder of the repository
		{"/r/web", "web", "a.go", "web/a.go"},
		{"/r/web", "web", "/r/web/a.go", "web/a.go"},
		{"/r/web", "web", "/r/a.go", "a.go"},
		{"/r/web", "web", "/r/tools/a.go", "tools/a.go"},
		{"/r/web", "web", "/tools/a.go", "../tools/a.go"},
		{"/r/a/b", "a/b", "../../c.go", "c.go"},
		// under another name of the folder, which the hub doesn't have to know
		{"/link/web", "web", "/link/web/a.go", "web/a.go"},
		{"", "", "a.go", "a.go"},
		{"", "", "/r/a.go", ""},
	} {
		st := state.NewAppState(nil)
		st.UpsertThread(protocol.Thread{ID: "th", WorktreePath: tc.folder})
		ch := NewChanges()
		ch.folder = tc.in
		name, ok := ChangedPath(st, "th", tc.name)
		if ok != (tc.want != "") || ok && ch.Path(name) != tc.want {
			t.Errorf("%s in %s is %q, %v, not %q", tc.name, tc.folder, ch.Path(name), ok, tc.want)
		}
	}
	if got := (&Changes{folder: "web"}).Path("a.go"); got != "a.go" {
		t.Errorf("the hub's a.go became %q", got)
	}
}
