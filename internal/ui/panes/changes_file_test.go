package panes

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// An agent names a file by its whole path or from its folder, the hub from the
// top of the repository. What is outside it isn't taken for a file in it.
func TestChangedFileThatAnAgentNames(t *testing.T) {
	for _, tc := range []struct{ folder, top, in, name, want string }{
		{"/r", "/r", "", "web/a.go", "web/a.go"},
		{"/r", "/r", "", "./web//a.go", "web/a.go"},
		{"/r/", "/r", "", "/r/web/a.go", "web/a.go"},
		{"/r", "/r", "", "/tools/a.go", ""},
		{"/r", "/r", "", "/r2/a.go", ""},
		{"/r", "/r", "", "../tools/a.go", ""},
		// in a folder of the repository
		{"/r/web", "/r", "web", "a.go", "web/a.go"},
		{"/r/web", "/r", "web", "/r/web/a.go", "web/a.go"},
		{"/r/web", "/r", "web", "/r/a.go", "a.go"},
		{"/r/web", "/r", "web", "/r/tools/a.go", "tools/a.go"},
		{"/r/web", "/r", "web", "/tools/a.go", ""},
		// by a link
		{"/r/jump", "/r", "web/app", "/r/jump/a.go", "web/app/a.go"},
		{"/r/jump", "/r", "web/app", "/r/web/app/a.go", "web/app/a.go"},
		{"/r/jump", "/r", "web/app", "../a.go", ""},
		{"/link", "/r", "", "/link/web/a.go", "web/a.go"},
		{"/link", "/r", "", "/r/web/a.go", "web/a.go"},
		// an older hub
		{"/r", "", "", "/r/web/a.go", "web/a.go"},
		{"/r", "", "", "/tools/a.go", ""},
		// a thread that the app doesn't have yet
		{"", "/r", "", "/r/a.go", "a.go"},
		{"", "/r", "web", "a.go", "web/a.go"},
		{"", "", "", "/r/a.go", ""},
	} {
		st := state.NewAppState(nil)
		st.UpsertThread(protocol.Thread{ID: "th", WorktreePath: tc.folder})
		ch := NewChanges()
		ch.top, ch.folder = tc.top, tc.in
		for _, p := range []string{"a.go", "web/a.go", "web/web/app/a.go", "web/app/a.go", "tools/a.go"} {
			ch.Files = append(ch.Files, protocol.DiffFile{Path: p})
		}
		f, ok := ch.AgentFile(st, "th", tc.name)
		if ok != (tc.want != "") || ok && f.Path != tc.want || !ok && f.Path != tc.name {
			t.Errorf("%s in %s is %q, %v, not %q", tc.name, tc.folder, f.Path, ok, tc.want)
		}
	}
}

// A renamed file is found by its old path too, unless there is a new file.
func TestChangedFileByItsOldPath(t *testing.T) {
	st, ch := state.NewAppState(nil), NewChanges()
	st.UpsertThread(protocol.Thread{ID: "th", WorktreePath: "/r"})
	ch.Files = []protocol.DiffFile{
		{Path: "copy.go", OldPath: "a.go", Status: "copied"}, {Path: "b.go", OldPath: "a.go", Status: "renamed"},
		{Path: "d.go", OldPath: "c.go", Status: "renamed"}, {Path: "c.go", Status: "added"},
	}
	for name, want := range map[string]string{"/r/a.go": "b.go", "a.go": "b.go", "/r/c.go": "c.go"} {
		if f, ok := ch.AgentFile(st, "th", name); !ok || f.Path != want {
			t.Errorf("%s is %q, %v, not %q", name, f.Path, ok, want)
		}
	}
	if f, ok := ch.File("a.go"); ok {
		t.Errorf("in the list, a.go is %q", f.Path)
	}
}
