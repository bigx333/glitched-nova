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
	gets   int
	during func()
}

func (h *chatRefreshHub) GetThread(context.Context, string) (protocol.Thread, error) {
	h.gets++
	answer := h.answer
	if h.during != nil {
		h.during()
	}
	return answer, nil
}

func TestOpenThreadRefreshCoalescesLists(t *testing.T) {
	h := &chatRefreshHub{answer: protocol.Thread{ID: "t", Title: "first"}}
	st := NewAppState(h)
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	h.during = func() {
		h.during = nil
		h.answer.Title = "second" // The times can be equal.
		for range 10 {
			st.ShowThreads(nil)
			st.ShowSubagents(nil)
			st.RefreshOpenThreads()
		}
		if h.gets != 1 {
			t.Errorf("%d reads before the first one finished", h.gets)
		}
		h.during = func() {
			// On a busy hub another list may arrive during every read.
			// The first answer must already show while the next is pending.
			if th, ok := st.KnownThread("t"); !ok || th.Title != "first" {
				t.Fatalf("unrelated lists starved the chat: %+v", th)
			}
		}
	}
	st.RefreshOpenThreads()
	if th, ok := st.KnownThread("t"); !ok || th.Title != "second" || h.gets != 2 {
		t.Fatalf("got %+v after %d reads, want the second answer after one retry", th, h.gets)
	}
}

func TestOpenThreadRefreshListedThenOmitted(t *testing.T) {
	h := &chatRefreshHub{answer: protocol.Thread{ID: "t", Title: "old"}}
	st := NewAppState(h)
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	h.during = func() {
		st.ShowThreads([]protocol.Thread{{ID: "t", Title: "listed"}})
		st.ShowThreads(nil)
		h.answer.Title = "current"
		h.during = func() {
			if th, ok := st.KnownThread("t"); !ok || th.Title != "listed" {
				t.Fatalf("the old answer undid the newer list: %+v", th)
			}
		}
	}
	st.RefreshOpenThreads()
	if th, ok := st.KnownThread("t"); !ok || th.Title != "current" || h.gets != 2 {
		t.Fatalf("got %+v after %d reads", th, h.gets)
	}
}

func TestOpenThreadRefreshDuringAccessChange(t *testing.T) {
	h := &chatRefreshHub{answer: protocol.Thread{ID: "t", PermissionMode: protocol.PermissionFullAccess}}
	st := NewAppState(h)
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	st.NoteArchived(h.answer)
	h.during = func() {
		h.answer.PermissionMode = protocol.PermissionSupervised
		st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.PermissionMode = h.answer.PermissionMode })
		h.during = func() {
			if th, ok := st.KnownThread("t"); !ok || th.PermissionMode != protocol.PermissionSupervised {
				t.Fatalf("the old answer undid the access change: %+v", th)
			}
		}
	}
	st.RefreshOpenThreads()
	if th, ok := st.KnownThread("t"); !ok || th.PermissionMode != protocol.PermissionSupervised || h.gets != 2 {
		t.Fatalf("got %+v after %d reads", th, h.gets)
	}
}

func TestOpenThreadRefreshAfterRunEnd(t *testing.T) {
	h := &chatRefreshHub{answer: protocol.Thread{ID: "t", ActiveRunID: "r", Status: protocol.ThreadStatusWorking}}
	st := NewAppState(h)
	st.NewTab(Route{Kind: RouteThread, ID: "t"})
	st.ShowThreads([]protocol.Thread{h.answer})
	st.ShowThreads(nil)
	h.during = func() {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRunEnd, ThreadID: "t", RunID: "r",
		}})
		h.answer = protocol.Thread{ID: "t", Status: protocol.ThreadStatusIdle, Title: "done"}
		h.during = func() {
			if th, ok := st.KnownThread("t"); !ok || th.ActiveRunID != "" || th.Status != protocol.ThreadStatusIdle {
				t.Fatalf("the first answer undid the run end: %+v", th)
			}
			h.during = nil
			st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
				Kind: protocol.DeltaRunEnd, ThreadID: "other",
			}})
		}
	}
	st.RefreshOpenThreads()
	if th, ok := st.KnownThread("t"); !ok || th.Title != "done" || th.ActiveRunID != "" || h.gets != 2 {
		t.Fatalf("got %+v after %d reads, want the finished run after one retry", th, h.gets)
	}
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

	old := read("before the list")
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
