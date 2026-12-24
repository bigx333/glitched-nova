package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

type gatedBoat struct {
	*mockSandboxAdapter
	starting chan struct{}
	finish   chan error
}

func (a *gatedBoat) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	select {
	case a.starting <- struct{}{}:
	case <-ctx.Done():
		return protocol.SandboxInstance{}, ctx.Err()
	}
	select {
	case err := <-a.finish:
		if err != nil {
			return protocol.SandboxInstance{}, err
		}
	case <-ctx.Done():
		return protocol.SandboxInstance{}, ctx.Err()
	}
	return a.mockSandboxAdapter.Start(ctx, creds, id)
}

func (a *gatedBoat) setState(id, state string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	sb := a.sandboxes[id]
	sb.State = state
	a.sandboxes[id] = sb
}

func TestBoatMessageWake(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	peer := startTestServer(t)
	boat := &gatedBoat{
		mockSandboxAdapter: newMockSandboxAdapter(protocol.SandboxProviderBoat, peer),
		starting:           make(chan struct{}, 4),
		finish:             make(chan error, 4),
	}
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_message_wake")
	startHub := func() (*server.Server, *client.Client) {
		t.Helper()
		hub, err := server.New(server.Config{
			DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
			Sandboxes: sandbox.NewRegistry(creds, boat), NovadBinaryPath: stubNovadBinary(t),
			SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := hub.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
		return hub, newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	}
	hub, cli := startHub()
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "build"})
	if err != nil || created.Host == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	id, hostID := created.Sandbox.ID, created.Host.ID
	newThread := func(title string) string {
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: hostID, WorktreeMode: "scratch", Title: title, ProviderID: "mock", ModelID: "mock-model"})
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	one, two := newThread("one"), newThread("two")
	assertVisible := func() {
		t.Helper()
		list, err := cli.ThreadList(ctx, protocol.ThreadListParams{})
		if err != nil {
			t.Fatal(err)
		}
		for _, tid := range []string{one, two} {
			if !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool { return th.ID == tid && th.HostID == hostID }) {
				t.Fatalf("missing cached Boat thread %s: %+v", tid, list)
			}
		}
	}
	host := func() *protocol.Host {
		h, err := cli.HostGet(ctx, protocol.HostGetParams{ID: hostID})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	sent := make(chan error, 4)
	send := func(tid string) {
		_, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: tid, Text: "hello " + tid, ProviderID: "mock", ModelID: "mock-model"})
		sent <- err
	}
	awaitWake := func() {
		t.Helper()
		select {
		case <-boat.starting:
		case err := <-sent:
			t.Fatalf("send completed before machine started: %v", err)
		case <-ctx.Done():
			t.Fatal("no wake attempt")
		}
	}

	// Boat started archiving before our next status check. Even an apparently
	// live socket must not be used to send into the disappearing machine.
	boat.setState(id, sandbox.StateStopping)
	go send(one)
	awaitWake()
	if h := host(); h.Status != protocol.HostStatusConnecting || h.Sandbox.SandboxState != sandbox.StateStopping {
		t.Fatalf("expected wake in progress: %+v", h)
	}
	assertVisible()
	boat.finish <- errors.New("resume refused")
	if err := <-sent; err == nil || !strings.Contains(err.Error(), "resume refused") {
		t.Fatalf("expected provider error, got %v", err)
	}
	if h := host(); h.Status != protocol.HostStatusError || !strings.Contains(h.LastError, "resume refused") {
		t.Fatalf("wake error was lost: %+v", h)
	}
	assertVisible()

	boat.setState(id, sandbox.StateStopped)
	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now())
	if h := host(); h.Status != protocol.HostStatusStopped || len(h.Sandbox.CachedThreads) != 2 {
		t.Fatalf("missing persisted sleeping threads: %+v", h)
	}
	assertVisible()
	readCtx, cancelRead := context.WithTimeout(ctx, 2*time.Second)
	defer cancelRead()
	list, err := cli.ThreadList(readCtx, protocol.ThreadListParams{HostID: hostID, Limit: 1, Offset: 1})
	if err != nil || list.Total != 2 || len(list.Threads) != 1 {
		t.Fatalf("scoped sleeping list: %+v %v", list, err)
	}
	assertPassive := func(_ any, err error) {
		t.Helper()
		if err == nil || len(boat.starting) != 0 || readCtx.Err() != nil {
			t.Fatalf("expected immediate refusal without waking Boat, got %v", err)
		}
	}
	assertPassive(cli.MessageList(readCtx, protocol.MessageListParams{ThreadID: one}))
	assertPassive(cli.ThreadChildren(readCtx, one))
	assertPassive(cli.ArtifactList(readCtx, protocol.ArtifactListParams{ThreadID: one}))
	assertPassive(cli.RequestList(readCtx, protocol.RequestListParams{ThreadID: one}))
	assertPassive(cli.ProviderRateLimits(readCtx, protocol.ProviderRateLimitsParams{HostID: hostID}))
	// Two independent messages share a single resume and bootstrap.
	go send(one)
	awaitWake()
	go send(two)
	boat.finish <- nil
	for range 2 {
		select {
		case err := <-sent:
			if err != nil {
				t.Fatal(err)
			}
		case <-boat.starting:
			t.Fatal("duplicate resume")
		case <-ctx.Done():
			t.Fatal("send timed out")
		}
	}
	if h := host(); h.Status != protocol.HostStatusOnline || h.Sandbox.SandboxState != sandbox.StateRunning || h.LastError != "" {
		t.Fatalf("expected online: %+v", h)
	}
	for _, tid := range []string{one, two} {
		list, err := peer.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: tid})
		if err != nil {
			t.Fatal(err)
		}
		var count int
		for _, msg := range list.Messages {
			if msg.Role == protocol.RoleUser && msg.Text == "hello "+tid {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("delivered %d copies to %s", count, tid)
		}
	}
	// Boat's idle timer can fire while the hub is shut down.
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	boat.setState(id, sandbox.StateStopped)
	hub, cli = startHub()
	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now())
	if h := host(); h.Status != protocol.HostStatusStopped || len(h.Sandbox.CachedThreads) != 2 {
		t.Fatalf("external archive not reflected: %+v", h)
	}
	assertVisible()

	// A manual resume in Boat can leave novad running. Connect must verify
	// that daemon and use it without issuing another start or bootstrap.
	boat.setState(id, sandbox.StateRunning)
	hub.ReapIdleSandboxesOnceForTest(ctx, time.Now())
	if h := host(); h.Status != protocol.HostStatusOffline || !h.Sandbox.NeedsBootstrap {
		t.Fatalf("external resume not reflected: %+v", h)
	}
	boat.finish <- errors.New("unexpected second resume")
	if h, err := cli.HostConnect(ctx, hostID); err != nil || h.Status != protocol.HostStatusOnline || h.Sandbox.NeedsBootstrap {
		t.Fatalf("failed to rejoin live daemon: %+v %v", h, err)
	}
	if err := boat.Delete(ctx, nil, id); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.SandboxList(ctx, protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat, Refresh: true}); err != nil {
		t.Fatal(err)
	}
	if h := host(); h.Sandbox.SandboxState != sandbox.StateDeleted {
		t.Fatalf("deletion not reflected by refresh: %+v", h)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: one, Text: "never delivered"}); err == nil || !strings.Contains(err.Error(), "deleted") || len(boat.starting) != 0 {
		t.Fatalf("send into a deleted machine: %v", err)
	}
}
