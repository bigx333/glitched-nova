package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

const closeMethod = "sandbox.closeForDelete"

func TestSandboxClosedThroughRestartAndTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	cfg := server.Config{DataDir: dir, Registry: provider.NewRegistry(provider.NewMockAdapter()), SandboxGitHub: captaintest.InSandbox(t)}
	start := func() *server.Server {
		box, err := server.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := box.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = box.Shutdown(context.Background()) })
		return box
	}
	box := start()
	cli := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	p := protocol.ThreadCreateParams{Title: "Keep", WorktreeMode: "scratch"}
	th, err := cli.ThreadCreate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	call := func(action, token string) error {
		return cli.Call(ctx, closeMethod, map[string]string{"action": action, "token": token}, nil)
	}
	if err := call("close", "one"); err != nil {
		t.Fatal(err)
	}
	closed := func() {
		if _, err := cli.ThreadGet(ctx, th.ID); err != nil {
			t.Fatalf("final read: %v", err)
		}
		for _, method := range []string{protocol.MethodThreadCreate, protocol.MethodTerminalWrite, protocol.MethodMessageSend, "future.write"} {
			if err := cli.Call(ctx, method, p, nil); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
				t.Fatalf("%s: %v", method, err)
			}
		}
	}
	closed()
	if err := call("open", "stale"); err == nil {
		t.Fatal("an earlier caller reopened the sandbox")
	}
	if err := call("submit", "one"); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close()
	if err := box.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "closed.json")
	raw, err := os.ReadFile(path)
	var marker struct {
		Token     string
		Until     time.Time
		Submitted bool
	}
	if err != nil || json.Unmarshal(raw, &marker) != nil || marker.Token != "one" || !marker.Submitted || time.Until(marker.Until) < 29*time.Minute {
		t.Fatalf("closure on disk: %s, %v", raw, err)
	}
	marker.Until = time.Now().Add(2 * time.Second)
	raw, _ = json.Marshal(marker)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	box = start()
	cli = newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	closed()
	eventually(t, 10*time.Second, func() bool { _, err := cli.ThreadCreate(ctx, p); return err == nil }, "did not reopen after the deadline")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("marker after reopening: %v", err)
	}
	if err := call("submit", "one"); err == nil {
		t.Fatal("accepted an expired token")
	}
}

// The daemon must stop the process and settle the turn even if the hub
// disconnects while waiting for the provider. A refusal restarts the work.
func TestSandboxDeleteDisconnectDuringProviderCall(t *testing.T) {
	t.Parallel()
	mock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false, mock)
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	th := h.thread("Queue", 0, func(p *protocol.ThreadCreateParams) { p.ProviderID = provider.MockDriverID; p.ModelID = "mock-sonnet" })
	sent, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "first"})
	if err != nil || sent.Run == nil {
		t.Fatalf("send: %+v %v", sent, err)
	}
	eventually(t, 8*time.Second, func() bool { return len(mock.Sessions()) > 0 && len(mock.Sessions()[0].SentTurns()) > 0 }, "turn did not start")
	q, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "next", Delivery: "queue"})
	if err != nil || q.Queued == nil {
		t.Fatalf("queue: %+v %v", q, err)
	}
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || ask.WorkingThreads != 1 {
		t.Fatalf("preview: %+v %v", ask, err)
	}
	if run, err := h.peer.Store().GetRun(h.ctx, sent.Run.ID); err != nil || run.CompletedAt != nil {
		t.Fatal("the preview stopped the turn")
	}
	check := func() {
		_ = h.hub.Hosts().ConnectedPeerClient(h.hostID).Close()
		if run, err := h.peer.Store().GetRun(h.ctx, sent.Run.ID); err != nil || run.CompletedAt == nil {
			t.Errorf("run still live at deletion: %+v %v", run, err)
		}
		if queue, err := h.peer.Store().ListQueuedMessages(h.ctx, th.ID); err != nil || len(queue) != 1 {
			t.Errorf("queue at deletion: %+v %v", queue, err)
		}
		if err := peer.Call(h.ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: th.ID}, nil); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
			t.Errorf("disconnect reopened the sandbox: %v", err)
		}
	}
	h.adapter.onDelete.Store(&check)
	h.adapter.failDelete.Store(true)
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}); err == nil || !strings.Contains(err.Error(), "provider unavailable") {
		t.Fatalf("expected provider failure: %v", err)
	}
	eventually(t, 15*time.Second, func() bool { return len(mock.Sessions()) > 1 && len(mock.Sessions()[1].SentTurns()) > 0 }, "agent did not resume after provider refusal")
}

func TestSandboxDeleteUnknownOutcomeAcrossHubRestart(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Keep", 1)
	h.adapter.failDelete.Store(true)
	fail := func() { h.adapter.failGet.Store(true) }
	h.adapter.onDelete.Store(&fail)
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err == nil {
		t.Fatal("expected provider failure")
	}
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	stop := func() error {
		return peer.Call(h.ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: th.ID}, nil)
	}
	h.restart()
	if err := stop(); err == nil || !strings.Contains(err.Error(), "closed for deletion") {
		t.Fatalf("reopened without a provider answer: %v", err)
	}
	h.adapter.failGet.Store(false)
	eventually(t, 25*time.Second, func() bool { return stop() == nil }, "hub did not reopen the sandbox after restart")
}

// A late edit can be behind the last message, so neither the thread time
// nor the end of its newest page necessarily changes.
func TestSandboxDeleteRefreshesAnEarlierStreamingReply(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Earlier", 1)
	m := h.reply(th.ID)
	h.say(th.ID, 1, 2)
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil {
		t.Fatal(err)
	}
	p := protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}
	if err = h.changeAfterCopy(protocol.MethodSandboxDelete, p, func() { h.extendReply(m) }); err != nil {
		t.Fatal(err)
	}
	page, err := h.cli.MessageList(h.ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range page.Messages {
		if msg.ID == m.ID && msg.Text == "Once upon a time" {
			return
		}
	}
	t.Fatal("the copy lacks the end of the reply")
}
