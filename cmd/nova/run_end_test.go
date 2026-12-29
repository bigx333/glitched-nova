//go:build !android && !ios

package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The daemon saves a thread as idle before it publishes the end of the run, and
// a client that missed events only sees the thread. Either way the user hears
// of each end once.
func TestRunEndIsToldOfOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    protocol.RunStatus
		published time.Duration // When the event comes, after the thread is seen idle. Negative: never.
		grace     time.Duration
		want      []string
	}{
		{"the event comes after the thread is idle", protocol.RunStatusCompleted, 0, 300 * time.Millisecond, []string{"Turn completed"}},
		{"the event never comes", protocol.RunStatusCompleted, -1, time.Millisecond, []string{"Turn completed"}},
		{"the event comes after all", protocol.RunStatusCompleted, 300 * time.Millisecond, time.Millisecond, []string{"Turn completed"}},
		{"a failed run, no event", protocol.RunStatusFailed, -1, time.Millisecond, []string{"Run failed"}},
		{"a stopped run, no event", protocol.RunStatusInterrupted, -1, time.Millisecond, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			before, ended := time.Now().UTC().Add(-time.Hour), time.Now().UTC()
			th := protocol.Thread{ID: "th", Title: "T", Status: protocol.ThreadStatusWorking, ActiveRunID: "r2", LastTurnEndedAt: &before}
			hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
				mu.Lock()
				defer mu.Unlock()
				switch method {
				case protocol.MethodThreadList:
					return protocol.ThreadListResult{Threads: []protocol.Thread{th}}, nil
				case protocol.MethodSettingsGet:
					return protocol.AppPreferences{SystemNotifications: true}, nil
				case protocol.MethodUsageThread:
					return protocol.UsageThreadResult{ThreadID: "th", Runs: []protocol.Run{
						{ID: "r1", Status: protocol.RunStatusCompleted, CompletedAt: &before},
						{ID: "r2", Status: tc.status, CompletedAt: &ended},
					}}, nil
				}
				return nil, nil
			})
			b, st, ui := hub.dial(t)
			b.runEndGrace = tc.grace
			var told []string
			b.SetNotifyFunc(func(title, _, _, _ string) { told = append(told, title) })
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); _ = b.RunEventStream(ctx, st, nil) }()
			defer func() { cancel(); <-done }()
			listed := func() bool {
				b.mu.RLock()
				defer b.mu.RUnlock()
				return b.turnEnds["th"] != nil
			}
			ui.eventually(t, "the working thread", listed)
			if err := b.Hydrate(ctx, st); err != nil {
				t.Fatal(err)
			}

			mu.Lock()
			th.Status, th.ActiveRunID, th.LastTurnEndedAt = protocol.ThreadStatusIdle, "", &ended
			mu.Unlock()
			if err := b.Hydrate(ctx, st); err != nil { // As after a break of the stream.
				t.Fatal(err)
			}
			ui.run(func() {
				if x, ok := st.FindThread("th"); !ok || x.Status != protocol.ThreadStatusIdle {
					t.Errorf("thread %+v, want it idle", x)
				}
			})
			if tc.published >= 0 {
				time.Sleep(tc.published)
				hub.events(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
					Kind: protocol.DeltaRunEnd, ThreadID: "th", RunID: "r2", Timestamp: ended,
					RunEnd: &protocol.RunEndDelta{RunID: "r2", Status: tc.status},
				}})
			}
			ui.eventually(t, "the end of the run", func() bool { return b.heardOf("th", ended) })
			time.Sleep(500 * time.Millisecond) // A second notification would come now.
			ui.run(func() {
				if !slices.Equal(told, tc.want) {
					t.Errorf("told %q, want %q", told, tc.want)
				}
			})
		})
	}
}

func (b *clientBackend) heardOf(threadID string, end time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	e := b.turnEnds[threadID]
	return e != nil && !e.told.Before(end)
}
