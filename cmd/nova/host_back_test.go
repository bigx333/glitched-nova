//go:build !android && !ios

package main

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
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

// countingBackend counts how often messages were read.
type countingBackend struct {
	*clientBackend
	n *atomic.Int32
}

func (b *countingBackend) PinHub(shown state.HubProfileView) state.Backend {
	return &countingBackend{b.clientBackend.PinHub(shown).(*clientBackend), b.n}
}

func (b *countingBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	res, err := b.clientBackend.ListMessages(ctx, p)
	b.n.Add(1)
	return res, err
}

// What happens in an open chat while its hub can't reach the chat's host shows
// up once the host is back.
func TestOpenChatCatchesUpWhenItsHostIsBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phone bool
		heard bool // the hub got events of the host before
		off   int  // other changes on the host meanwhile
		anew  bool // the hub makes a new connection instead of mending the old one
	}{
		{"desktop, many changes", false, true, 200, false},
		{"desktop, first event missed", false, false, 0, false},
		{"desktop, connected anew", false, true, 0, true},
		{"phone, many changes", true, true, 200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
					cur, err := onVM.ThreadGet(ctx, th.ID)
					if done == replies && err == nil && cur.ActiveRunID == "" {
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
				ask(2) // while the hub gets no events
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
			loads := &countingBackend{backend, new(atomic.Int32)}
			st := state.NewAppState(loads)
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
			// The start of the app's own stream has open chats reload too.
			for st.EventStreamSeq == 0 && ctx.Err() == nil {
				time.Sleep(10 * time.Millisecond)
				queue.Drain()
			}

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
			// The read of a chat that opens must not see the second reply yet.
			eventually("first reply", func() bool { return tt.HasText("First reply") && loads.n.Load() >= 1 })
			if tc.heard {
				if _, err := onVM.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: new("Renamed")}); err != nil {
					t.Fatal(err)
				}
				eventually("new title", func() bool { return tt.HasText("Renamed") })
			}
			st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{Answered: []string{}}) // as if it had been away
			if tc.anew {
				if _, err := onHub.HostDisconnect(ctx, host.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := onHub.HostConnect(ctx, host.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				proxy.drop()
			}
			eventually("second reply", func() bool { return tt.HasText("Second reply") })
			eventually("answer about the projects", func() bool { return st.ProjectsKnown(host.ID) })
		})
	}
}

// An app that is open when the hub connects to a machine for the first time
// shows the threads that were there before.
func TestOpenAppShowsTheThreadsOfANewHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	hub, vm := startMockDaemon(t), startMockDaemon(t)
	onHub, onVM := dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://")), dialDaemon(t, vm, strings.TrimPrefix(vm.URL(), "http://"))
	th, err := onVM.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "On the VM", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	host, err := onHub.HostAdd(ctx, protocol.HostAddParams{
		Name: "VM", Transport: protocol.HostTransportDirect, HTTPURL: vm.URL(), WSURL: vm.WSURL(), Token: vm.Tokens().Full,
	})
	if err != nil {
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
	shows := func() bool {
		time.Sleep(10 * time.Millisecond)
		queue.Drain()
		_, ok := st.FindThread(th.ID)
		return ok
	}
	// The start of the app's own stream reads the lists too. Let that pass.
	for end := time.Now().Add(time.Second); st.EventStreamSeq == 0 || time.Now().Before(end); {
		if shows() || ctx.Err() != nil {
			t.Fatalf("the app has the thread before the hub is connected to its machine, or no events: %v", ctx.Err())
		}
	}

	if _, err := onHub.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); !shows(); {
		if time.Now().After(end) {
			t.Fatal("the app doesn't show the thread of the new machine")
		}
	}
}

// Connecting a machine may show it as online before the list of hosts does.
func TestProjectsOfAMachineTheUserConnected(t *testing.T) {
	st := state.NewAppState(nil)
	r := &cdcRefresher{state: st, pending: make(map[string]protocol.HintEvent), wakeCh: make(chan struct{}, 1)}
	enabled := true
	list := func(status protocol.HostStatus) (asks bool) {
		clear(r.pending)
		r.showHosts(st.AskMachines(), &protocol.HostListResult{Hosts: []protocol.Host{{ID: "hub", IsLocal: true, Status: protocol.HostStatusOnline}, {ID: "b", Enabled: enabled, Status: status}}})
		_, asks = r.pending[protocol.TableProjects]
		return asks
	}
	if list(protocol.HostStatusOffline) {
		t.Error("asks for the projects with nobody new online")
	}
	st.Hosts = []protocol.Host{{ID: "b", Status: protocol.HostStatusOnline}}
	if !list(protocol.HostStatusOnline) {
		t.Error("doesn't ask for the projects of the machine")
	}
	if list(protocol.HostStatusOnline) {
		t.Error("asks again without a change")
	}
	// The projects of a disabled machine go at once, whatever its status, and come
	// back with it.
	st.Projects = []protocol.Project{{ID: "p", HostID: "b"}, {ID: "own", HostID: "hub"}}
	enabled = false
	if list(protocol.HostStatusOnline) || len(st.Projects) != 1 || st.Projects[0].ID != "own" {
		t.Errorf("disabled, but the projects are %+v", st.Projects)
	}
	enabled = true
	if !list(protocol.HostStatusOnline) {
		t.Error("doesn't ask for the projects of the machine that is enabled again")
	}
}
