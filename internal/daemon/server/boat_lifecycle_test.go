package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

type gatedBoat struct {
	*mockSandboxAdapter
	starting      chan struct{}
	finish        chan error
	keepAlives    atomic.Int32
	lastKeepTTL   atomic.Int32
	lastCreateTTL atomic.Int32
	lastStartTTL  atomic.Int32
	keepAliveErr  atomic.Pointer[error]
	mostTTL       atomic.Int32 // that the plan allows, if any
	via           string       // the address to reach its machines at, if not their own
	// look is what the provider says of a machine that starts.
	look func() (protocol.SandboxInstance, error)
}

func (a *gatedBoat) Get(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	if a.look != nil {
		return a.look()
	}
	return a.mockSandboxAdapter.Get(ctx, creds, id)
}

func (a *gatedBoat) Create(ctx context.Context, creds map[string]string, params protocol.SandboxCreateParams) (protocol.SandboxInstance, error) {
	a.lastCreateTTL.Store(int32(params.TTLSeconds))
	return a.mockSandboxAdapter.Create(ctx, creds, params)
}

func (a *gatedBoat) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (sandbox.EndpointInfo, error) {
	ep, err := a.mockSandboxAdapter.Endpoint(ctx, creds, id, port)
	if a.via != "" && err == nil {
		own := strings.TrimPrefix(ep.HTTPURL, "http://")
		ep.HTTPURL, ep.WSURL = strings.Replace(ep.HTTPURL, own, a.via, 1), strings.Replace(ep.WSURL, own, a.via, 1)
	}
	return ep, err
}

func (a *gatedBoat) KeepAlive(_ context.Context, _ map[string]string, _ string, ttlSeconds int) error {
	a.keepAlives.Add(1)
	a.lastKeepTTL.Store(int32(ttlSeconds))
	if p := a.keepAliveErr.Load(); p != nil {
		return *p
	}
	if most := a.mostTTL.Load(); most > 0 && ttlSeconds > int(most) {
		return &sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: http.StatusForbidden, Message: "not during the free trial"}
	}
	return nil
}

func (a *gatedBoat) StartWithTTL(ctx context.Context, creds map[string]string, id string, ttlSeconds int) (protocol.SandboxInstance, bool, error) {
	a.lastStartTTL.Store(int32(ttlSeconds))
	inst, err := a.Start(ctx, creds, id)
	return inst, err == nil, err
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
	inst, err := a.mockSandboxAdapter.Start(ctx, creds, id)
	if a.look != nil {
		inst.State = sandbox.StateStarting
	}
	return inst, err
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
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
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
	// The hub answers at once and delivers the message when the machine is awake.
	send := func(tid string) {
		t.Helper()
		res, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: tid, Text: "hello " + tid, ProviderID: "mock", ModelID: "mock-model"})
		if err != nil || res.Queued == nil || res.Queued.Mode != protocol.QueuedMessageModeWaiting {
			t.Fatalf("send to a sleeping machine: %+v %v", res, err)
		}
	}
	waiting := func(tid string) []protocol.QueuedMessage {
		t.Helper()
		res, err := cli.MessageQueueList(ctx, tid)
		if err != nil {
			t.Fatal(err)
		}
		return res.Items
	}
	awaitWake := func() {
		t.Helper()
		select {
		case <-boat.starting:
		case <-ctx.Done():
			t.Fatal("no wake attempt")
		}
	}

	// Boat started archiving before our next status check. Even an apparently
	// live socket must not be used to send into the disappearing machine.
	hub.SetWaitingPauses()
	boat.setState(id, sandbox.StateStopping)
	send(one)
	awaitWake()
	if h := host(); h.Status != protocol.HostStatusConnecting || h.Sandbox.SandboxState != sandbox.StateStopping {
		t.Fatalf("expected wake in progress: %+v", h)
	}
	assertVisible()
	boat.finish <- errors.New("resume refused")
	waitUntil(t, "the reason", func() bool { return waiting(one)[0].Error != "" })
	if q := waiting(one); len(q) != 1 || !strings.Contains(q[0].Error, "could not be reached") {
		t.Fatalf("expected a plain reason, got %+v", q)
	}
	if err := cli.Call(ctx, protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{ThreadID: one, ItemID: waiting(one)[0].ID}, nil); err != nil {
		t.Fatal(err)
	}
	if h := host(); h.Status != protocol.HostStatusError || h.LastError != "The machine could not be reached." {
		t.Fatalf("expected a plain reason, got %+v", h)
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
	assertPassive(cli.ThreadGet(readCtx, one))
	assertPassive(cli.ThreadChildren(readCtx, one))
	assertPassive(cli.ArtifactList(readCtx, protocol.ArtifactListParams{ThreadID: one}))
	assertPassive(cli.RequestList(readCtx, protocol.RequestListParams{ThreadID: one}))
	assertPassive(cli.ProviderRateLimits(readCtx, protocol.ProviderRateLimitsParams{HostID: hostID}))
	assertPassive(nil, cli.Call(readCtx, protocol.MethodGitDiff, protocol.GitDiffParams{HostID: hostID, Path: "/project"}, nil))
	assertPassive(nil, cli.Call(readCtx, protocol.MethodFSList, protocol.FSListParams{HostID: hostID, RootPath: "/project"}, nil))
	// Two independent messages share a single resume and bootstrap.
	send(one)
	awaitWake()
	send(two)
	boat.finish <- nil
	waitUntil(t, "the messages to be delivered", func() bool { return len(waiting(one))+len(waiting(two)) == 0 })
	if len(boat.starting) != 0 {
		t.Fatal("duplicate resume")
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

// awaitPeerEvents returns once the hub has taken in every event the sandbox's
// daemon published before the call: events arrive in order, so it publishes one
// that is no activity and waits for that.
func awaitPeerEvents(t *testing.T, ctx context.Context, hub *client.Client, peer *server.Server, hostID string) {
	t.Helper()
	stream, err := hub.SubscribeEvents(ctx, protocol.SubscribeEventsParams{HostID: hostID, Tables: []string{protocol.TableTags}})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Cancel()
	// The hub answers this only once the subscription is registered.
	if _, err := hub.DaemonInfo(ctx); err != nil {
		t.Fatal(err)
	}
	const marker = "peer-events-marker"
	peer.Engine().EmitHint(ctx, protocol.TableTags, protocol.HintUpdate, marker, protocol.HintScopes{})
	for {
		var ev protocol.RealtimeEvent
		if ok, err := stream.NextContext(ctx, &ev); err != nil || !ok {
			t.Fatalf("waiting for the sandbox's events: ok=%v err=%v", ok, err)
		}
		if ev.Hint != nil && ev.Hint.EntityID == marker {
			return
		}
	}
}

func TestBoatIdleKeepAliveRenewsOncePerExplicitActivity(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // only a hang guard
	defer cancel()
	peer := startTestServer(t)
	boat := &gatedBoat{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
		starting:           make(chan struct{}, 4),
		finish:             make(chan error, 4),
	}
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_keepalive_once")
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
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)

	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "idle-check"})
	if err != nil || created.Host == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	if got := boat.lastCreateTTL.Load(); got != 300 {
		t.Fatalf("expected default Boat create TTL=300s (5 min), got %d", got)
	}
	hostID := created.Host.ID
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID: hostID, WorktreeMode: "scratch", Title: "idle", ProviderID: "mock", ModelID: "mock-model", PermissionMode: protocol.PermissionSupervised,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The sandbox's events about the new thread count as activity too, so have
	// the hub take them in before the first reap.
	awaitPeerEvents(t, ctx, cli, peer, hostID)

	// First reap renews once for the create/thread activity; subsequent idle
	// passes must not keep pushing the archive deadline out.
	now := time.Now().UTC()
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(30*time.Second))
	if got := boat.keepAlives.Load(); got != 1 {
		t.Fatalf("expected 1 KeepAlive renewal after activity, got %d", got)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(60*time.Second))
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(90*time.Second))
	if got := boat.keepAlives.Load(); got != 1 {
		t.Fatalf("idle reap passes should not re-extend Boat TTL, got %d KeepAlive calls", got)
	}

	// Passive read RPCs (like clicking/viewing the thread or Overview PR autopilot)
	// must not extend TTL either.
	if _, err := cli.ThreadGet(ctx, th.ID); err != nil {
		t.Fatalf("ThreadGet: %v", err)
	}
	var ap protocol.PRAutopilot
	if err := cli.Call(ctx, protocol.MethodPRAutopilotGet, protocol.PRAutopilotParams{ThreadID: th.ID}, &ap); err != nil {
		t.Fatalf("PRAutopilotGet: %v", err)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(120*time.Second))
	if got := boat.keepAlives.Load(); got != 1 {
		t.Fatalf("passive reads must not trigger Boat KeepAlive, got %d calls", got)
	}

	// Raising Sandbox auto-sleep to 15 min extends Boat TTL to 900s on the next pass.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":15}`)}); err != nil {
		t.Fatalf("SettingsUpdate(15): %v", err)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(150*time.Second))
	if got, ttl := boat.keepAlives.Load(), boat.lastKeepTTL.Load(); got != 2 || ttl != 900 {
		t.Fatalf("expected 15-min setting to renew Boat TTL to 900s (calls=2), got calls=%d ttl=%d", got, ttl)
	}

	// Disabling Sandbox auto-sleep (0) keeps Boat awake past 15 min without stopping it.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":0}`)}); err != nil {
		t.Fatalf("SettingsUpdate(0): %v", err)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(20*time.Minute))
	if boat.stopCalls.Load() != 0 {
		t.Fatalf("expected no stop when sandboxAutoSleepMinutes=0, got %d", boat.stopCalls.Load())
	}
	if got := boat.keepAlives.Load(); got != 3 {
		t.Fatalf("expected periodic keepalive when sandboxAutoSleepMinutes=0, got %d calls", got)
	}

	// Re-enabling 5 min auto-sleep causes the idle Boat VM to sleep cleanly once past 5 min.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":5}`)}); err != nil {
		t.Fatalf("SettingsUpdate(5): %v", err)
	}
	hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(30*time.Minute))
	if boat.stopCalls.Load() != 1 {
		t.Fatalf("expected idle Boat VM to sleep when past 5-min setting, got stopCalls=%d", boat.stopCalls.Load())
	}

	// S22: Viewing a sleeping Boat thread (Overview PR Autopilot read) must refuse without waking it.
	if err := cli.Call(ctx, protocol.MethodPRAutopilotGet, protocol.PRAutopilotParams{ThreadID: th.ID}, &ap); err == nil {
		t.Fatalf("expected PRAutopilotGet on sleeping Boat VM to fail without waking")
	}
	if len(boat.starting) != 0 {
		t.Fatalf("passive PRAutopilotGet must not wake sleeping Boat VM")
	}

	// Agent-scoped ThreadUpdate permission check on a sleeping Boat VM must wake it first
	// and pass the effective TTL (300s for 5-min global pref) into resume.
	// The agent may do as much as any thread, so it isn't refused for what the VM's may do.
	own, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "asks", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-model", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	agentCli := newAgentClient(t, hub, own.ID)
	mode := protocol.PermissionSupervised
	boat.finish <- nil
	if _, err := agentCli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode}); err != nil {
		t.Fatalf("agent ThreadUpdate on sleeping Boat VM failed: %v", err)
	}
	select {
	case <-boat.starting:
	default:
		t.Fatalf("expected agent ThreadUpdate to wake sleeping Boat VM")
	}
	if got := boat.lastStartTTL.Load(); got != 300 {
		t.Fatalf("expected wake to pass effective TTL=300s into StartWithTTL, got %d", got)
	}

	// Sending a message on a running Boat VM when its TTL needs renewal (e.g. after raising
	// the configured timeout) must renew before forwarding. If KeepAlive fails while Boat is
	// still reported running, prepareMessageHost must refuse with a retryable error.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":15}`)}); err != nil {
		t.Fatalf("SettingsUpdate(15) before send: %v", err)
	}
	kaFail := errors.New("boat api transient 503")
	boat.keepAliveErr.Store(&kaFail)
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID, Text: "should fail pre-send renew", ProviderID: "mock", ModelID: "mock-model",
	}); err == nil {
		t.Fatalf("expected MessageSend to fail when pre-send Boat KeepAlive fails")
	}
	boat.keepAliveErr.Store(nil)

	beforeSend := boat.keepAlives.Load()
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID, Text: "renew before send", ProviderID: "mock", ModelID: "mock-model",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}
	if got, ttl := boat.keepAlives.Load(), boat.lastKeepTTL.Load(); got <= beforeSend || ttl != 7200 {
		t.Fatalf("expected prepareMessageHost to renew Boat TTL to 7200s before send (before=%d, after=%d, ttl=%d)", beforeSend, got, ttl)
	}
	// Wait for the mock run on peer to finish before restarting hub so post-restart
	// renewal assertions observe an idle peer regardless of CI scheduling delay.
	for {
		cur, gerr := cli.ThreadGet(ctx, th.ID)
		if gerr == nil && cur != nil && cur.Status == protocol.ThreadStatusIdle && strings.TrimSpace(cur.ActiveRunID) == "" {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("timed out waiting for peer run to settle before hub restart: cur=%+v err=%v", cur, gerr)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// After a hub restart (empty in-memory renewal map), raising Sandbox auto-sleep
	// from 15 min to 60 min must still renew the running Boat VM once with 3600s.
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	hub2, err := server.New(server.Config{
		DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: sandbox.NewRegistry(creds, boat), NovadBinaryPath: stubNovadBinary(t),
		SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub2.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub2.Shutdown(context.Background()) })
	cli2 := newConnectedClient(t, hub2, hub2.Tokens().Full, protocol.ScopeFull)
	beforeRaise := boat.keepAlives.Load()
	if _, err := cli2.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":60}`)}); err != nil {
		t.Fatalf("SettingsUpdate(60): %v", err)
	}
	hub2.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(30*time.Second))
	if got, ttl := boat.keepAlives.Load(), boat.lastKeepTTL.Load(); got != beforeRaise+1 || ttl != 3600 {
		t.Fatalf("expected post-restart setting raise to renew Boat TTL to 3600s once, got delta=%d ttl=%d", got-beforeRaise, ttl)
	}
	hub2.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(60*time.Second))
	if got := boat.keepAlives.Load(); got != beforeRaise+1 {
		t.Fatalf("expected no duplicate post-restart renewal, got delta=%d", got-beforeRaise)
	}

	// Explicit Boat AutoStopIdleMs override (60 min) must drive create TTL even when global pref is 5 min.
	if _, err := cli2.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":5}`)}); err != nil {
		t.Fatalf("SettingsUpdate(5): %v", err)
	}
	// It is a machine of its own, with its own threads: on a shared peer, the hub
	// could send this thread's messages to either sandbox.
	boat.mu.Lock()
	boat.targetServers = []*server.Server{startTestServer(t)}
	boat.mu.Unlock()
	explicitSB, err := cli2.SandboxCreate(ctx, protocol.SandboxCreateParams{
		ProviderID:     protocol.SandboxProviderBoat,
		Name:           "explicit-60m",
		AutoStopIdleMs: 60 * 60 * 1000,
	})
	if err != nil || explicitSB.Host == nil {
		t.Fatalf("explicit SandboxCreate: %+v %v", explicitSB, err)
	}
	if got := boat.lastCreateTTL.Load(); got != 3600 {
		t.Fatalf("expected explicit 60-min override to create Boat with ttlSeconds=3600, got %d", got)
	}
	// S13: Stopping and resuming the explicit 60-min Boat VM must pass 3600s directly into StartWithTTL.
	if _, err := cli2.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: explicitSB.Sandbox.ID}); err != nil {
		t.Fatalf("explicit SandboxStop: %v", err)
	}
	boat.finish <- nil
	if _, err := cli2.SandboxStart(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: explicitSB.Sandbox.ID}); err != nil {
		t.Fatalf("explicit SandboxStart: %v", err)
	}
	select {
	case <-boat.starting:
	default:
		t.Fatalf("expected explicit SandboxStart to invoke StartWithTTL")
	}
	if got := boat.lastStartTTL.Load(); got != 3600 {
		t.Fatalf("expected explicit 60-min resume to pass ttlSeconds=3600, got %d", got)
	}

	// S25: Switching Sandbox auto-sleep to Off mid-pass (after initial probe) must abort the stop.
	stopsBefore := boat.stopCalls.Load()
	prefErrCh := make(chan error, 1)
	var fired atomic.Bool
	hub2.SetBeforeIdleStopForTest(func(targetHostID string) {
		if targetHostID != hostID || !fired.CompareAndSwap(false, true) {
			return
		}
		_, perr := cli2.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":0}`)})
		prefErrCh <- perr
	})
	hub2.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(10*time.Minute))
	hub2.SetBeforeIdleStopForTest(nil)
	if !fired.Load() {
		t.Fatalf("expected idle reaper to reach pre-stop hook for S25 check")
	}
	if perr := <-prefErrCh; perr != nil {
		t.Fatalf("SettingsUpdate(0) during reaper failed: %v", perr)
	}
	if got := boat.stopCalls.Load(); got != stopsBefore {
		t.Fatalf("reaper must abort stop when Sandbox auto-sleep is switched to Off mid-pass (before=%d, after=%d)", stopsBefore, got)
	}

	// S17: A message arriving right after the reaper's idle snapshot and before
	// sleepSandboxHostIfIdle acquires the host lock must abort the stop cleanly.
	if _, err := cli2.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"sandboxAutoSleepMinutes":5}`)}); err != nil {
		t.Fatalf("SettingsUpdate(5) before S17: %v", err)
	}
	stopsBefore = boat.stopCalls.Load()
	sendErrCh := make(chan error, 1)
	fired.Store(false)
	hub2.SetBeforeIdleStopForTest(func(targetHostID string) {
		if targetHostID != hostID || !fired.CompareAndSwap(false, true) {
			return
		}
		_, serr := cli2.MessageSend(ctx, protocol.MessageSendParams{
			ThreadID: th.ID, Text: "race against reaper", ProviderID: "mock", ModelID: "mock-model",
		})
		sendErrCh <- serr
	})
	hub2.ReapIdleSandboxesOnceForTest(ctx, time.Now().UTC().Add(20*time.Minute))
	hub2.SetBeforeIdleStopForTest(nil)
	if !fired.Load() {
		t.Fatalf("expected idle reaper to reach pre-stop hook for %s", hostID)
	}
	if serr := <-sendErrCh; serr != nil {
		t.Fatalf("MessageSend racing with idle reaper failed: %v", serr)
	}
	if got := boat.stopCalls.Load(); got != stopsBefore {
		t.Fatalf("reaper must abort stop when a message arrived after idle snapshot (before=%d, after=%d)", stopsBefore, got)
	}
}

// A thread that waits for its background work keeps its sandbox awake, until
// that work has run for so long that it may never end.
func TestBoatStaysAwakeForBackgroundWork(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // only a hang guard
	defer cancel()
	left := func(age time.Duration) provider.MockTurnScript {
		return provider.MockTurnScript{TextChunks: []string{"ok"}, Background: []provider.BackgroundWork{{Name: "suite", Started: time.Now().Add(-age)}}}
	}
	peer, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true, DisableCLIUpdateChecker: true,
		Registry: provider.NewRegistry(provider.NewMockAdapter(left(0), left(3*time.Hour))),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Shutdown(context.Background()) })
	boat := &gatedBoat{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
		starting:           make(chan struct{}, 4),
		finish:             make(chan error, 4),
	}
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_background_work")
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
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "background"})
	if err != nil || created.Host == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID: created.Host.ID, WorktreeMode: "scratch", Title: "suite", ProviderID: "mock", ModelID: "mock-model", PermissionMode: protocol.PermissionSupervised,
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(want protocol.ThreadStatus) {
		t.Helper()
		if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "go", ProviderID: "mock", ModelID: "mock-model"}); err != nil {
			t.Fatal(err)
		}
		for {
			got, err := cli.ThreadGet(ctx, th.ID)
			if err != nil {
				t.Fatalf("waiting for status %q: %v", want, err)
			}
			if got.Status == want && got.ActiveRunID == "" {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		awaitPeerEvents(t, ctx, cli, peer, created.Host.ID)
	}
	at := time.Now().UTC()
	renewals := func(passes int) int32 {
		before := boat.keepAlives.Load()
		for range passes {
			at = at.Add(30 * time.Second)
			hub.ReapIdleSandboxesOnceForTest(ctx, at)
		}
		return boat.keepAlives.Load() - before
	}

	send(protocol.ThreadStatusBackground)
	if got := renewals(4); got != 4 {
		t.Errorf("%d of 4 passes renewed the sandbox while the work runs", got)
	}
	at = at.Add(time.Hour)
	if renewals(1); boat.stopCalls.Load() != 0 {
		t.Error("the sandbox was put to sleep while the work runs")
	}
	send(protocol.ThreadStatusIdle)
	renewals(1) // for the message
	if got := renewals(4); got != 0 {
		t.Errorf("%d of 4 passes renewed the sandbox for work past its limit", got)
	}
}

// A machine that works can go on for two hours without the hub. An idle one
// keeps the user's time, and a longer time of the user's counts for both.
func TestBoatThatWorksOutlivesTheHub(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // only a hang guard
	defer cancel()
	peer, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true, DisableCLIUpdateChecker: true,
		Registry: provider.NewRegistry(provider.NewMockAdapter(slices.Repeat([]provider.MockTurnScript{{TextChunks: []string{"working"}, WaitUntilStopped: true}}, 4)...)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Shutdown(context.Background()) })
	boat := &gatedBoat{
		mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer),
		starting:           make(chan struct{}, 4),
		finish:             make(chan error, 4),
	}
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_outlives_hub")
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
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "worker"})
	if err != nil || created.Host == nil {
		t.Fatalf("create: %+v %v", created, err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID: created.Host.ID, WorktreeMode: "scratch", Title: "work", ProviderID: "mock", ModelID: "mock-model", PermissionMode: protocol.PermissionSupervised,
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func() {
		t.Helper()
		if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
			t.Fatal(err)
		}
		eventually(t, 20*time.Second, func() bool {
			return peer.Engine().ActiveRunCount() == 1
		}, "the run did not start")
	}
	stop := func() {
		t.Helper()
		events := peer.Engine().Hub().Subscribe(orchestrator.EventFilter{ThreadID: th.ID})
		defer events.Close()
		if _, err := cli.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
			t.Fatal(err)
		}
		// The run no longer counts as active before its end is saved. Until then
		// the hub rightly doesn't stop the machine. The thread's hint after the
		// run's end is the last that comes of it.
		for run, ended := "", false; !ended; {
			select {
			case ev := <-events.Events():
				if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaRunEnd {
					run = ev.Delta.RunID
				}
				ended = run != "" && ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.Scopes.RunID == run
			case <-ctx.Done():
				t.Fatal("the run did not end")
			}
		}
		awaitPeerEvents(t, ctx, cli, peer, created.Host.ID)
	}
	sleepAfter := func(minutes int) {
		t.Helper()
		if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(fmt.Sprintf(`{"sandboxAutoSleepMinutes":%d}`, minutes))}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	// renewed is the time that the machine got in one pass, or 0.
	renewed := func(after time.Duration) int32 {
		boat.lastKeepTTL.Store(0)
		hub.ReapIdleSandboxesOnceForTest(ctx, now.Add(after))
		return boat.lastKeepTTL.Load()
	}

	send()
	if got := boat.lastKeepTTL.Load(); got != 7200 {
		t.Errorf("a message gave the machine %d s", got)
	}
	if got := renewed(30 * time.Second); got != 7200 {
		t.Errorf("a run gave the machine %d s", got)
	}
	sleepAfter(180)
	if got := renewed(time.Minute); got != 10800 {
		t.Errorf("with 3 hours set, a run gave the machine %d s", got)
	}
	sleepAfter(5)

	// Only a refusal is worth a second try with less.
	slow := context.DeadlineExceeded
	boat.keepAliveErr.Store(&slow)
	if got := renewed(70 * time.Second); got != 7200 {
		t.Errorf("after no answer the hub asked for %d s", got)
	}
	boat.keepAliveErr.Store(nil)

	// The free trial may refuse two hours. The work goes on as before then.
	boat.mostTTL.Store(300)
	if got := renewed(90 * time.Second); got != 300 {
		t.Errorf("after a refusal the machine got %d s", got)
	}
	stop()
	send()
	boat.mostTTL.Store(0)

	// Without work it gets no more time, and the hub stops it as before.
	stop()
	renewed(2 * time.Minute) // for the stop just now
	if got := renewed(150 * time.Second); got != 0 {
		t.Errorf("an idle machine got %d s", got)
	}
	if renewed(4 * time.Minute); boat.stopCalls.Load() != 0 {
		t.Error("stopped before its time")
	}
	if renewed(10 * time.Minute); boat.stopCalls.Load() != 1 {
		t.Errorf("stopped %d times after 10 idle minutes", boat.stopCalls.Load())
	}

	// A message that wakes it gives it the time, too.
	boat.finish <- nil
	boat.lastKeepTTL.Store(0)
	send()
	if start, got := boat.lastStartTTL.Load(), boat.lastKeepTTL.Load(); start != 300 || got != 7200 {
		t.Errorf("woken with %d s, then got %d s", start, got)
	}

	// If Boat fails right then, the message goes all the same, and the next
	// pass sees the run.
	stop()
	renewed(11 * time.Minute)
	if renewed(30 * time.Minute); boat.stopCalls.Load() != 2 {
		t.Fatalf("stopped %d times", boat.stopCalls.Load())
	}
	boat.keepAliveErr.Store(&slow)
	boat.finish <- nil
	send()
	boat.keepAliveErr.Store(nil)
	if got := renewed(31 * time.Minute); got != 7200 {
		t.Errorf("the next pass gave the machine %d s", got)
	}
}

// Machines that are slow to answer don't keep others from their time.
func TestBoatsAreRenewedAtOnce(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const machines = 30
	asked, answer := make(chan struct{}, machines), make(chan struct{})
	box := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		select {
		case <-answer:
			_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "box", ActiveRuns: 1})
		case <-r.Context().Done():
		}
	}))
	defer box.Close()
	boat := &gatedBoat{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, nil)}
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_at_once")
	hub, err := server.New(server.Config{
		DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: sandbox.NewRegistry(creds, boat), SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	for i := range machines {
		id := fmt.Sprintf("boat-%d", i)
		if _, err := hub.Store().UpsertHost(ctx, protocol.Host{
			ID: id, Name: id, Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportSandbox, Enabled: true, HTTPURL: box.URL,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: id, SandboxState: sandbox.StateRunning, Managed: true},
		}); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan struct{})
	go func() { hub.RenewBoatsForTest(ctx, time.Now().UTC()); close(done) }()
	for i := range machines {
		select {
		case <-asked:
		case <-done:
			t.Fatalf("the pass asked only %d machines", i)
		}
	}
	close(answer)
	<-done
	if got := boat.keepAlives.Load(); got != machines {
		t.Errorf("%d of %d renewed", got, machines)
	}
}
