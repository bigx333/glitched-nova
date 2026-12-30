package thread_test

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

func TestFooterMenuTellsProjectsOfOneNameApart(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{{ID: "local", Name: "Hub", IsLocal: true}, {ID: "b", Name: "Studio", Enabled: true}}
	st.Projects = []protocol.Project{
		{ID: "one", Name: "swarm", HostID: "local", RootPath: "/home/me/dev/swarm"},
		{ID: "two", Name: "swarm", HostID: "b", RootPath: "/srv/swarm"},
	}
	st.UpsertThread(protocol.Thread{ID: "th", Title: "Chat", Status: protocol.ThreadStatusIdle, WorktreeMode: "scratch"})
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, "th")
	}, 960, 760)
	t.Cleanup(tt.Close)
	if err := tt.Click("Workspace Scratch workspace"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	for _, want := range []string{"Hub · dev/swarm", "Studio · srv/swarm"} {
		if _, ok := tt.Find(want); !ok {
			t.Errorf("the menu doesn't show %q", want)
		}
	}
}
