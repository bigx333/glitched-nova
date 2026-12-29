//go:build !android && !ios

package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// What happens in an open chat while its hub can't reach the chat's host shows
// up once the host is back.
func TestOpenChatCatchesUpWhenItsHostIsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phone bool
		heard bool // the hub got events of the host before
		off   int  // other changes on the host meanwhile
	}{
		{"desktop, few changes", false, true, 0},
		{"desktop, many changes", false, true, 200},
		{"desktop, first event missed", false, false, 0},
		{"phone, few changes", true, true, 0},
		{"phone, many changes", true, true, 200},
		{"phone, first event missed", true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			hub := startMockDaemon(t)
			vm := startMockDaemon(t,
				provider.MockTurnScript{TextChunks: []string{"First reply"}, Outcome: "settled"},
				provider.MockTurnScript{TextChunks: []string{"Second reply"}, Outcome: "settled"})
			onVM := dialDaemon(t, vm, strings.TrimPrefix(vm.URL(), "http://"))
			th, err := onVM.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "On the VM", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			// ask has the VM's agent answer, and returns once it is done.
			ask := func(replies int) {
				if _, err := onVM.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Hi", Delivery: "auto"}); err != nil {
					t.Error(err)
					return
				}
				for ctx.Err() == nil {
					res, err := onVM.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
					done := 0
					if err == nil {
						for _, m := range res.Messages {
							if m.Role == protocol.RoleAssistant && m.Status == "complete" {
								done++
							}
						}
					}
					if done == replies {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Error("the VM's agent did not answer")
			}
			ask(1)

			proxy := newSubscribeProxy(t, vm, func(n int) {
				if n != 2 {
					return
				}
				ask(2)
				for i := range tc.off {
					if _, err := onVM.TagCreate(ctx, protocol.TagCreateParams{Name: fmt.Sprint("offline ", i)}); err != nil {
						t.Error(err)
					}
				}
			})
			onHub := dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://"))
			host, err := onHub.HostAdd(ctx, protocol.HostAddParams{
				Name: "VM", Transport: protocol.HostTransportDirect,
				HTTPURL: proxy.srv.URL, WSURL: strings.Replace(proxy.srv.URL, "http", "ws", 1) + "/ws", Token: vm.Tokens().Full,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := onHub.HostConnect(ctx, host.ID); err != nil {
				t.Fatal(err)
			}

			backend := newClientBackend(onHub)
			backend.cliUpdateInitialDelay = -1
			var queue uiQueue
			backend.SetDispatcher(queue.Post)
			st := state.NewAppState(backend)
			st.Sound.SetMuted(true)
			st.ActiveHub = state.HubProfileView{ID: "hub", Name: "My VPS", Kind: "remote", Active: true}
			st.Connection = state.ConnConnected
			if err := backend.Hydrate(ctx, st); err != nil {
				t.Fatal(err)
			}
			streamCtx, stopStream := context.WithCancel(ctx)
			streamDone := make(chan struct{})
			go func() { defer close(streamDone); _ = backend.RunEventStream(streamCtx, st, st.Sound) }()
			t.Cleanup(func() { stopStream(); <-streamDone })
			queue.Drain()

			var tt *ui.Tester
			if tc.phone {
				sh := mobile.NewShell()
				sh.ActiveThreadID = th.ID
				tt = ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
			} else {
				paneMgr := panes.NewManager()
				t.Cleanup(paneMgr.Close)
				routes := buildRouteRenderer(paneMgr, pages.NewPages())
				st.OpenOrFocusThread(th.ID)
				tt = ui.NewTester(func() { shell.RootView(st, routes) }, 1440, 900)
			}
			eventually := func(what string, cond func() bool) {
				t.Helper()
				for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
					queue.Drain()
					st.Notify()
					tt.Frame()
					if cond() {
						return
					}
				}
				t.Fatalf("no %s on screen: %q", what, tt.Texts())
			}
			eventually("first reply", func() bool { return tt.HasText("First reply") })
			if tc.heard {
				if _, err := onVM.TagCreate(ctx, protocol.TagCreateParams{Name: "seen"}); err != nil {
					t.Fatal(err)
				}
				// Anything the app shows of the host's events will do.
				if _, err := onVM.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: new("Renamed")}); err != nil {
					t.Fatal(err)
				}
				eventually("new title", func() bool { return tt.HasText("Renamed") })
			}
			proxy.drop()
			eventually("second reply", func() bool { return tt.HasText("Second reply") })
		})
	}
}
