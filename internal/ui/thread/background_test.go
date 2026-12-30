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

// A chat whose agent waits for its background work says so, sends as an idle
// one does and offers to stop.
func TestBackgroundInChat(t *testing.T) {
	b := &mockBackend{}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.UpsertThread(protocol.Thread{ID: "chat", Title: "Build", Status: protocol.ThreadStatusBackground, WorktreePath: "/project", Branch: "main"})
	st.ActiveMessages["chat"] = []protocol.Message{{ID: "m1", ThreadID: "chat", Role: protocol.RoleUser, Status: "complete", Text: "Run the suite"}}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "chat"})
	mgr := panes.NewManager()
	defer mgr.Close()
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, style.Color{})
		thread.ThreadWorkspaceView(st, "chat", mgr.RendererForThread(st, "chat", nil))
	}, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	if !tt.HasText("Waiting for background work") || tt.HasText("Thinking…") {
		t.Fatalf("the chat doesn't say what it waits for: %q", tt.Texts())
	}
	if _, ok := tt.AccessNamed("Send"); !ok {
		t.Error("the composer has no Send")
	}
	if err := tt.Click("Stop waiting and end helper agents"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if tt.HasText("Waiting for background work") {
		t.Error("the chat still waits after Stop")
	}
}
