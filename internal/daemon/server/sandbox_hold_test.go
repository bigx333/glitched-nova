package server_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestSandboxDeleteHoldsQueuedTurn(t *testing.T) {
	t.Parallel()
	finish := make(chan struct{})
	a := &fakeCLIAdapter{id: provider.MockDriverID, available: true, holdTurnCh: finish}
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false, a)
	th := h.thread("Queue", 0, func(p *protocol.ThreadCreateParams) { p.ProviderID = a.id; p.ModelID = a.id + "-default" })
	if _, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
		t.Fatal(err)
	}
	next, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "next", Delivery: "queue"})
	if err != nil || next.Queued == nil {
		t.Fatalf("queue: %+v, %v", next, err)
	}
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || ask.WorkingThreads != 1 {
		t.Fatalf("preview: %+v, %v", ask, err)
	}
	drained := func() bool {
		q, err := h.peer.Store().ListQueuedMessages(h.ctx, th.ID)
		return err == nil && len(q) == 0
	}
	check := func() {
		close(finish)
		for until := time.Now().Add(time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			if drained() {
				t.Error("queued turn started during provider deletion")
				break
			}
		}
	}
	h.adapter.onDelete.Store(&check)
	h.adapter.failDelete.Store(true)
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}); err == nil {
		t.Fatal("expected provider failure")
	}
	eventually(t, 8*time.Second, drained, "the queue did not resume")
}

func TestSandboxDeleteHoldsStreamingWrite(t *testing.T) {
	t.Parallel()
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	th := h.thread("Streaming", 1)
	m := h.reply(th.ID)
	done := make(chan error, 1)
	check := func() {
		go func() {
			m.Text += " upon a time"
			_, err := h.peer.Store().UpdateMessage(h.ctx, m)
			done <- err
		}()
		select {
		case err := <-done:
			t.Errorf("stream wrote during provider deletion: %v", err)
			done <- err
		case <-time.After(200 * time.Millisecond):
		}
	}
	h.adapter.onDelete.Store(&check)
	h.adapter.failDelete.Store(true)
	if err := h.delete(protocol.MethodSandboxDelete, h.sbID, "confirm"); err == nil {
		t.Fatal("expected provider failure")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the writer did not resume")
	}
}

func TestSandboxDeleteHoldEndsWithConnectionOrTimeout(t *testing.T) {
	for _, disconnect := range []bool{true, false} {
		name := "timeout"
		if disconnect {
			name = "disconnect"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := startTestSandbox(t)
			cli := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
			ctx := t.Context()
			th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "One", WorktreeMode: "scratch"})
			if err != nil {
				t.Fatal(err)
			}
			limit := time.Second
			if disconnect {
				limit = time.Minute
			}
			const method = "sandbox.deleteHold"
			ask := map[string]any{"action": "hold", "token": "for-this-delete", "limit": limit}
			var state struct {
				protocol.ThreadListResult
				Revisions map[string]int64
			}
			if err := cli.Call(ctx, method, ask, &state); err != nil || len(state.Threads) != 1 || state.Revisions[th.ID] == 0 {
				t.Fatalf("hold: %+v, %v", state, err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := box.Store().CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: protocol.RoleUser, Text: "after"})
				done <- err
			}()
			select {
			case err := <-done:
				t.Fatalf("write passed the hold: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			if disconnect {
				_ = cli.Close()
				cli = newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the sandbox stayed blocked")
			}
			ask["action"] = "check"
			if err := cli.Call(ctx, method, ask, nil); err == nil {
				t.Fatal("accepted a stale hold")
			}
		})
	}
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

// An ordinary subagent stop waits for the provider's terminal event. During
// a held deletion its pump cannot deliver that event until the hold ends.
func TestSandboxDeleteWithRunningSubagent(t *testing.T) {
	t.Parallel()
	mock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	h := newSandboxHub(t, protocol.SandboxProviderBoat, true, mock)
	parent := h.thread("Last", 0, func(p *protocol.ThreadCreateParams) { p.ProviderID = provider.MockDriverID })
	peer := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	d, err := peer.SubagentDraft(h.ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Child", Prompt: "wait", ModelID: "mock-sonnet", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.SubagentStart(h.ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementShared}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 8*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) > 0 && len(sessions[0].SentTurns()) > 0
	}, "child did not start")
	p := agreedThreadDelete(t, parent.ID, h.delete(protocol.MethodThreadDelete, parent.ID))
	ctx, cancel := context.WithTimeout(h.ctx, 6*time.Second)
	defer cancel()
	if _, err := h.cli.ThreadDeleteWith(ctx, p); err != nil {
		t.Fatal(err)
	}
	if h.adapter.deleteCalls.Load() != 1 {
		t.Fatal("the sandbox is still there")
	}
}
