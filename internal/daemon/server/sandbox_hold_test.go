package server_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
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
	finish := make(chan struct{})
	a := &fakeCLIAdapter{id: provider.MockDriverID, available: true, holdTurnCh: finish}
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false, a)
	th := h.thread("Streaming", 0, func(p *protocol.ThreadCreateParams) { p.ProviderID = a.id; p.ModelID = a.id + "-default" })
	sent, err := h.cli.MessageSend(h.ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "first"})
	if err != nil || sent.Run == nil {
		t.Fatalf("start: %+v, %v", sent, err)
	}
	ask, err := h.cli.SandboxDeletePreview(h.ctx, protocol.SandboxActionParams{HostID: h.hostID})
	if err != nil || ask.WorkingThreads != 1 {
		t.Fatalf("preview: %+v, %v", ask, err)
	}
	written := func() bool {
		page, err := h.peer.Store().ListMessages(h.ctx, protocol.MessageListParams{ThreadID: th.ID})
		if err != nil {
			t.Error(err)
			return false
		}
		for _, msg := range page.Messages {
			if msg.Text == "done" {
				return true
			}
		}
		return false
	}
	check := func() {
		_ = h.hub.Hosts().ConnectedPeerClient(h.hostID).Close()
		close(finish)
		time.Sleep(300 * time.Millisecond)
		if written() {
			t.Error("stream resumed on disconnect while the provider could still delete the sandbox")
		}
		if run, err := h.peer.Store().GetRun(h.ctx, sent.Run.ID); err != nil || run.CompletedAt != nil {
			t.Errorf("the reservation ended the run: %+v, %v", run, err)
		}
	}
	h.adapter.onDelete.Store(&check)
	h.adapter.failDelete.Store(true)
	if _, err := h.cli.SandboxDelete(h.ctx, protocol.SandboxDeleteParams{HostID: h.hostID, Agreed: ask.AgreeID()}); err == nil {
		t.Fatal("expected provider failure")
	}
	eventually(t, 12*time.Second, func() bool {
		run, err := h.peer.Store().GetRun(h.ctx, sent.Run.ID)
		return err == nil && run.CompletedAt != nil && run.Status == protocol.RunStatusCompleted && written()
	}, "the original session did not finish its reply after reconnect and confirmed provider failure")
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
	stop := func() error { return h.peer.Engine().StopThread(h.ctx, "", protocol.ThreadStopParams{ThreadID: th.ID}) }
	h.restart()
	if err := stop(); err == nil || !strings.Contains(err.Error(), "being deleted") {
		t.Fatalf("reopened without a provider answer: %v", err)
	}
	h.adapter.failGet.Store(false)
	eventually(t, 12*time.Second, func() bool { return stop() == nil }, "hub did not finish the reservation after restart")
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
			stop := func() error {
				return cli.Call(ctx, protocol.MethodThreadStop, protocol.ThreadStopParams{ThreadID: th.ID}, nil)
			}
			if err := stop(); err == nil || !strings.Contains(err.Error(), "being deleted") {
				t.Fatalf("stop passed the reservation: %v", err)
			}
			if disconnect {
				_ = cli.Close()
				cli = newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
			}
			eventually(t, 5*time.Second, func() bool { return stop() == nil }, "the sandbox stayed reserved")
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

func TestDeletionReservationRefusesBeforeLocking(t *testing.T) {
	t.Parallel()
	s := startTestServer(t)
	cli := newConnectedClient(t, s, s.Tokens().Full, protocol.ScopeFull)
	ctx := t.Context()
	create := func() string {
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Chat", WorktreeMode: "scratch"})
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	one, two := create(), create()
	terminal := protocol.TerminalCreateParams{ThreadID: one, Cwd: t.TempDir(), Shell: "/bin/sh"}
	var term protocol.TerminalSession
	if err := cli.Call(ctx, protocol.MethodTerminalCreate, terminal, &term); err != nil {
		t.Fatal(err)
	}
	ask := map[string]any{"action": "hold", "token": "one-only", "ids": []string{one}}
	if err := cli.Call(ctx, "sandbox.deleteHold", ask, nil); err != nil {
		t.Fatal(err)
	}
	defer cli.Call(ctx, "sandbox.deleteHold", map[string]string{"action": "release", "token": "one-only"}, nil)
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := s.Store().CreateMessage(short, protocol.Message{ThreadID: two, Role: protocol.RoleUser, Text: "elsewhere"}); err != nil {
		t.Errorf("another chat was blocked: %v", err)
	}
	unlock, err := s.Engine().LockThread(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	direct := make(chan error, 1)
	go func() { direct <- s.Engine().StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: one}) }()
	select {
	case err := <-direct:
		if err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Errorf("direct Stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Error("direct Stop waited for the lock")
	}
	for method, p := range map[string]any{
		protocol.MethodRequestResolve:     protocol.RequestResolveParams{ID: "approval", ThreadID: one},
		protocol.MethodThreadStop:         protocol.ThreadStopParams{ThreadID: one},
		protocol.MethodMessageSend:        protocol.MessageSendParams{ThreadID: one, Text: "new"},
		protocol.MethodThreadRollback:     protocol.ThreadRollbackParams{ThreadID: one, CheckpointID: "check"},
		protocol.MethodThreadRollbackUndo: protocol.ThreadRollbackUndoParams{ThreadID: one},
		protocol.MethodTerminalCreate:     terminal,
		protocol.MethodTerminalWrite:      protocol.TerminalWriteParams{TerminalID: term.ID, DataBase64: "Cg=="},
	} {
		q, stop := context.WithTimeout(ctx, time.Second)
		err := cli.Call(q, method, p, nil)
		stop()
		if err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Errorf("%s did not refuse immediately: %v", method, err)
		}
	}
}

// Two branches return to the same machine through different peers. The
// coordinator must know about all three local chats before deleting any.
func TestDeletionReservationMachineCycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	hub := startTestServer(t)
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	root, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Root", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	child := func(from, to *server.Server, parent string) string {
		cli := newConnectedClient(t, from, from.Tokens().Full, protocol.ScopeFull)
		host, err := cli.HostAdd(ctx, protocol.HostAddParams{Name: to.HostID(), Transport: protocol.HostTransportDirect, HTTPURL: to.URL(), WSURL: to.WSURL(), Token: to.Tokens().Full})
		if err != nil {
			t.Fatal(err)
		}
		draft, err := from.Store().CreateSubagentDraft(ctx, protocol.ThreadCreateParams{ParentThreadID: parent, HostID: host.ID, Title: "Child", InitialPrompt: "Go"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := from.Store().WriteTx(ctx, []sqlite.Statement{{SQL: "UPDATE subagent_states SET started_at = 1, rest_state = 'done' WHERE thread_id = ?", Args: []any{draft.ID}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := to.Store().CreateThread(ctx, protocol.ThreadCreateParams{ID: draft.ID, Title: "Child", WorktreeMode: "scratch"}); err != nil {
			t.Fatal(err)
		}
		return draft.ID
	}
	ids := []string{root.ID}
	for range 2 {
		peer := startTestServer(t)
		ids = append(ids, child(peer, hub, child(hub, peer, root.ID)))
	}
	ask := map[string]any{"action": "hold", "token": "cycle", "ids": []string{root.ID}, "limit": time.Second}
	var state struct{ Machines map[string][]string }
	if err := user.Call(ctx, "sandbox.deleteHold", ask, &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Machines) != 3 || len(state.Machines[hub.HostID()]) != 3 {
		t.Fatalf("participants: %v", state.Machines)
	}
	ask["action"] = "check"
	if err := user.Call(ctx, "sandbox.deleteHold", ask, nil); err != nil {
		t.Fatal(err)
	}
	_ = user.Close()
	time.Sleep(1100 * time.Millisecond)
	for _, id := range ids {
		if err := hub.Engine().StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id}); err == nil || !strings.Contains(err.Error(), "being deleted") {
			t.Fatalf("lost reservation for %s: %v", id, err)
		}
	}
	user = newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	ask["action"] = "release"
	if err := user.Call(ctx, "sandbox.deleteHold", ask, nil); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := hub.Engine().StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id}); err != nil {
			t.Fatalf("still reserved %s: %v", id, err)
		}
	}
}

// A failed removal leaves the stopped run for its original owner to end.
func TestReservedDeleteFailureLeavesTheRunToItsSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mock := provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true})
	s := startTestServer(t, mock)
	cli := newConnectedClient(t, s, s.Tokens().Full, protocol.ScopeFull)
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Stay", WorktreeMode: "scratch", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "wait"})
	if err != nil || sent.Run == nil {
		t.Fatalf("start: %+v, %v", sent, err)
	}
	eventually(t, 8*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) > 0 && len(sessions[0].SentTurns()) > 0
	}, "the provider did not receive the turn")
	if _, err := s.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TEMP TRIGGER keep_thread BEFORE DELETE ON threads BEGIN SELECT RAISE(ABORT, 'keep this thread'); END`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ThreadDelete(ctx, th.ID); err == nil || !strings.Contains(err.Error(), "keep this thread") {
		t.Fatalf("expected the record deletion to fail: %v", err)
	}
	eventually(t, 8*time.Second, func() bool {
		run, err := s.Store().GetRun(ctx, sent.Run.ID)
		return err == nil && run.CompletedAt != nil && run.Status == protocol.RunStatusInterrupted
	}, "the retained run did not end")
	events, _, err := s.Store().EventSink().ListEventsAfter(ctx, th.ID, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ends []string
	for _, event := range events {
		ev, _ := orchestrator.StoredEventToRealtime(event)
		if ev.Delta != nil && (ev.Delta.TurnEnd != nil || ev.Delta.RunEnd != nil) {
			ends = append(ends, string(ev.Delta.Kind))
		}
	}
	if got := strings.Join(ends, ", "); got != "turn_end, run_end" {
		t.Fatalf("stored ends for the retained run: %s", got)
	}
}
