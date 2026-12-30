package panes_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A file that no hub has created doesn't show, also not on this computer.
func TestNewFileWithoutAHub(t *testing.T) {
	for _, backend := range []state.Backend{state.BaseBackend{}, nil} {
		st := state.NewAppState(backend)
		st.Threads = []protocol.Thread{{ID: "th", Title: "Local", WorktreePath: t.TempDir()}}
		mgr := panes.NewManager()
		defer mgr.Close()
		tab := state.PaneTab{ID: "tab-files", Kind: state.PaneFiles, Title: "Files", Closable: true}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			mgr.RenderPane(st, "th", tab, "side", true)
		}, 900, 600)
		t.Cleanup(tt.Close)
		tt.Frame()
		for _, label := range []string{"New", "New file path"} {
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
		}
		tt.Type("created.go")
		if err := tt.Click("Create"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "the answer", func() bool { return len(st.Toasts) > 0 || tt.HasText("created.go") })
		tt.Frame()
		if field, ok := tt.AccessNamed("New file path"); !ok || field.Value != "created.go" {
			t.Errorf("%T: the name has to be typed again: %+v", backend, field)
		}
		if err := tt.Click("New"); err != nil { // closes the field
			t.Fatal(err)
		}
		tt.Frame()
		if tt.HasText("created.go") || len(st.Toasts) != 1 || st.Toasts[0].Title != "Create file failed" {
			t.Errorf("%T: toasts %+v, texts=%q", backend, st.Toasts, tt.Texts())
		}
	}
}

// A Drive file that couldn't be read must not open as an empty one, which could
// be saved over it.
func TestDriveFileWithoutAHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-drive", Kind: state.PaneDriveFile, Title: "README.md", ResourceID: "vol", Path: "README.md", Closable: true}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "th", tab, "side", true)
	}, 900, 600)
	t.Cleanup(tt.Close)
	waitUntil(t, tt, "the reason", func() bool { return tt.HasText("Nova isn’t connected to the hub.") })
}

// The same goes for a file on this computer that neither the hub nor the app
// can read.
func TestLocalFileThatNobodyReads(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.Threads = []protocol.Thread{{ID: "th", Title: "Local", WorktreePath: t.TempDir()}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-file", Kind: state.PaneFile, Title: "gone.go", Path: "gone.go", Closable: true}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "th", tab, "side", true)
	}, 900, 600)
	t.Cleanup(tt.Close)
	waitUntil(t, tt, "the reason", func() bool { return tt.HasText("Nova isn’t connected to the hub.") })
}
