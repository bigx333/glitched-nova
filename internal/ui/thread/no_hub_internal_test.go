package thread

import (
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func TestDeleteAndStopWithoutAHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	th := protocol.Thread{ID: "th", Title: "Deploy", Status: protocol.ThreadStatusError}
	st.UpsertThread(th)
	st.SaveUnsentMessage("th", state.UnsentMessage{CommandID: "c", Text: "Not sent yet"})
	deleteThread(st, &th, "th", protocol.ThreadDeleteParams{})
	if _, there := st.FindThread("th"); !there || len(st.Unsent("th")) != 1 || len(st.Toasts) != 1 || st.Toasts[0].Title != "Delete failed" {
		t.Fatalf("deleted: threads %+v, unsent %+v, toasts %+v", st.Threads, st.Unsent("th"), st.Toasts)
	}

	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ChatView(st, "th")
	}, 900, 700)
	t.Cleanup(tt.Close)
	for _, run := range []string{"run", ""} { // "" until the hub has named it
		st.Toasts = nil
		th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, run
		st.UpsertThread(th)
		st.Touch(state.DomainThreads)
		tt.Frame()
		if err := tt.Click("Stop"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if cur, _ := st.FindThread("th"); cur.Status != protocol.ThreadStatusWorking || cur.ActiveRunID != run || len(st.Toasts) != 1 {
			t.Errorf("run %q: stopped: %+v, toasts %+v", run, cur, st.Toasts)
		}
	}
}
