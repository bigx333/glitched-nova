package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// What an agent sends as the user would, as crew_message does, waits for a
// machine that sleeps, with its files and only once.
func TestAgentSendWaitsForASleepingMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	ctx := t.Context()
	att := upload(t, h.cli, from, "shot.png", "image/png", testPNG(t, 9))
	h.sleep()
	send := func(p protocol.MessageSendParams) *protocol.QueuedMessage {
		t.Helper()
		p.ThreadID = h.thread + " "
		res, err := kirk.MessageSend(ctx, p)
		if err != nil || res.Queued == nil || res.Queued.Mode != protocol.QueuedMessageModeWaiting {
			t.Fatalf("answer %+v, %v", res, err)
		}
		return res.Queued
	}
	red := send(protocol.MessageSendParams{Text: "Use more red", Delivery: "interrupt", ModelID: "mock-fast"})
	if again := send(protocol.MessageSendParams{Text: "Use more red", Delivery: "interrupt", ModelID: "mock-fast"}); again.ID != red.ID {
		t.Errorf("kept again as %+v", again)
	}
	if q := send(protocol.MessageSendParams{Text: "Like this", AttachmentIDs: []string{att.ID}}); len(q.Attachments) != 1 || !strings.HasPrefix(q.Text, "From Kirk: ") {
		t.Errorf("it shows as %+v", q)
	}
	// A notification with the same words is another message.
	h.tell(kirk, "Use more red", "interrupt")
	if q := h.waiting(); len(q) != 3 {
		t.Fatalf("waiting: %+v", q)
	}
	h.awaitWake()
	h.stopHub()
	h.start()
	h.awaitWake()
	h.box.finish <- nil
	waitUntil(t, "the messages to arrive", func() bool { return len(h.waiting()) == 0 })
	// The second may wait there until the first one's turn ends.
	waitUntil(t, "both in the chat", func() bool { return len(h.userMessages(t, h.thread)) >= 2 })
	msgs := h.userMessages(t, h.thread)
	if len(msgs) != 2 || msgs[0].Text != "Use more red" || msgs[1].Text != "Like this" || len(msgs[1].Attachments) != 1 || msgs[0].ModelID != "mock-fast" {
		t.Errorf("the chat has %+v", msgs)
	}
	if n := told(t, h.cli, h.thread, "Use more red"); n != 1 {
		t.Errorf("told %d times", n)
	}
}

// The delivery mode counts when the message arrives, for the turn that runs then.
func TestKeptSendKeepsItsDeliveryMode(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"interrupt", "steer", "queue"} {
		t.Run(delivery, func(t *testing.T) {
			t.Parallel()
			runs := provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true}
			h := newSleepyHub(t, protocol.SandboxProviderBoat, runs, runs)
			_, kirk := h.sender()
			ctx := t.Context()
			run := func() string {
				th, err := h.peer.Store().GetThread(ctx, h.thread)
				if err != nil {
					t.Fatal(err)
				}
				return th.ActiveRunID
			}
			h.send(protocol.MessageSendParams{Text: "start"})
			waitUntil(t, "the turn", func() bool { return run() != "" && len(h.arrived()) == 1 })
			first := run()
			h.sleep()
			if res, err := kirk.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "Use more red", Delivery: delivery}); err != nil || res.Queued == nil {
				t.Fatalf("answer %+v, %v", res, err)
			}
			h.awaitWake()
			h.box.finish <- nil
			waitUntil(t, "the message", func() bool {
				queue, err := h.peer.Store().ListQueuedMessages(ctx, h.thread)
				if err != nil || len(h.waiting()) != 0 {
					return false
				}
				steers, now := h.agent.Sessions()[0].RecordedSteers(), run()
				switch delivery {
				case "interrupt":
					return now != "" && now != first && len(queue) == 0
				case "steer":
					return now == first && len(steers) == 1 && strings.Contains(steers[0].Text, "Use more red")
				}
				return now == first && len(queue) == 1 && len(steers) == 0
			})
		})
	}
}

// More access than the hub has on record for a thread isn't asked for later,
// however its ID is written.
func TestAgentSendAsksForTooMuchAccess(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	if err := f.hub.Store().SetRemoteCaptainMode(ctx, f.kirk.ID, protocol.PermissionAutoEdit); err != nil {
		t.Fatal(err)
	}
	th, err := f.hub.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Spock", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	spock := newAgentClient(t, f.hub, th.ID)
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	// The hub has to know Kirk's access without its machine, which sleeps.
	if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: f.kirk.ID, HostID: f.kirk.HostID, CaptainID: th.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET kind = 'captain' WHERE id = ?`, Args: []any{th.ID}}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.kirk.ID, f.kirk.ID + " "} {
		_, err := spock.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Take all", PermissionMode: protocol.PermissionFullAccess})
		wantRefusal(t, "too much access", err, protocol.ErrCodeForbidden, "exceeds ceiling")
	}
	if list, err := f.hub.Store().WaitingMessages(ctx, f.kirk.ID); err != nil || len(list) != 0 {
		t.Errorf("waiting %+v, %v", list, err)
	}
}

func TestAgentHearsOfASendThatFails(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	h.sleep()
	if res, err := kirk.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: h.thread, Text: "Use more red"}); err != nil || res.Queued == nil {
		t.Fatalf("answer %+v, %v", res, err)
	}
	h.awaitWake()
	h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
	waitUntil(t, "the sender to be told", func() bool { return told(t, h.cli, from, "not delivered", "out of credits", "Use more red") == 1 })
	waitUntil(t, "the queue to be empty", func() bool { return len(h.waiting()) == 0 })
}

// Neither a message to a thread that may do more, nor more access than the
// sender has, gets into the queue. What only the machine knows is checked there.
func TestAgentSendIsNoWayAroundTheCheck(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	ctx := t.Context()
	less := protocol.PermissionAutoEdit
	if _, err := h.peer.Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &less}); err != nil {
		t.Fatal(err)
	}
	h.sleep()
	res, err := kirk.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "Take all", PermissionMode: protocol.PermissionFullAccess})
	if err != nil || res.Queued == nil {
		t.Fatalf("answer %+v, %v", res, err)
	}
	h.awaitWake()
	h.box.finish <- nil
	waitUntil(t, "the sender to be told", func() bool { return told(t, h.cli, from, "not delivered", "Take all") == 1 })
	waitUntil(t, "the queue to be empty", func() bool { return len(h.waiting()) == 0 })
	if msgs := h.userMessages(t, h.thread); len(msgs) != 0 {
		t.Errorf("the chat has %+v", msgs)
	}
	if _, err := h.hub.Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: from, PermissionMode: &less}); err != nil {
		t.Fatal(err)
	}
	h.sleep()
	_, err = kirk.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "Do it for me"})
	wantRefusal(t, "a thread that may do more", err, protocol.ErrCodeForbidden, "may do more than you")
	if q := h.waiting(); len(q) != 0 {
		t.Errorf("waiting: %+v", q)
	}
}

// The tool of a Captain on a VM, whose crew sleeps.
func TestCrewMessageToSleepingCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	box := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_")}
	send := func(text string) {
		t.Helper()
		if _, err := f.app.SandboxStop(ctx, box); err != nil {
			t.Fatal(err)
		}
		answer, failed := f.tool(t, "crew_message", map[string]any{"thread_id": painter.ID, "text": text})
		if failed || !strings.Contains(answer, "Kept until the thread's machine is awake") {
			t.Fatalf("answer: %s", answer)
		}
	}
	arrived := func(text string) (n int) {
		res, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: painter.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range res.Messages {
			if m.Role == protocol.RoleUser && m.Text == text {
				n++
			}
		}
		return n
	}
	send("Use more red")
	eventually(t, 20*time.Second, func() bool { return arrived("Use more red") == 1 }, "it never arrived")
}

// The message arrived, its answer didn't, and the thread may do less by the time
// it goes again. Nobody hears then that it wasn't delivered.
func TestAgentSendThatArrivedIsNotRefusedLater(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	ctx := t.Context()
	h.send(protocol.MessageSendParams{Text: "start"})
	h.awaitTurnEnd()
	id := "sent"
	if _, err := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull).MessageSend(ctx, protocol.MessageSendParams{CommandID: id, ThreadID: h.thread, Text: "Use more red", PermissionMode: protocol.PermissionAutoEdit}); err != nil {
		t.Fatal(err)
	}
	less := protocol.PermissionPlan
	if _, err := h.peer.Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &less}); err != nil {
		t.Fatal(err)
	}
	h.sleep()
	if _, err := kirk.MessageSend(ctx, protocol.MessageSendParams{CommandID: id, ThreadID: h.thread, Text: "Use more red", PermissionMode: protocol.PermissionAutoEdit}); err != nil {
		t.Fatal(err)
	}
	h.awaitWake()
	if err := h.hub.Store().WaitingMessageSentAs(ctx, id, id); err != nil { // As after a lost answer.
		t.Fatal(err)
	}
	h.box.finish <- nil
	waitUntil(t, "the queue to be empty", func() bool { return len(h.waiting()) == 0 })
	if msgs := h.userMessages(t, h.thread); len(msgs) != 2 || msgs[1].Text != "Use more red" {
		t.Errorf("the chat has %+v", msgs)
	}
	if n := told(t, h.cli, from, "not delivered"); n != 0 {
		t.Errorf("the sender was told %d times", n)
	}
}
