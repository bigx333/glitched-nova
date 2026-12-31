//go:build !android && !ios

package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The daemon saves a thread as idle before it publishes the end of the run, and
// a client that missed events only sees the thread. Either way the user hears
// of each end once.
func TestRunEndIsToldOfOnce(t *testing.T) {
	const early, late, never = 0, 1, 2 // The event comes before or after the app asks, or never.
	for _, tc := range []struct {
		name    string
		message string // How the run left its last message.
		status  protocol.RunStatus
		event   int
		want    []string
	}{
		{"the event comes after the thread is idle", "complete", protocol.RunStatusCompleted, early, []string{"T: Finished"}},
		{"the event never comes", "complete", protocol.RunStatusCompleted, never, []string{"T: Finished"}},
		{"the event comes after all", "complete", protocol.RunStatusCompleted, late, []string{"T: Finished"}},
		{"a failed run, no event", "error", protocol.RunStatusFailed, never, []string{"T: Failed"}},
		{"a stopped run, no event", "aborted", protocol.RunStatusInterrupted, never, nil},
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
				case protocol.MethodThreadGet:
					return th, nil
				case protocol.MethodMessageList:
					return protocol.MessageListResult{Messages: []protocol.Message{
						{ID: "m1", ThreadID: "th", RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", UpdatedAt: before},
						{ID: "m2", ThreadID: "th", RunID: "r2", Role: protocol.RoleAssistant, Status: tc.message, UpdatedAt: ended},
					}}, nil
				}
				return nil, nil
			})
			b, st, ui := hub.dial(t)
			b.runEndGrace = time.Millisecond
			if tc.event == early {
				b.runEndGrace = 300 * time.Millisecond
			}
			var told []string
			b.SetNotifyFunc(func(_, title, body, _ string) { told = append(told, title+": "+body) })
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
			heard := func() bool { return b.heardOf("th", ended) }
			send := func(threadID string) {
				hub.events(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
					Kind: protocol.DeltaRunEnd, ThreadID: threadID, RunID: "r2", Timestamp: ended,
					RunEnd: &protocol.RunEndDelta{RunID: "r2", Status: tc.status},
				}})
			}
			if tc.event == early {
				send("th")
			}
			ui.eventually(t, "the end of the run", heard)
			if tc.event == late {
				send("th")
				tc.want = append(tc.want, tc.want[0]) // For the next one, which shows that this one was handled.
				send("other")
				ui.eventually(t, "the late event", func() bool { return b.heardOf("other", ended) })
			}
			ui.eventually(t, "the app to stop asking", func() bool {
				b.mu.RLock()
				defer b.mu.RUnlock()
				return !b.turnEnds["th"].asking
			})
			ui.eventually(t, "what the user is told", func() bool { return len(told) >= len(tc.want) })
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

// A hub knows how a run on another host ended only from that host.
func TestHowARunOnAnotherHostEnded(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	hub, vm := startMockDaemon(t), startMockDaemon(t)
	cli := dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://"))
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{
		Name: "VM", Transport: protocol.HostTransportDirect,
		HTTPURL: vm.URL(), WSURL: vm.WSURL(), Token: vm.Tokens().Full,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	onVM := dialDaemon(t, vm, strings.TrimPrefix(vm.URL(), "http://"))
	th, err := onVM.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := onVM.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Go"}); err != nil {
		t.Fatal(err)
	}
	for {
		list, err := cli.ThreadList(ctx, protocol.ThreadListParams{Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list.Threads, func(x protocol.Thread) bool { return x.ID == th.ID })
		if i >= 0 && list.Threads[i].LastTurnEndedAt != nil && list.Threads[i].Status == protocol.ThreadStatusIdle {
			end := *list.Threads[i].LastTurnEndedAt
			if run, err := howRunEnded(ctx, cli, th.ID, end); err != nil || run.Status != protocol.RunStatusCompleted || run.StartedBy != protocol.RunByUser || run.Answer == "" {
				t.Errorf("the run ended as %+v, %v", run, err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}
