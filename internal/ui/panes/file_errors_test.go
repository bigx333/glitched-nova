package panes_test

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A path that the hub protects is explained, without its internal error. Other
// errors stay as they are.
func TestFilePanesExplainProtectedPaths(t *testing.T) {
	const plain = "Nova can’t open this location."
	for name, tc := range map[string]struct {
		err  error
		want string
		raw  string
	}{
		"protected": {protocol.NewRPCError(protocol.ErrCodeForbidden, "workspace fs: access to forbidden internal path is denied", false), plain, "workspace fs"},
		"escape":    {protocol.NewRPCError(protocol.ErrCodeFSError, "workspace fs: path escapes workspace root", false), plain, "workspace fs"},
		"other":     {protocol.NewRPCError(protocol.ErrCodeInternal, "disk failure", false), "disk failure", plain},
	} {
		for _, tab := range []state.PaneTab{
			{ID: "files", Kind: state.PaneFiles, Title: "Files"},
			{ID: "file", Kind: state.PaneFile, Title: "a.txt", Path: "a.txt"},
		} {
			t.Run(name+"/"+tab.ID, func(t *testing.T) {
				st := state.NewAppState(&mockPaneBackend{listErr: tc.err, readErr: tc.err})
				st.Threads = []protocol.Thread{{ID: "th", WorktreePath: "/data/secrets"}}
				mgr := panes.NewManager()
				t.Cleanup(mgr.Close)
				tt := ui.NewTester(func() {
					theme.ApplyTheme(false, style.Color{})
					mgr.RenderPane(st, "th", tab, "side", true)
				}, 700, 600)
				t.Cleanup(tt.Close)
				waitUntil(t, tt, "the error", func() bool { return tt.HasText(tc.want) })
				if tt.HasText(tc.raw) {
					t.Fatalf("shows %q: %q", tc.raw, tt.Texts())
				}
			})
		}
	}
}
