package thread_test

import (
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// The diff numbers under the message box come and go with the changes, and
// never show for a Captain.
func TestFooterDiffStat(t *testing.T) {
	for _, kind := range []protocol.ThreadKind{protocol.ThreadKindCaptain, ""} {
		st := state.NewAppState(&mockBackend{})
		st.Sound.SetMuted(true)
		st.Connection = state.ConnConnected
		st.UpsertThread(protocol.Thread{ID: "x", Kind: kind, Title: "Kirk", Status: protocol.ThreadStatusIdle, WorktreePath: "/project", Branch: "main"})
		st.Navigate(state.Route{Kind: state.RouteThread, ID: "x"})
		mgr := panes.NewManager()
		t.Cleanup(mgr.Close)
		tt := ui.NewTester(func() {
			theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
			thread.ThreadWorkspaceView(st, "x", mgr.RendererForThread(st, "x", nil))
		}, 1280, 800)
		t.Cleanup(tt.Close)
		for _, stat := range []protocol.DiffStat{{}, {Additions: 12, Deletions: 3, FilesChanged: 1}, {}} {
			st.UpdateThreadCopies("x", func(th *protocol.Thread) { th.DiffStat = &stat })
			tt.Frame()
			tt.Frame()
			if _, ok := tt.Find("Diff stat +0 -0"); ok {
				t.Errorf("kind %q shows +0 -0", kind)
			}
			_, ok := tt.Find("Diff stat +12 -3")
			if want := kind == "" && stat.Additions > 0; ok != want {
				t.Errorf("kind %q with %+v: shown %v, want %v", kind, stat, ok, want)
			}
		}
	}
}
