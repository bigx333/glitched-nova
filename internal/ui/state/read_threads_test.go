package state

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

type chatRefreshHub struct {
	BaseBackend
	answer protocol.Thread
}

func (h *chatRefreshHub) GetThread(context.Context, string) (protocol.Thread, error) {
	return h.answer, nil
}

func TestLateOpenThreadRefresh(t *testing.T) {
	h := &chatRefreshHub{}
	st := NewAppState(h)
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	answers := make(chan func(), 1)
	st.asyncDispatch = func(apply func()) { answers <- apply }
	read := func(title string) func() {
		t.Helper()
		h.answer = protocol.Thread{ID: "t", Title: title}
		st.ShowThreads(nil)
		st.RefreshOpenThreads()
		select {
		case apply := <-answers:
			return apply
		case <-time.After(3 * time.Second):
			t.Fatal("no individual read")
			return nil
		}
	}
	want := func(title string) {
		t.Helper()
		if th, ok := st.KnownThread("t"); ok != (title != "") || ok && th.Title != title {
			t.Fatalf("thread %+v, want title %q", th, title)
		}
	}

	old := read("first")
	read("second")() // The times can be equal.
	old()
	want("second")

	old = read("before the list")
	st.ShowThreads([]protocol.Thread{{ID: "t", Title: "listed"}})
	old()
	want("listed")

	st.ResetForHubSwitch()
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	st.UpsertThread(protocol.Thread{ID: "t", Title: "newer", UpdatedAt: time.Now()})
	read("dated earlier")()
	want("newer")

	old = read("before deletion")
	st.RemoveThread("t")
	old()
	want("")

	st.ResetForHubSwitch()
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	old = read("previous hub")
	st.SetActiveHub(HubProfileView{ID: "next"})
	old()
	want("")
}
