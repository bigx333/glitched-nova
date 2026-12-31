package threads

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

var errNo = errors.New("the hub said no")

// Threads that the hub refuses to change stay as they were, and are counted
// (23).
func TestThreadsTheHubRefusesStay(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}}
	var said []string
	bulk{
		change: func(th *protocol.Thread) { th.Archived = true },
		undo: func(cur *protocol.Thread, tried, was protocol.Thread) {
			state.Back(&cur.Archived, tried.Archived, was.Archived)
		},
		call: func(_ context.Context, _ state.Backend, id string) error {
			if id == "b" {
				return errNo
			}
			return nil
		},
		done:   func(ids []string) { said = ids },
		failed: "Not archived",
	}.run(st, []string{"a", "b"})
	if !st.Threads[0].Archived || st.Threads[1].Archived || !slices.Equal(said, []string{"a"}) {
		t.Fatalf("threads %+v, said %v", st.Threads, said)
	}
	if got := st.Toasts[len(st.Toasts)-1].Title; got != "Not archived: 1 of 2 threads" {
		t.Fatalf("toast %q", got)
	}
}

type lossHub struct {
	state.BaseBackend
	losses map[string]protocol.WorkLoss
	gone   []string
	looks  bool // answers the preview, as a hub of today does
}

func (h *lossHub) Call(_ context.Context, method string, params, result any) error {
	if method != protocol.MethodThreadDeletePreview || !h.looks {
		return errNo
	}
	for _, id := range params.(protocol.ThreadDeletePreviewParams).IDs {
		if l, ok := h.losses[id]; ok {
			res := result.(*protocol.ThreadDeletePreviewResult)
			res.Losses = append(res.Losses, l)
		}
	}
	return nil
}

func (h *lossHub) DeleteThread(_ context.Context, p protocol.ThreadDeleteParams) error {
	if l, ok := h.losses[p.ID]; ok && !slices.Contains(p.Agreed, l.ID) {
		return protocol.NewWorkLossNeedsConfirm(l)
	}
	h.gone = append(h.gone, p.ID)
	return nil
}

// Of several threads, those without work of their own go at once, and one
// question names what goes with the others.
func TestDeletingThreadsAsksOnceAboutTheirWork(t *testing.T) {
	hub := &lossHub{losses: map[string]protocol.WorkLoss{
		"b": {ID: "1", Path: "/w/b", Changed: []string{"b.go"}, ChangedCount: 1},
		"c": {ID: "2", Path: "/w/c", Changed: []string{"c.go"}, ChangedCount: 1},
	}}
	st := state.NewAppState(hub)
	st.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	ConfirmDelete(st, []string{"a", "b", "c"}, func() {})
	first := st.Modal
	st.Modal = nil
	first.OnConfirm()
	if len(hub.gone) != 1 || len(st.Threads) != 2 || st.Modal == nil || !strings.Contains(st.Modal.Body, "b.go") || !strings.Contains(st.Modal.Body, "c.go") {
		t.Fatalf("deleted %q, asks %+v", hub.gone, st.Modal)
	}
	st.Modal.OnConfirm()
	if len(hub.gone) != 3 || len(st.Threads) != 0 {
		t.Errorf("deleted %q", hub.gone)
	}
}

// The first question already has all of it, and nothing goes before the yes.
func TestDeletingThreadsAsksOnceAboutAllOfThem(t *testing.T) {
	hub := &lossHub{looks: true, losses: map[string]protocol.WorkLoss{"b": {ID: "1", Path: "/w/b", Changed: []string{"b.go"}, ChangedCount: 1}}}
	st := state.NewAppState(hub)
	st.Threads = []protocol.Thread{{ID: "a"}, {ID: "b"}}
	ConfirmDelete(st, []string{"a", "b"}, func() {})
	asked := st.Modal
	if asked == nil || !strings.Contains(asked.Title, "Delete 2 thread(s)?") || !strings.Contains(asked.Body, "b.go") || len(hub.gone) != 0 {
		t.Fatalf("deleted %q, asks %+v", hub.gone, asked)
	}
	st.Modal = nil
	asked.OnConfirm()
	if len(hub.gone) != 2 || st.Modal != nil {
		t.Errorf("deleted %q, asks %+v", hub.gone, st.Modal)
	}
}
