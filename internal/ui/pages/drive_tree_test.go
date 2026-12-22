package pages_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// The volume's folders and files show as rows of the file tree, named by
// their base names, and a folder's files show once it is opened. Only tree
// items count: the editor's header prints the open file's path too.
func TestDriveTreeShowsFileRows(t *testing.T) {
	bk := newRecordingBackend()
	st := seedPagesTestStateWithBackend(bk)
	bk.driveEntries["vol-user-1"] = []protocol.DriveEntry{
		{VolumeID: "vol-user-1", Path: "README.md", Size: 12},
		{VolumeID: "vol-user-1", Path: "notes/guide.md", Size: 42},
	}
	pg := newTestPages()
	tt := ui.NewTester(func() { shell.RootView(st, pg.RouteRenderer()) }, 1440, 900)
	st.Navigate(state.Route{Kind: state.RouteDrive})
	tt.Frame()

	row := func(name string) ui.Rect {
		t.Helper()
		var items []string
		for _, a := range tt.AccessAll() {
			if a.Role != ui.RoleTreeItem {
				continue
			}
			items = append(items, a.Name)
			if a.Name == name && a.Bounds.W > 0 && a.Bounds.H > 0 {
				return a.Bounds
			}
		}
		t.Fatalf("file tree has no visible row %q; rows=%q", name, items)
		return ui.Rect{}
	}
	row("README.md")
	folder := row("notes")
	if !tt.HasText("notes") {
		t.Fatalf("the folder's row draws no name; texts=%q", tt.Texts())
	}

	tt.ClickCount(folder.Center(), 2)
	tt.Frame()
	row("guide.md")
}
