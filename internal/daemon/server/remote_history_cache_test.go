package server_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestBoatSleepingHistoryCachedOnHubWithoutWake(t *testing.T) {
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
	seedMockBoatOAuth(t, creds, "boat_history_cache")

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
	created, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "hist-vm"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", created, err)
	}
	sbID, hostID := created.Sandbox.ID, created.Host.ID

	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		HostID:       hostID,
		WorktreeMode: "scratch",
		Title:        "Persisted VM Chat",
		ProviderID:   "mock",
		ModelID:      "mock-model",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	// Send a turn on the VM while awake, wait for the assistant reply to land in peer store.
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       "Remember this while sleeping",
		ProviderID: "mock",
		ModelID:    "mock-model",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		list, lerr := peer.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 20})
		if lerr == nil && len(list.Messages) >= 2 && list.Messages[len(list.Messages)-1].Status != "streaming" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Spawn a subagent child directly on the VM and NEVER call ThreadChildren while awake.
	// Sleep snapshot must include subagents so ThreadChildren works after sleep without waking Boat.
	child, err := peer.Store().CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:           protocol.ThreadKindSubagent,
		ParentThreadID: th.ID,
		Title:          "Sleeping Subagent",
		ProviderID:     "mock",
		ModelID:        "mock-model",
	})
	if err != nil {
		t.Fatalf("CreateThread child on peer: %v", err)
	}

	// Sleep the VM via SandboxStop WITHOUT ever calling cli.MessageList or ThreadChildren beforehand —
	// pre-sleep snapshot must capture the thread history into the hub's SQLite store.
	if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: sbID, HostID: hostID}); err != nil {
		t.Fatalf("SandboxStop: %v", err)
	}

	// 1. ThreadGet, ThreadChildren, SearchGlobal (global & host-scoped), and MessageList
	//    (CacheOnly, normal, and SinceSeq) all serve from the hub's normalized SQLite replica WITHOUT waking Boat.
	gotThread, err := cli.ThreadGet(ctx, th.ID)
	if err != nil || gotThread == nil || gotThread.ID != th.ID || gotThread.Title != "Persisted VM Chat" {
		t.Fatalf("ThreadGet while sleeping: %+v err=%v", gotThread, err)
	}
	gotChildren, err := cli.ThreadChildren(ctx, th.ID)
	if err != nil || gotChildren == nil || len(gotChildren.Children) != 1 || gotChildren.Children[0].ID != child.ID {
		t.Fatalf("ThreadChildren while sleeping: %+v err=%v", gotChildren, err)
	}
	searchRes, err := cli.SearchGlobal(ctx, protocol.SearchGlobalParams{Query: "Remember this while sleeping"})
	if err != nil || len(searchRes.Threads) == 0 || searchRes.Threads[0].ID != th.ID {
		t.Fatalf("SearchGlobal while sleeping: %+v err=%v", searchRes, err)
	}
	scopedSearch, err := cli.SearchGlobal(ctx, protocol.SearchGlobalParams{HostID: hostID, Query: "Remember this while sleeping"})
	if err != nil || len(scopedSearch.Threads) != 1 || scopedSearch.Threads[0].ID != th.ID {
		t.Fatalf("Host-scoped SearchGlobal while sleeping: %+v err=%v", scopedSearch, err)
	}
	var lastHighSeq int64
	for _, cacheOnly := range []bool{true, false} {
		got, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50, CacheOnly: cacheOnly})
		if err != nil {
			t.Fatalf("MessageList(cacheOnly=%v) while sleeping: %v", cacheOnly, err)
		}
		if !got.Cached || len(got.Messages) < 2 || got.Messages[0].Text != "Remember this while sleeping" {
			t.Fatalf("MessageList(cacheOnly=%v) = %+v, want cached history", cacheOnly, got)
		}
		lastHighSeq = got.HighSeq
		if len(boat.starting) != 0 {
			t.Fatalf("MessageList(cacheOnly=%v) unexpectedly woke sleeping Boat VM", cacheOnly)
		}
	}
	if lastHighSeq > 0 {
		inc, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50, SinceSeq: lastHighSeq})
		if err != nil || !inc.Unchanged || !inc.Cached || len(inc.Messages) != 0 {
			t.Fatalf("MessageList(SinceSeq=%d) while sleeping = (%+v, %v)", lastHighSeq, inc, err)
		}
	}
	if len(boat.starting) != 0 {
		t.Fatalf("sleeping reads unexpectedly woke Boat VM")
	}

	// 2. Restart the hub completely and confirm history is still served from hub SQLite without waking Boat.
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatalf("hub.Shutdown: %v", err)
	}
	hub, cli = startHub()

	gotAfterRestart, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("MessageList after hub restart: %v", err)
	}
	if !gotAfterRestart.Cached || len(gotAfterRestart.Messages) < 2 || gotAfterRestart.Messages[0].Text != "Remember this while sleeping" {
		t.Fatalf("MessageList after hub restart = %+v, want cached history", gotAfterRestart)
	}
	if len(boat.starting) != 0 {
		t.Fatalf("MessageList after restart unexpectedly woke sleeping Boat VM")
	}

	// 3. Deleting the sleeping sandbox warns that newer messages may be lost, and
	// the hub's copy of its chats outlives it.
	del := protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: sbID, HostID: hostID, Confirm: true}
	_, err = cli.SandboxDelete(ctx, del)
	if ask := protocol.SandboxDeletesToConfirm(err); len(ask) != 1 || ask[0].Copy != protocol.SandboxCopyAsleep {
		t.Fatalf("SandboxDelete of a sleeping sandbox = %v, want a warning", err)
	}
	del.Agreed = protocol.SandboxDeletesToConfirm(err)[0].AgreeID()
	if _, err := cli.SandboxDelete(ctx, del); err != nil {
		t.Fatalf("SandboxDelete: %v", err)
	}
	if len(boat.starting) != 0 {
		t.Fatalf("SandboxDelete unexpectedly woke Boat VM")
	}
	kept, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil || len(kept.Messages) < 2 || kept.Messages[0].Text != "Remember this while sleeping" {
		t.Fatalf("MessageList after SandboxDelete = %+v %v, want the kept history", kept, err)
	}

	// 4. Removing what is kept from the machine clears it from hub SQLite.
	if _, err := cli.HostForgetDeleted(ctx, hostID); err != nil {
		t.Fatalf("HostForgetDeleted: %v", err)
	}
	if _, ok, err := hub.Store().GetRemoteThreadHistoryCache(ctx, protocol.MessageListParams{ThreadID: th.ID}); err != nil || ok {
		t.Fatalf("expected hub cache deleted after HostForgetDeleted, got ok=%v err=%v", ok, err)
	}
}

// The hub's copy has no gap that it doesn't know: a short read leaves it as it
// is, and messages missing after a long absence are copied before the machine
// sleeps.
func TestCopyOfALongChatIsWhole(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	e := newRemoteAttachmentEnv(t)
	th := e.createThread(t, "Start")
	base := time.Now().UTC().Add(time.Minute)
	n := 0
	add := func(count int) {
		t.Helper()
		for range count {
			n++
			if _, err := e.peer.Store().CreateMessage(ctx, protocol.Message{ID: fmt.Sprintf("m%03d", n), ThreadID: th.ID, Role: protocol.RoleAssistant, Text: "x", CreatedAt: base.Add(time.Duration(n) * time.Second)}); err != nil {
				t.Fatal(err)
			}
		}
		title := fmt.Sprint("With ", n) // a change with an event, so that it isn't "unchanged"
		if _, err := e.cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: &title}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p protocol.MessageListParams) *protocol.MessageListResult {
		t.Helper()
		p.ThreadID = th.ID
		res, err := e.cli.MessageList(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	// whole fails unless the copy has all messages up to its newest one, or says
	// where it hasn't.
	whole := func(when string) int {
		t.Helper()
		got, last, before := 0, -1, ""
		for {
			page := read(protocol.MessageListParams{CacheOnly: true, Limit: 200, BeforeID: before})
			for i := len(page.Messages) - 1; i >= 0; i-- {
				var k int
				if _, err := fmt.Sscanf(page.Messages[i].ID, "m%d", &k); err != nil {
					continue
				}
				if last > 0 && k != last-1 {
					t.Errorf("%s: m%03d comes right before m%03d", when, k, last)
				}
				got, last = got+1, k
			}
			if !page.HasMore || len(page.Messages) == 0 {
				return got
			}
			before = page.Messages[0].ID
		}
	}

	add(30)
	read(protocol.MessageListParams{Limit: 200})
	whole("after the first read")
	add(230)
	if got := read(protocol.MessageListParams{Limit: 20}); len(got.Messages) != 20 {
		t.Fatalf("%d messages, want 20", len(got.Messages))
	}
	whole("after a short read")
	read(protocol.MessageListParams{Limit: 200})
	if got := read(protocol.MessageListParams{CacheOnly: true, Limit: 200}); len(got.Messages) != 200 || !got.HasMore {
		t.Errorf("the copy's page has %d messages, more: %v", len(got.Messages), got.HasMore)
	}

	sandboxes, err := e.cli.SandboxList(ctx, protocol.SandboxListParams{})
	if err != nil || len(sandboxes.Sandboxes) != 1 {
		t.Fatalf("%+v %v", sandboxes, err)
	}
	if _, err := e.cli.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: sandboxes.Sandboxes[0].ID, HostID: e.hostID}); err != nil {
		t.Fatal(err)
	}
	if got := whole("asleep"); got != n {
		t.Errorf("the copy has %d messages once the machine sleeps, want %d", got, n)
	}
}
