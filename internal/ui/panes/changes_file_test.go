package panes

import (
	"testing"

	"glitched-nova/internal/protocol"
)

// An agent names a file by its whole path or from its folder, the hub from the
// top of the repository.
func TestChangedFileByTheNameAnAgentUses(t *testing.T) {
	ch := NewChanges()
	for _, p := range []string{"a.go", "web/a.go", "web/src/app/b.go", "src/app/b.go", "web/only.go"} {
		ch.Files = append(ch.Files, protocol.DiffFile{Path: p})
	}
	for _, tc := range []struct{ folder, name, want string }{
		{"/r", "web/a.go", "web/a.go"},
		{"/r", "/r/web/a.go", "web/a.go"},
		{"/r", "/r/a.go", "a.go"},
		{"/r", "./web/a.go", "web/a.go"},
		{"/r/web", "/r/web/only.go", "web/only.go"}, // from inside the repository
		{"/r/web", "./only.go", "web/only.go"},
		{"/r/web", "/r/web/a.go", "a.go"},          // could be either
		{"/r/web", "src/app/b.go", "src/app/b.go"}, // as in Files
		{"/r", "/r/docs/a.go", ""},                 // another file of that name
		{"/r", "/elsewhere/a.go", ""},
		{"/r", "/r2/a.go", ""},
		{"", "/r/a.go", ""},
	} {
		f, ok := ch.File(tc.folder, tc.name)
		if ok != (tc.want != "") || ok && f.Path != tc.want || !ok && f.Path != tc.name {
			t.Errorf("%s from %s is %q, %v, not %q", tc.name, tc.folder, f.Path, ok, tc.want)
		}
	}
}
