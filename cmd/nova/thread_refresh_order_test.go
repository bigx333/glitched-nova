//go:build !android && !ios

package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// What a change of threads does around each list, and in which order: the tray
// is counted when the list is there, with tab titles and open requests on it.
func TestThreadRefreshKeepsItsOrder(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	srv, backend, st := startRosterHub(ctx, t)
	create := func(p protocol.ThreadCreateParams) string {
		th, err := srv.Store().CreateThread(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	one := create(protocol.ThreadCreateParams{Title: "new title"})
	captain := create(protocol.ThreadCreateParams{Title: "Captain", Kind: protocol.ThreadKindCaptain})
	sub := create(protocol.ThreadCreateParams{Title: "sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: one})

	type seen struct {
		threads, subagents, captains, unrecorded bool
		title                                    string
		flagged                                  bool
		seq                                      uint64
	}
	var trays []seen
	has := func(list []protocol.Thread, id string) bool {
		return slices.ContainsFunc(list, func(th protocol.Thread) bool { return th.ID == id })
	}
	before := st.ThreadsSeq
	onUI(func() {
		st.Tabs = []state.Tab{{Route: state.Route{Kind: state.RouteThread, ID: one}, Title: "old title"}}
		st.UnrecordedCaptains = []string{"old"}
		st.ActiveRequests[one] = []protocol.RuntimeRequest{{ID: "q", ThreadID: one, Status: protocol.RequestStatusPending}}
	})
	backend.SetTraySyncFunc(func() {
		th, _ := st.FindThread(one)
		trays = append(trays, seen{
			has(st.Threads, one), has(st.Subagents, sub), has(st.Captains, captain), len(st.UnrecordedCaptains) == 0,
			st.Tabs[0].Title, th != nil && th.NeedsAttention, st.ThreadsSeq - before,
		})
	})
	if err := (&cdcRefresher{ctx: ctx, backend: backend, state: st}).refreshTable(protocol.HintEvent{Table: protocol.TableThreads}); err != nil {
		t.Fatal(err)
	}
	waitUI(t, "both counts", func() bool { return len(trays) >= 2 })
	onUI(func() {
		want := []seen{
			{threads: true, title: "new title", flagged: true, seq: 1},
			{true, true, true, true, "new title", true, 1},
		}
		if !slices.Equal(trays, want) {
			t.Errorf("the tray saw\n%+v\nwant\n%+v", trays, want)
		}
	})
}

// A run change refreshes every open chat, even the tabs behind the one in front.
// The second pair of lists has both chats, so it needs no individual reads.
func TestThreadRefreshOutsideLists(t *testing.T) {
	one := protocol.Thread{ID: "one", Title: "Updated", Status: protocol.ThreadStatusWorking, ActiveRunID: "r"}
	sub := protocol.Thread{ID: "sub", Kind: protocol.ThreadKindSubagent, Title: "Finished", Status: protocol.ThreadStatusIdle}
	front := protocol.Thread{ID: "front", Title: "In front"}
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch method {
		case protocol.MethodThreadList:
			switch n {
			case 1:
				return protocol.ThreadListResult{Threads: []protocol.Thread{front}}, nil
			case 3:
				return protocol.ThreadListResult{Threads: []protocol.Thread{front, one}}, nil
			case 4:
				return protocol.ThreadListResult{Threads: []protocol.Thread{sub}}, nil
			}
		case protocol.MethodThreadGet:
			if n == 1 {
				return one, nil
			}
			return sub, nil
		}
		return nil, nil
	})
	b, st, _ := hub.dial(t)
	st.ReopenedIs(protocol.Thread{ID: one.ID, Title: "Old", ContinuesSoon: true})
	st.UpsertThread(protocol.Thread{ID: sub.ID, Kind: sub.Kind, Status: protocol.ThreadStatusWorking})
	for _, id := range []string{one.ID, one.ID, sub.ID, "pending-1", front.ID} {
		st.NewTab(state.Route{Kind: state.RouteThread, ID: id})
	}
	r := &cdcRefresher{ctx: t.Context(), backend: b, state: st}
	if err := r.refreshTable(protocol.HintEvent{Table: protocol.TableRuns}); err != nil {
		t.Fatal(err)
	}
	if n := hub.count(protocol.MethodThreadGet); n != 2 {
		t.Fatalf("got %d individual reads, want one per missing chat", n)
	}
	if th, ok := st.KnownThread(one.ID); !ok || th.ContinuesSoon || th.ActiveRunID != "r" {
		t.Errorf("the open chat still waits: %+v", th)
	}
	if th, ok := st.KnownThread(sub.ID); !ok || th.Status != sub.Status {
		t.Errorf("the subagent didn't finish: %+v", th)
	}
	if len(st.Threads) != 1 || st.Threads[0].ID != front.ID || len(st.Subagents) != 0 {
		t.Errorf("individual reads changed the lists: threads %v, subagents %v", st.Threads, st.Subagents)
	}
	for _, tab := range st.Tabs {
		if tab.Route.ID == one.ID && tab.Title != one.Title {
			t.Errorf("tab still called %q", tab.Title)
		}
	}
	if err := r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads}); err != nil {
		t.Fatal(err)
	}
	if n := hub.count(protocol.MethodThreadGet); n != 2 {
		t.Errorf("asked again for a listed chat: %d reads", n)
	}
}

func TestThreadDeletedWhileWaitingForCaptains(t *testing.T) {
	waiting, release := make(chan struct{}), make(chan struct{})
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch method {
		case protocol.MethodThreadList:
			if n == 1 {
				return protocol.ThreadListResult{Threads: []protocol.Thread{{ID: "gone"}, {ID: "kept"}}}, nil
			}
			return protocol.ThreadListResult{Threads: []protocol.Thread{{ID: "sub", Kind: protocol.ThreadKindSubagent}}}, nil
		case protocol.MethodCaptainList:
			close(waiting)
			<-release
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	r := &cdcRefresher{ctx: t.Context(), backend: b, state: st}
	done := make(chan error, 1)
	go func() { done <- r.refreshTable(protocol.HintEvent{Table: protocol.TableThreads}) }()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the Captain list was never requested")
	}
	ui.run(func() {
		for _, id := range []string{"gone", "sub"} {
			st.ApplyHint(protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: id})
		}
	})
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !st.ThreadDeleted("gone") || !st.ThreadDeleted("sub") || len(st.Threads) != 1 || st.Threads[0].ID != "kept" || len(st.Subagents) != 0 {
		t.Errorf("late lists brought back deleted chats: threads %v, subagents %v", st.Threads, st.Subagents)
	}
}
