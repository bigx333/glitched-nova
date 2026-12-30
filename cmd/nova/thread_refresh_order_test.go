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
