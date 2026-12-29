//go:build !android && !ios

package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestUIEventBatcherCoalescesAndBoundsBurst(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "crew-1", Title: "Crew 1", Status: protocol.ThreadStatusWorking})
	st.UpsertThread(protocol.Thread{ID: "crew-2", Title: "Crew 2", Status: protocol.ThreadStatusWorking})

	var (
		mu      sync.Mutex
		queued  []func()
		postCnt int
	)
	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) {
		mu.Lock()
		postCnt++
		queued = append(queued, fn)
		mu.Unlock()
	})

	batcher := newUIEventBatcher(context.Background(), backend, st, nil)
	defer batcher.stop()

	// Interleaved streaming text deltas across two crew threads collapse into 2 pending events.
	for i := 1; i <= 200; i++ {
		tid := "crew-1"
		if i%2 == 0 {
			tid = "crew-2"
		}
		batcher.push(protocol.RealtimeEvent{
			Type: protocol.RealtimeDelta,
			Delta: &protocol.DeltaEvent{
				Seq:      int64(i),
				ThreadID: tid,
				RunID:    "run-1",
				Kind:     protocol.DeltaTextDelta,
				Text:     &protocol.TextDelta{MessageID: "m-" + tid, Delta: "x"},
			},
		})
	}

	batcher.mu.Lock()
	pendingLen := len(batcher.pending)
	batcher.mu.Unlock()
	if pendingLen != 2 {
		t.Fatalf("expected 200 interleaved text deltas to coalesce into 2 pending events, got %d", pendingLen)
	}

	mu.Lock()
	if postCnt != 1 {
		mu.Unlock()
		t.Fatalf("expected burst to schedule 1 UI dispatch, got %d", postCnt)
	}
	fns := queued
	queued = nil
	mu.Unlock()

	for _, fn := range fns {
		fn()
	}

	if msgs := st.MessagesFor("crew-1"); len(msgs) != 1 || len(msgs[0].Text) != 100 {
		t.Fatalf("crew-1 text mismatch: %+v", msgs)
	}
	if msgs := st.MessagesFor("crew-2"); len(msgs) != 1 || len(msgs[0].Text) != 100 {
		t.Fatalf("crew-2 text mismatch: %+v", msgs)
	}

	// Verify paced mode caps events processed per drain callback.
	batcher.mu.Lock()
	batcher.lastDrain = time.Time{}
	batcher.mu.Unlock()
	batcher.forcePace = true
	for i := 0; i < maxRealtimeEventsPerDrain+25; i++ {
		batcher.push(protocol.RealtimeEvent{
			Type: protocol.RealtimeDelta,
			Delta: &protocol.DeltaEvent{
				Seq:      int64(1000 + i),
				ThreadID: fmt.Sprintf("crew-many-%d", i),
				RunID:    "run-1",
				Kind:     protocol.DeltaTextDelta,
				Text:     &protocol.TextDelta{MessageID: "m", Delta: "a"},
			},
		})
	}
	mu.Lock()
	if len(queued) != 1 {
		mu.Unlock()
		t.Fatalf("expected paced burst to queue 1 drain callback, got %d", len(queued))
	}
	pacedDrain := queued[0]
	queued = nil
	mu.Unlock()

	pacedDrain()
	batcher.mu.Lock()
	remaining := len(batcher.pending)
	batcher.mu.Unlock()
	if remaining != 25 {
		t.Fatalf("expected paced drain to leave 25 remaining events, got %d", remaining)
	}
}

func TestUIEventBatcherPreservesIDLessOrderAndBoundsBytes(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "t-old", Title: "Old Hub", Status: protocol.ThreadStatusWorking})

	var queued []func()
	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) { queued = append(queued, fn) })

	batcher := newUIEventBatcher(context.Background(), backend, st, nil)
	defer batcher.stop()

	// ID-less text -> reasoning -> final text(Done) must keep arrival order so
	// reasoning stays on the same assistant message instead of minting a second one.
	batcher.push(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 1, ThreadID: "t-old", RunID: "r1", Kind: protocol.DeltaTextDelta,
			Text: &protocol.TextDelta{Delta: "part1"},
		},
	})
	batcher.push(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 2, ThreadID: "t-old", RunID: "r1", Kind: protocol.DeltaReasoningDelta,
			Reasoning: &protocol.ReasoningDelta{Delta: "thinking"},
		},
	})
	batcher.push(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 3, ThreadID: "t-old", RunID: "r1", Kind: protocol.DeltaTextDelta,
			Text: &protocol.TextDelta{Delta: "part2", Done: true},
		},
	})
	for len(queued) > 0 {
		fn := queued[0]
		queued = queued[1:]
		fn()
	}
	msgs := st.MessagesFor("t-old")
	if len(msgs) != 1 || msgs[0].Text != "part1part2" || msgs[0].Reasoning != "thinking" {
		t.Fatalf("expected 1 assistant message preserving ID-less order, got %+v", msgs)
	}

	// Overflow byte cap must evict streaming deltas while preserving HintDelete.
	batcher.push(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &protocol.HintEvent{Seq: 10, Table: protocol.TableThreads, Op: protocol.HintDelete, EntityID: "gone-1"},
	})
	big := strings.Repeat("a", maxPendingRealtimeBytes/2+1)
	batcher.push(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 11, ThreadID: "t-old", RunID: "r2", Kind: protocol.DeltaTextDelta,
			Text: &protocol.TextDelta{MessageID: "m-big", Delta: big},
		},
	})
	batcher.push(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Seq: 12, ThreadID: "t-old", RunID: "r2", Kind: protocol.DeltaTextDelta,
			Text: &protocol.TextDelta{MessageID: "m-big", Delta: big},
		},
	})

	batcher.mu.Lock()
	gotBytes := batcher.pendingBytes
	hasDelete := false
	for _, q := range batcher.pending {
		if q.ev.Type == protocol.RealtimeHint && q.ev.Hint != nil && q.ev.Hint.Op == protocol.HintDelete && q.ev.Hint.EntityID == "gone-1" {
			hasDelete = true
		}
	}
	batcher.mu.Unlock()
	if gotBytes > maxPendingRealtimeBytes {
		t.Fatalf("pendingBytes=%d exceeds maxPendingRealtimeBytes=%d", gotBytes, maxPendingRealtimeBytes)
	}
	if !hasDelete {
		t.Fatal("overflow eviction dropped a HintDelete event")
	}
}

func TestCDCRefresherCoalescesOverlappingFieldsInOrder(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)

	var (
		mu     sync.Mutex
		queued []func()
	)
	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) {
		mu.Lock()
		queued = append(queued, fn)
		mu.Unlock()
	})

	r := &cdcRefresher{
		backend:         backend,
		state:           st,
		forceCoalesceUI: true,
	}

	// Simulate: projects(v1) -> worktrees(wt-1) + projects(v2) -> projects(v3).
	// Shared key for projects + enqueue-order preservation ensures v3 wins and wt-1 is kept.
	r.dispatchCDC(protocol.TableProjects, func() {
		st.Projects = []protocol.Project{{ID: "p1", Name: "v1"}}
	})
	r.dispatchCDC(protocol.TableWorktrees, func() {
		st.Worktrees = []protocol.Worktree{{ID: "wt1"}}
	})
	r.dispatchCDC(protocol.TableProjects, func() {
		st.Projects = []protocol.Project{{ID: "p1", Name: "v2"}}
	})
	r.dispatchCDC(protocol.TableProjects, func() {
		st.Projects = []protocol.Project{{ID: "p1", Name: "v3"}}
	})

	mu.Lock()
	if len(queued) != 1 {
		mu.Unlock()
		t.Fatalf("expected 4 overlapping CDC dispatches to coalesce into 1 UI callback, got %d", len(queued))
	}
	fn := queued[0]
	queued = nil
	mu.Unlock()

	fn()

	if len(st.Projects) != 1 || st.Projects[0].Name != "v3" {
		t.Fatalf("expected latest projects v3 to win, got %+v", st.Projects)
	}
	if len(st.Worktrees) != 1 || st.Worktrees[0].ID != "wt1" {
		t.Fatalf("expected worktrees wt1 preserved, got %+v", st.Worktrees)
	}
}

// However busy the app is, it learns of each host that is back, and only the
// chats of that host are read again.
func TestHostsThatAreBackSurviveABusyApp(t *testing.T) {
	st := state.NewAppState(nil)
	var drain func()
	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) { drain = fn })
	batcher := newUIEventBatcher(t.Context(), backend, st, nil)
	defer batcher.stop()
	hint := func(entity, host string) {
		batcher.push(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{
			Table: protocol.TableThreads, Op: protocol.HintUpdate, EntityID: entity, Scopes: protocol.HintScopes{HostID: host}, HostIsBack: entity == "",
		}})
	}
	for _, host := range []string{"a", "b", "c"} {
		st.UpsertThread(protocol.Thread{ID: "on " + host, HostID: host})
	}
	hint("", "a")
	hint("", "b")
	for i := range maxPendingRealtimeEvents + 10 {
		hint(fmt.Sprint(i), "a")
	}
	drain()
	for id, want := range map[string]uint64{"on a": 1, "on b": 1, "on c": 0, "not known yet": 2} {
		if got := st.ThreadStreamSeq(id); got != want {
			t.Errorf("reloads of the chat %s: %d, want %d", id, got, want)
		}
	}
}
