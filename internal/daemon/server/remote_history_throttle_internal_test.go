package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestScheduleRemoteHistoryWarmSerializesAndCapsBackfill(t *testing.T) {
	t.Parallel()

	hub, cli := startInternalHub(t)

	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	threads := []protocol.Thread{
		{ID: "thr-long-1", Kind: protocol.ThreadKindCaptain, Title: "Long 1", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute)},
		{ID: "thr-long-2", Kind: protocol.ThreadKindThread, Title: "Long 2", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute)},
		{ID: "thr-long-3", Kind: protocol.ThreadKindThread, Title: "Long 3", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(1 * time.Minute)},
	}

	var (
		mu             sync.Mutex
		inFlight       int
		maxInFlight    int
		callsByThread  = make(map[string]int)
		totalCalls     atomic.Int32
	)

	// Each thread has 1000 synthetic messages (5 pages of 200) so warm backfill
	// would make 5 calls per thread if uncapped; capped at 1 latest + 2 older = 3.
	peerURL, peerTok := startFakePeerWS(t, "peer-hist", func(_ context.Context, req protocol.Request) (any, error) {
		if req.Method != protocol.MethodMessageList {
			return protocol.OKResult{OK: true}, nil
		}
		var p protocol.MessageListParams
		_ = json.Unmarshal(req.Params, &p)

		mu.Lock()
		inFlight++
		if inFlight > maxInFlight {
			maxInFlight = inFlight
		}
		callsByThread[p.ThreadID]++
		pageNum := callsByThread[p.ThreadID]
		mu.Unlock()
		totalCalls.Add(1)

		time.Sleep(25 * time.Millisecond)

		mu.Lock()
		inFlight--
		mu.Unlock()

		// Return a synthetic 200-message page going backwards in time.
		msgs := make([]protocol.Message, 2)
		startIdx := 1000 - pageNum*2
		msgs[0] = protocol.Message{
			ID:        fmt.Sprintf("%s-m%04d", p.ThreadID, startIdx),
			ThreadID:  p.ThreadID,
			Role:      protocol.RoleUser,
			Text:      "older",
			CreatedAt: base.Add(time.Duration(startIdx) * time.Second),
		}
		msgs[1] = protocol.Message{
			ID:        fmt.Sprintf("%s-m%04d", p.ThreadID, startIdx+1),
			ThreadID:  p.ThreadID,
			Role:      protocol.RoleAssistant,
			Text:      "newer",
			CreatedAt: base.Add(time.Duration(startIdx+1) * time.Second),
		}
		return protocol.MessageListResult{
			Messages: msgs,
			HasMore:  pageNum < 5,
			HighSeq:  int64(100 + pageNum),
		}, nil
	})
	hostID := connectFakePeer(t, cli, "hist-host", peerURL, peerTok)

	// Trigger multiple overlapping warm calls for the same host.
	hub.scheduleRemoteHistoryWarm(hostID, threads)
	hub.scheduleRemoteHistoryWarm(hostID, threads)
	hub.scheduleRemoteHistoryWarm(hostID, threads)

	// Wait for the warm pass to finish (warming returns to false).
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		hub.remoteHistorySyncMu.Lock()
		warming := hub.remoteHistoryHostLocked(hostID).warming
		hub.remoteHistorySyncMu.Unlock()
		if !warming && totalCalls.Load() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	gotMax := maxInFlight
	gotCalls := make(map[string]int, len(callsByThread))
	for k, v := range callsByThread {
		gotCalls[k] = v
	}
	mu.Unlock()

	if gotMax > 1 {
		t.Fatalf("max concurrent background message.list RPCs = %d, want <= 1", gotMax)
	}
	wantMaxPerThread := 1 + remoteHistoryWarmMaxOlderPages
	for _, th := range threads {
		if got := gotCalls[th.ID]; got == 0 || got > wantMaxPerThread {
			t.Fatalf("thread %s warm calls = %d, want in [1, %d]", th.ID, got, wantMaxPerThread)
		}
	}
}

func TestScheduleRemoteHistoryWarmBacksOffOnTimeout(t *testing.T) {
	t.Parallel()

	hub, cli := startInternalHub(t)
	hub.remoteHistoryPageTimeout = 150 * time.Millisecond

	base := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	threads := []protocol.Thread{
		{ID: "thr-slow-1", Kind: protocol.ThreadKindCaptain, Title: "Slow 1", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(4 * time.Minute)},
		{ID: "thr-slow-2", Kind: protocol.ThreadKindThread, Title: "Slow 2", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(3 * time.Minute)},
		{ID: "thr-slow-3", Kind: protocol.ThreadKindThread, Title: "Slow 3", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(2 * time.Minute)},
		{ID: "thr-slow-4", Kind: protocol.ThreadKindThread, Title: "Slow 4", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base.Add(1 * time.Minute)},
	}

	var calls atomic.Int32
	peerURL, peerTok := startFakePeerWS(t, "peer-slow-hist", func(ctx context.Context, req protocol.Request) (any, error) {
		if req.Method == protocol.MethodMessageList {
			calls.Add(1)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return protocol.OKResult{OK: true}, nil
	})
	hostID := connectFakePeer(t, cli, "slow-hist-host", peerURL, peerTok)

	hub.scheduleRemoteHistoryWarm(hostID, threads)

	// Wait for the warm pass to fail on the first thread and exit.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		hub.remoteHistorySyncMu.Lock()
		hs := hub.remoteHistoryHostLocked(hostID)
		warming := hs.warming
		backoff := hs.backoffUntil
		hub.remoteHistorySyncMu.Unlock()
		if !warming && !backoff.IsZero() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if got := calls.Load(); got != 1 {
		t.Fatalf("warm made %d message.list calls after timeout, want 1 (must stop after first timeout)", got)
	}

	// Both a second warm trigger and an event-driven sync during backoff must be skipped.
	hub.scheduleRemoteHistoryWarm(hostID, threads)
	hub.scheduleRemoteHistorySync(hostID, threads[0].ID)
	time.Sleep(250 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("warm/sync during backoff made %d total calls, want 1", got)
	}
}
