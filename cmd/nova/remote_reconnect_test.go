//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/drive"
	"glitched-nova/internal/ui/state"
)

// droppableProxy forwards TCP to a daemon and can cut every open connection,
// like a phone losing its socket in the background.
type droppableProxy struct {
	ln     net.Listener
	target string
	down   atomic.Bool // refuse new connections
	mu     sync.Mutex
	conns  []net.Conn
}

func newDroppableProxy(t *testing.T, target string) *droppableProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	p := &droppableProxy{ln: ln, target: target}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			if p.down.Load() {
				_ = in.Close()
				continue
			}
			out, err := net.Dial("tcp", target)
			if err != nil {
				_ = in.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, in, out)
			p.mu.Unlock()
			go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
			go func() { _, _ = io.Copy(in, out); _ = in.Close() }()
		}
	}()
	t.Cleanup(func() { _ = ln.Close(); p.drop() })
	return p
}

func (p *droppableProxy) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		_ = c.Close()
	}
	p.conns = nil
}

func startMockDaemon(t *testing.T, scripts ...provider.MockTurnScript) *server.Server {
	t.Helper()
	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(provider.NewMockAdapter(scripts...)),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv
}

func dialDaemon(t *testing.T, srv *server.Server, addr string) *client.Client {
	t.Helper()
	direct := strings.TrimPrefix(srv.URL(), "http://")
	cfg := protocol.BootstrapConfig{
		HTTPURL:         strings.Replace(srv.URL(), direct, addr, 1),
		WSURL:           strings.Replace(srv.WSURL(), direct, addr, 1),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{StaticConfig: &cfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(context.Background()); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return cli
}

func checkDriveFailure(t *testing.T, st *state.AppState, want string) {
	t.Helper()
	ds := drive.New()
	before := len(st.Toasts)
	ds.Create(st, "Work", func(string) { t.Fatal("created a volume without a connection") })
	if len(st.Toasts) <= before || st.Toasts[before].Title != "Create volume failed" || st.Toasts[before].Body != want {
		t.Errorf("create volume toast: %+v, want %q", st.Toasts, want)
	}
	ds.FetchVolume(st, "vol", true)
	if got := ds.Trouble["vol"]; got != want {
		t.Errorf("inline volume error: %q, want %q", got, want)
	}
}

func TestDriveWithoutHubClient(t *testing.T) {
	b := newClientBackend(nil)
	st := state.NewAppState(b)
	st.SetConnection(state.ConnDisconnected)
	const want = "Nova isn’t connected to the hub. Connect first, then try again."
	checkDriveFailure(t, st, want)
	for _, call := range []func(context.Context, string, any, any) error{b.Call, b.PinCall()} {
		err := call(t.Context(), protocol.MethodDriveVolumeList, nil, nil)
		if !errors.Is(err, state.ErrBackendUnavailable) || err.Error() != want {
			t.Errorf("call without a client: %v", err)
		}
	}
}

func TestDisconnectedHubMessage(t *testing.T) {
	hub := startMockDaemon(t)
	proxy := newDroppableProxy(t, hostOf(hub))
	addr := proxy.ln.Addr().String()
	desktop, st, ui := newSessionManager(t, t.TempDir())
	if _, err := desktop.AddAndConnectHub(t.Context(), state.HubConnectParams{
		Address: "http://" + addr, Token: hub.Tokens().Full, Activate: true,
	}); err != nil {
		t.Fatal(err)
	}
	phone := newPhoneApp(t, func(*http.Request) {}, map[string]*server.Server{addr: hub}, addr)
	if err := phone.start(t); err != nil {
		t.Fatal(err)
	}
	proxy.down.Store(true)
	proxy.drop()

	const want = "Nova isn’t connected to the hub. Try again once it reconnects."
	for device, b := range map[string]*clientBackend{"desktop": desktop.backend, "phone": phone.backend} {
		within(t, device+" to lose its connection", func() bool {
			return b.Client().State() == client.StateReconnecting
		})
		_, err := b.ListDriveVolumes(t.Context(), protocol.DriveVolumeListParams{})
		if !errors.Is(err, client.ErrNotConnected) || !errors.Is(err, client.ErrNotSent) {
			t.Fatalf("%s lost the cause of the unsent request: %v", device, err)
		}
	}
	ui.run(func() { checkDriveFailure(t, st, want) })
	phone.ui.run(func() { checkDriveFailure(t, phone.st, want) })

	// Registering a peer logs the error and shows it in a toast.
	var logged logText
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	desktop.registerSavedHubAsPeer(t.Context(), client.HubProfile{Name: "Other"}, "https://other.example", "", "", "")
	if !strings.Contains(logged.String(), "as peer on active hub: client not connected") {
		t.Errorf("log lost the original error: %q", logged.String())
	}
	ui.run(func() {
		if len(st.Toasts) == 0 || !strings.Contains(st.Toasts[len(st.Toasts)-1].Body, want) {
			t.Errorf("peer registration toast: %+v", st.Toasts)
		}
	})
}

// The hub does not replay events of threads on other hosts. A run that ends
// after the reconnect snapshot was read but before the event stream is back
// must still settle its thread.
func TestRemoteRunEndingDuringReconnectSettles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peer := startMockDaemon(t, provider.MockTurnScript{WaitUntilStopped: true})
	hub := startMockDaemon(t)
	hubAddr := strings.TrimPrefix(hub.URL(), "http://")
	side := dialDaemon(t, hub, hubAddr)

	host, err := side.HostAdd(ctx, protocol.HostAddParams{
		ID: peer.HostID(), Name: "sandbox", Transport: protocol.HostTransportDirect,
		Address: peer.URL(), Token: peer.Tokens().Full,
	})
	if err != nil {
		t.Fatalf("HostAdd: %v", err)
	}
	if err := side.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: host.ID}, nil); err != nil {
		t.Fatalf("host.connect: %v", err)
	}

	proxy := newDroppableProxy(t, hubAddr)
	backend := newClientBackend(dialDaemon(t, hub, proxy.ln.Addr().String()))
	backend.cliUpdateInitialDelay = -1

	var (
		queue      uiQueue
		threadID   string
		dropped    atomic.Bool
		dispatches atomic.Int32
	)
	backend.SetDispatcher(func(fn func()) {
		// Hydrate dispatches twice: once as it starts, once with its snapshot.
		// End the run between reading that snapshot and resubscribing.
		if dropped.Load() && dispatches.Add(1) == 2 {
			if err := side.Call(ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: threadID}, nil); err != nil {
				t.Errorf("thread.stop: %v", err)
			}
			for ctx.Err() == nil {
				th, err := side.ThreadGet(ctx, threadID)
				if err == nil && th.ActiveRunID == "" && th.Status != protocol.ThreadStatusWorking {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			time.Sleep(200 * time.Millisecond)
		}
		queue.Post(fn)
	})
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	streamCtx, stopStream := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		_ = backend.RunEventStream(streamCtx, st, st.Sound)
	}()
	t.Cleanup(func() { stopStream(); <-streamDone })

	th, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		HostID: host.ID, ProviderID: "mock", ModelID: "mock-sonnet", InitialPrompt: "go",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	threadID = th.ID
	if th.Status != protocol.ThreadStatusWorking {
		t.Fatalf("status after create = %q", th.Status)
	}
	time.Sleep(300 * time.Millisecond)
	queue.Drain()
	st.UpsertThread(th)

	dropped.Store(true)
	proxy.drop()

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		queue.Drain()
		if dispatches.Load() > 2 {
			if cur, ok := st.FindThread(threadID); ok && cur.Status != protocol.ThreadStatusWorking && cur.ActiveRunID == "" {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	cur, _ := st.FindThread(threadID)
	t.Fatalf("thread still %+v after its run ended", cur)
}

// A run that ends while the hub has lost its connection to the sandbox must
// reach clients once the hub is connected again, with its messages.
func TestRemoteRunEndingWhileHostIsDisconnectedSettles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	peer := startMockDaemon(t, provider.MockTurnScript{WaitUntilStopped: true})
	peerAddr := strings.TrimPrefix(peer.URL(), "http://")
	proxy := newDroppableProxy(t, peerAddr)
	hub := startMockDaemon(t)
	cli := dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://"))

	host, err := cli.HostAdd(ctx, protocol.HostAddParams{
		ID: peer.HostID(), Name: "sandbox", Transport: protocol.HostTransportDirect,
		Address: "http://" + proxy.ln.Addr().String(), Token: peer.Tokens().Full,
	})
	if err != nil {
		t.Fatalf("HostAdd: %v", err)
	}
	if err := cli.Call(ctx, protocol.MethodHostConnect, protocol.IDParams{ID: host.ID}, nil); err != nil {
		t.Fatalf("host.connect: %v", err)
	}

	backend := newClientBackend(cli)
	backend.cliUpdateInitialDelay = -1
	var queue uiQueue
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	streamCtx, stopStream := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		_ = backend.RunEventStream(streamCtx, st, st.Sound)
	}()
	t.Cleanup(func() { stopStream(); <-streamDone })

	th, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		HostID: host.ID, ProviderID: "mock", ModelID: "mock-sonnet", InitialPrompt: "go",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	queue.Drain()
	st.UpsertThread(th)
	delete(st.ActiveMessages, th.ID)

	proxy.down.Store(true)
	proxy.drop()
	direct := dialDaemon(t, peer, peerAddr)
	if err := direct.Call(ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: th.ID}, nil); err != nil {
		t.Fatalf("thread.stop: %v", err)
	}
	for ctx.Err() == nil {
		if cur, err := direct.ThreadGet(ctx, th.ID); err == nil && cur.ActiveRunID == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	proxy.down.Store(false)

	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		queue.Drain()
		cur, ok := st.FindThread(th.ID)
		if ok && cur.Status != protocol.ThreadStatusWorking && cur.ActiveRunID == "" && len(st.MessagesFor(th.ID)) > 0 {
			return
		}
	}
	cur, _ := st.FindThread(th.ID)
	t.Fatalf("thread still %+v with %d messages", cur, len(st.MessagesFor(th.ID)))
}
