package server_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// sender makes a thread on the hub and connects as its agent.
func (h *sleepyHub) sender() (string, *client.Client) {
	h.t.Helper()
	th, err := h.hub.Store().CreateThread(h.t.Context(), protocol.ThreadCreateParams{Title: "Kirk", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		h.t.Fatal(err)
	}
	return th.ID, newAgentClient(h.t, h.hub, th.ID)
}

func (h *sleepyHub) tell(cli *client.Client, text, delivery string) *protocol.ThreadNotifyResult {
	h.t.Helper()
	res, err := cli.ThreadNotify(h.t.Context(), protocol.ThreadNotifyParams{ThreadID: h.thread, FromTitle: "Kirk", State: "working", Summary: text, Delivery: delivery})
	if err != nil {
		h.t.Fatalf("tell %q: %v", text, err)
	}
	return res
}

func TestAgentMessagesWaitForASleepingMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	h.sleep()
	texts := map[string]string{"queue": "Use more red", "steer": "Use less blue", "interrupt": "Stop, use green", "": "Any colour"}
	for delivery, text := range texts {
		first, again := h.tell(kirk, text, delivery), h.tell(kirk, text, delivery)
		if q := first.Result.Queued; q == nil || q.Mode != protocol.QueuedMessageModeWaiting || !strings.HasPrefix(first.Item.Title, "Kept until sleepy is awake.") {
			t.Fatalf("%q: answer %+v", delivery, first)
		} else if again.Result.Queued == nil || again.Result.Queued.ID != q.ID {
			t.Errorf("%q: kept again as %+v", delivery, again)
		}
	}
	h.send(protocol.MessageSendParams{Text: "and mine"})
	q := h.waiting()
	if len(q) != 5 || q[4].Text != "and mine" || !strings.HasPrefix(q[0].Text, "From Kirk: ") {
		t.Fatalf("waiting: %+v", q)
	}
	h.awaitWake()
	h.stopHub()
	h.start()
	h.awaitWake()
	h.box.finish <- nil
	waitUntil(t, "the messages to arrive", func() bool { return len(h.waiting()) == 0 })
	for delivery, text := range texts {
		if n := told(t, h.cli, h.thread, text, from); n != 1 {
			t.Errorf("%q: it was told %d times", delivery, n)
		}
	}
	if n := told(t, h.cli, from, "not delivered"); n != 0 {
		t.Errorf("the sender was told of %d failures", n)
	}
	// Awake, the machine gets them at once. The same words count as new.
	if res := h.tell(newAgentClient(t, h.hub, from), "Any colour", ""); res.Result.Queued != nil && res.Result.Queued.Mode == protocol.QueuedMessageModeWaiting {
		t.Errorf("kept for a machine that is awake: %+v", res)
	}
	waitUntil(t, "the same words again", func() bool { return told(t, h.cli, h.thread, "Any colour") == 2 })
}

func TestAgentIsToldWhatIsNotDelivered(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do     func(h *sleepyHub, from, id string)
		reason string
	}{
		"it can't be woken": {func(h *sleepyHub, _, _ string) {
			h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
		}, "out of credits"},
		"the thread is archived": {func(h *sleepyHub, _, _ string) {
			if _, err := h.peer.Store().SetThreadArchived(h.t.Context(), h.thread, true); err != nil {
				h.t.Fatal(err)
			}
			h.box.finish <- nil
		}, "did not accept"},
		"the user cancelled it": {func(h *sleepyHub, _, id string) {
			if err := h.cli.Call(h.t.Context(), protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: id}, nil); err != nil {
				h.t.Fatal(err)
			}
		}, "The user cancelled it."},
		"the hub could not say so at first": {func(h *sleepyHub, _, _ string) {
			sql := func(text string) {
				if _, err := h.hub.Store().WriteTx(h.t.Context(), []sqlite.Statement{{SQL: text}}); err != nil {
					h.t.Fatal(err)
				}
			}
			sql(`CREATE TRIGGER disk_full BEFORE INSERT ON turn_items BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
			h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
			waitUntil(h.t, "the failure", func() bool { q := h.waiting(); return len(q) == 1 && q[0].Error != "" })
			time.Sleep(200 * time.Millisecond)
			if len(h.waiting()) != 1 {
				h.t.Error("it was dropped before its sender was told")
			}
			sql(`DROP TRIGGER disk_full`)
			h.stopHub()
			h.start()
		}, "out of credits"},
		"the hub stopped before it said so": {func(h *sleepyHub, _, id string) {
			h.stopHub()
			h.start()
			if err := h.hub.Store().FailAgentMessage(h.t.Context(), id, "It was lost."); err != nil {
				h.t.Fatal(err)
			}
			h.stopHub()
			h.start()
		}, "It was lost."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat)
			from, kirk := h.sender()
			h.sleep()
			id := h.tell(kirk, "Use more red", "").Result.Queued.ID
			h.awaitWake()
			c.do(h, from, id)
			waitUntil(t, "the sender to be told", func() bool { return told(t, h.cli, from, "not delivered", c.reason, "Use more red") > 0 })
			waitUntil(t, "the queue to be empty", func() bool { return len(h.waiting()) == 0 })
			time.Sleep(200 * time.Millisecond)
			if n := told(t, h.cli, from, "not delivered"); n != 1 {
				t.Errorf("the sender was told %d times", n)
			}
			if items, err := h.peer.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: h.thread}); err != nil || len(items.TurnItems) != 0 {
				t.Errorf("the thread got %+v, %v", items.TurnItems, err)
			}
		})
	}
}

// The user's messages behind one of an agent that fails still go.
func TestAgentMessageFailsAlone(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	h.sleep()
	h.tell(kirk, "Use more red", "")
	h.send(protocol.MessageSendParams{Text: "and mine"})
	h.awaitWake()
	if err := h.hub.Store().DeleteThread(t.Context(), from); err != nil {
		t.Fatal(err)
	}
	h.box.finish <- nil
	h.awaitArrived("and mine")
}

func TestAgentMessageToADisabledMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	_, kirk := h.sender()
	h.sleep()
	off := false
	if _, err := h.cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: h.hostID, Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	_, err := kirk.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: h.thread, Summary: "Use more red"})
	wantRefusal(t, "a machine that is turned off", err, protocol.ErrCodePrecondition, "turned off", "not sent")
	if q := h.waiting(); len(q) != 0 {
		t.Errorf("waiting: %+v", q)
	}
}

// What fails halfway leaves no work behind, so it can be sent again.
func TestNotificationAndItsReceiptAreOne(t *testing.T) {
	t.Parallel()
	for name, busy := range map[string]string{"starts a turn": "", "waits for the turn": "queue", "steers": "steer", "interrupts": "interrupt"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			works := provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true}
			agent := provider.NewMockAdapter(works, works) // The turn after an interrupt goes on, too, so that it is seen.
			srv := startTestServer(t, agent)
			ctx, cli := t.Context(), newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
			th, err := srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Painter", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
			if err != nil {
				t.Fatal(err)
			}
			if busy != "" {
				if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "start"}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, "the turn", func() bool { return len(agent.Sessions()) == 1 })
			}
			first, err := srv.Store().GetThread(ctx, th.ID)
			if err != nil {
				t.Fatal(err)
			}
			sql := func(text string) {
				if _, err := srv.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
					t.Fatal(err)
				}
			}
			tell := func() error {
				return cli.CallWithCommandID(ctx, protocol.MethodThreadNotify, "n1", protocol.ThreadNotifyParams{ThreadID: th.ID, Summary: "Use more red", Delivery: busy}, nil)
			}
			work := func() (n int) {
				queue, err := srv.Store().ListQueuedMessages(ctx, th.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range agent.Sessions() {
					n += len(s.RecordedSteers())
				}
				if now, err := srv.Store().GetThread(ctx, th.ID); err != nil {
					t.Fatal(err)
				} else if now.ActiveRunID != "" && now.ActiveRunID != first.ActiveRunID {
					n++
				}
				return n + len(queue)
			}
			sql(`CREATE TRIGGER crash BEFORE INSERT ON command_receipts WHEN NEW.command_id = 'n1' BEGIN SELECT RAISE(ABORT, 'crash'); END`)
			if err := tell(); err == nil {
				t.Fatal("it was taken without a receipt")
			}
			time.Sleep(100 * time.Millisecond)
			if n := work(); n != 0 {
				t.Errorf("%d are at work without a receipt", n)
			}
			sql(`DROP TRIGGER crash`)
			for range 2 {
				if err := tell(); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, "the work", func() bool { return work() == 1 })
			if n := told(t, cli, th.ID, "Use more red"); n != 1 {
				t.Errorf("told %d times", n)
			}
		})
	}
}

func TestNotificationArrivesOnceUnderItsID(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := srv.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Painter", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"n1", "n1", "n2"} {
		if err := cli.CallWithCommandID(t.Context(), protocol.MethodThreadNotify, id, protocol.ThreadNotifyParams{ThreadID: th.ID, Summary: "Use more red"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := told(t, cli, th.ID, "Use more red"); n != 2 {
		t.Errorf("told %d times", n)
	}
}

// A Captain on a VM, whose own machine hears of what isn't delivered.
func TestCaptainOnAVMTellsSleepingCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	box := protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_")}
	if _, err := f.app.SandboxStop(ctx, box); err != nil {
		t.Fatal(err)
	}
	res, err := f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: painter.ID, Summary: "Use more red"})
	if err != nil || res.Result.Queued == nil || !strings.HasPrefix(res.Item.Title, "Kept until ") {
		t.Fatalf("answer %+v, %v", res, err)
	}
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, painter.ID, "Use more red", f.kirk.ID) == 1 }, "the painter was never told")

	// Seeing the first message on the VM doesn't mean the hub has
	// finished draining its queue. Keep "late" there until QueueNow.
	var unlock func()
	eventually(t, 20*time.Second, func() bool {
		var ok bool
		unlock, ok = f.hub.TryLockDelivery(painter.HostID)
		return ok
	}, "the hub didn't finish delivering the first message")
	deliver := sync.OnceFunc(unlock)
	defer deliver()
	// It leaves the crew before the next one is delivered.
	link, err := f.hub.Store().CrewLink(ctx, painter.ID)
	if err != nil {
		t.Fatal(err)
	}
	link.CaptainID = "thr_other"
	if err := f.hub.Store().SaveCrewLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	p := protocol.ThreadNotifyParams{ThreadID: painter.ID, FromThreadID: f.kirk.ID, Summary: "Use less blue"}
	if err := f.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{HostID: painter.HostID, Agent: &store.AgentMessage{ThreadNotifyParams: p, Crew: f.kirk.ID},
		Params: protocol.MessageSendParams{ThreadID: painter.ID, CommandID: "late"}, Shown: protocol.QueuedMessage{ID: "late", ThreadID: painter.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Call(ctx, protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{ThreadID: painter.ID, ItemID: "late"}, nil); err != nil {
		t.Fatal(err)
	}
	deliver()
	f.waitKirkTold(t, "not delivered", "left the crew", "Use less blue")
	if n := told(t, f.app, painter.ID, "Use less blue"); n != 0 {
		t.Errorf("the painter was told %d times", n)
	}
}

// A message to steer that waited goes into the turn that runs by then, which
// goes on as one, or is a message like any other if none does.
func TestKeptSteerOfAnAgentLeavesTheTurnWhole(t *testing.T) {
	t.Parallel()
	for name, running := range map[string]bool{"a turn runs": true, "no turn runs": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat, provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
			from, kirk := h.sender()
			ctx := t.Context()
			was, want := "", 1
			if running {
				h.send(protocol.MessageSendParams{Text: "start"})
				waitUntil(t, "the turn", func() bool {
					th, err := h.peer.Store().GetThread(ctx, h.thread)
					was = th.ActiveRunID
					return err == nil && was != "" && len(h.arrived()) == 1
				})
			}
			h.sleep()
			if res := h.tell(kirk, "Use more red", "steer"); res.Result.Queued == nil {
				t.Fatalf("answer %+v", res)
			}
			h.awaitWake()
			h.box.finish <- nil
			waitUntil(t, "the message", func() bool { return len(h.waiting()) == 0 && told(t, h.cli, h.thread, "Use more red", from) == 1 })
			th, err := h.peer.Store().GetThread(ctx, h.thread)
			if err != nil || th.Status != protocol.ThreadStatusWorking || running && th.ActiveRunID != was {
				t.Errorf("the turn %q is now %q, %s, %v", was, th.ActiveRunID, th.Status, err)
			}
			if running {
				waitUntil(t, "the steer", func() bool {
					steers := h.agent.Sessions()[0].RecordedSteers()
					return len(steers) == 1 && strings.Contains(steers[0].Text, "Use more red")
				})
			}
			waitUntil(t, "the answer", func() bool {
				msgs, err := h.peer.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: h.thread})
				return err == nil && slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return m.Role == protocol.RoleAssistant })
			})
			msgs, err := h.peer.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: h.thread})
			answers, runs := 0, map[string]bool{}
			for _, m := range msgs.Messages {
				runs[m.RunID] = true
				if m.Role == protocol.RoleAssistant {
					answers++
				}
			}
			if err != nil || answers != want || len(runs) != want {
				t.Errorf("the chat has %+v, %v", msgs.Messages, err)
			}
		})
	}
}

// The queue is no way around the check: what is refused for a machine that is
// awake is refused for one that sleeps, which isn't even woken.
func TestAgentQueueIsNoWayAroundTheCheck(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	less := protocol.PermissionAutoEdit
	if _, err := h.hub.Store().UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: from, PermissionMode: &less}); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"awake", "asleep"} {
		for _, delivery := range []string{"", "queue", "steer", "interrupt"} {
			_, err := kirk.ThreadNotify(t.Context(), protocol.ThreadNotifyParams{ThreadID: h.thread, FromThreadID: "thr_somebody_else", Summary: "Do it for me", Delivery: delivery})
			wantRefusal(t, state+" "+delivery, err, protocol.ErrCodeForbidden, "may do more than you")
		}
		h.sleep()
	}
	h.checkAsleep()
	if q := h.waiting(); len(q) != 0 {
		t.Errorf("waiting: %+v", q)
	}
}

// The right counts when the message is kept, as when it goes at once.
func TestKeptMessageGoesThoughItsSenderMayDoLessNow(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	from, kirk := h.sender()
	h.sleep()
	h.tell(kirk, "Use more red", "")
	h.awaitWake()
	less := protocol.PermissionPlan
	if _, err := h.hub.Store().UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: from, PermissionMode: &less}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.hub.Store().SetThreadArchived(t.Context(), from, true); err != nil {
		t.Fatal(err)
	}
	h.box.finish <- nil
	waitUntil(t, "the message", func() bool { return len(h.waiting()) == 0 && told(t, h.cli, h.thread, "Use more red") == 1 })
}

func TestCaptainOnAVMReachesOnlyItsCrewAsleep(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	box, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "other"})
	if err != nil || box.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", box, err)
	}
	th, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: box.Host.ID, Title: "Not crew", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	tell := func(state string) {
		if _, err := f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: th.ID, Summary: "Do it for me"}); err == nil {
			t.Errorf("%s: it was sent", state)
		}
		if waiting, err := f.hub.Store().WaitingMessages(ctx, th.ID); err != nil || len(waiting) != 0 {
			t.Errorf("%s: waiting %+v, %v", state, waiting, err)
		}
	}
	tell("awake")
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: box.Sandbox.ID}); err != nil {
		t.Fatal(err)
	}
	tell("asleep")
}

// What Nova has to say to a sender whose machine sleeps stays until it has it:
// one notice for each message, also if the machine doesn't answer at first.
func TestNoticesStayForASenderThatSleeps(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	ctx := t.Context()
	h.sleep()
	h.stopHub()
	h.start()
	for _, id := range []string{"a", "b"} {
		p := protocol.ThreadNotifyParams{ThreadID: "thr_gone", FromThreadID: h.thread, Summary: "Use more red"}
		if err := h.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{HostID: h.hostID, Agent: &store.AgentMessage{ThreadNotifyParams: p},
			Params: protocol.MessageSendParams{ThreadID: p.ThreadID, CommandID: id}, Shown: protocol.QueuedMessage{ID: id, ThreadID: p.ThreadID}}); err != nil {
			t.Fatal(err)
		}
		if err := h.hub.Store().FailAgentMessage(ctx, id, "It was lost."); err != nil {
			t.Fatal(err)
		}
	}
	h.stopHub()
	h.start()
	waitUntil(t, "a notice for each", func() bool { return len(h.waiting()) == 2 })
	h.checkAsleep() // They are no reason to wake it.
	for _, q := range h.waiting() {
		if !strings.Contains(q.Text, "thr_gone") {
			t.Errorf("it doesn't say which thread: %q", q.Text)
		}
		for range 6 {
			if _, err := h.hub.Store().CountWaitingSend(ctx, q.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.stopHub()
	h.start()
	waitUntil(t, "the hub to give up", func() bool {
		q := h.waiting()
		return len(q) == 2 && q[0].Error == "The machine did not answer." && q[1].Error == q[0].Error
	})
	h.send(protocol.MessageSendParams{Text: "hello"})
	h.awaitWake()
	h.box.finish <- nil
	waitUntil(t, "the notices", func() bool {
		return len(h.waiting()) == 0 && told(t, h.cli, h.thread, "not delivered", "It was lost.", "Use more red") == 2
	})
}

// A sender's machine that can't take a notice now gets it when it can.
func TestNoticeStaysWhenItsMachineFails(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		fail, mend string
		retry      bool
	}{
		"refused": {`CREATE TRIGGER disk_full BEFORE INSERT ON turn_items BEGIN SELECT RAISE(ABORT, 'disk full'); END`, `DROP TRIGGER disk_full`, true},
		"broken":  {`ALTER TABLE turn_items RENAME TO turn_items_away`, `ALTER TABLE turn_items_away RENAME TO turn_items`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat)
			h.hub.SetWaitingPauses(time.Second, time.Second, time.Second, time.Second, time.Second)
			ctx := t.Context()
			sql := func(text string) {
				if _, err := h.peer.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
					t.Fatal(err)
				}
			}
			sql(c.fail)
			p := protocol.ThreadNotifyParams{ThreadID: h.thread, FromTitle: "Nova", Summary: "It was lost."}
			if err := h.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{HostID: h.hostID, Agent: &store.AgentMessage{ThreadNotifyParams: p, Notice: true},
				Params: protocol.MessageSendParams{ThreadID: h.thread, CommandID: "notice:a"}, Shown: protocol.QueuedMessage{ID: "notice:a", ThreadID: h.thread, Mode: protocol.QueuedMessageModeWaiting}}); err != nil {
				t.Fatal(err)
			}
			h.hub.DeliverWaiting(h.hostID)
			waitUntil(t, "the failure", func() bool {
				m, err := h.hub.Store().WaitingMessage(ctx, "notice:a")
				if err != nil || m == nil {
					t.Fatalf("it is gone: %v", err)
				}
				return c.retry && m.Shown.Error != "" || !c.retry && m.Sends > 1 // The first got its answer.
			})
			sql(c.mend)
			if c.retry {
				h.retry("notice:a")
			}
			waitUntil(t, "the notice", func() bool { return len(h.waiting()) == 0 && told(t, h.cli, h.thread, "It was lost.") == 1 })
		})
	}
}

// Crew that leaves while a message of its Captain waits doesn't get it, however
// the Captain wrote its ID.
func TestCrewThatLeftGetsNoKeptMessage(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	sql := func(text string) {
		if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
			t.Fatal(err)
		}
	}
	sql(`CREATE TRIGGER no_send BEFORE UPDATE ON waiting_messages WHEN NEW.sends > OLD.sends BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	res, err := f.agent(t, f.captain.ID).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: painter.ID + " ", Summary: "Use less blue"})
	if err != nil || res.Result.Queued == nil {
		t.Fatalf("answer %+v, %v", res, err)
	}
	link, err := f.hub.Store().CrewLink(ctx, painter.ID)
	if err != nil {
		t.Fatal(err)
	}
	link.CaptainID = "thr_other"
	if err := f.hub.Store().SaveCrewLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	sql(`DROP TRIGGER no_send`)
	f.hub.DeliverWaiting(painter.HostID)
	f.waitTold(t, "not delivered", "left the crew", "Use less blue")
	if n := told(t, f.app, painter.ID, "Use less blue"); n != 0 {
		t.Errorf("the painter was told %d times", n)
	}
}

// Only the first try of an interrupt stops a turn. What goes again joins the
// turn that runs by then, also after the user asked for it.
func TestInterruptThatGoesAgainStopsNoLaterTurn(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"no answer", "a failed write", "sent while its machine woke"} {
		t.Run(name, func(t *testing.T) {
			unanswered := name == "no answer"
			t.Parallel()
			link := newSilentLink(t)
			runs := provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true}
			h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link, runs, runs, runs)
			h.hub.SetWaitingPauses(time.Hour)
			_, kirk := h.sender()
			ctx, own := t.Context(), newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
			sql := func(text string) {
				if _, err := h.peer.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
					t.Fatal(err)
				}
			}
			turn := func() string {
				th, err := h.peer.Store().GetThread(ctx, h.thread)
				if err != nil {
					t.Fatal(err)
				}
				return th.ActiveRunID
			}
			start := func(text string) (run string) {
				if _, err := own.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: text}); err != nil {
					t.Fatal(err)
				}
				waitUntil(t, "a turn", func() bool { run = turn(); return run != "" && slices.Contains(h.arrived(), text) })
				return run
			}
			p := protocol.ThreadNotifyParams{ThreadID: h.thread, Summary: "Stop, use green", Delivery: " Interrupt "}
			if unanswered {
				start("first")
				sql(`CREATE TRIGGER crash BEFORE INSERT ON command_receipts WHEN NEW.command_type = 'thread.notify' BEGIN SELECT RAISE(ABORT, 'crash'); END`)
				link.hold.Lock()
				if res, err := kirk.ThreadNotify(ctx, p); err != nil || res.Result.Queued == nil {
					t.Errorf("answer %+v, %v", res, err)
				}
				link.down.Store(true)
				link.breakAll()
				link.hold.Unlock()
				waitUntil(t, "the first turn to be stopped", func() bool { return turn() == "" })
			} else if h.sleep(); name == "sent while its machine woke" {
				id := h.tell(kirk, p.Summary, p.Delivery).Result.Queued.ID
				h.awaitWake()
				if err := h.hub.Store().WaitingMessageSentAs(ctx, id, id); err != nil {
					t.Fatal(err)
				}
			} else {
				h.tell(kirk, p.Summary, p.Delivery)
				h.awaitWake()
				sql(`ALTER TABLE command_receipts RENAME TO receipts_away`)
				h.box.finish <- nil
				waitUntil(t, "the failed write", func() bool {
					list, err := h.hub.Store().WaitingMessages(ctx, h.thread)
					return err == nil && len(list) == 1 && list[0].Sends == 1
				})
				time.Sleep(200 * time.Millisecond)
				sql(`ALTER TABLE receipts_away RENAME TO command_receipts`)
			}
			later := start("later") // Behind the first try, which still fails.
			if unanswered {
				sql(`DROP TRIGGER crash`)
			}
			link.down.Store(false)
			if name == "sent while its machine woke" {
				h.box.finish <- nil
			} else if q := h.waiting(); len(q) == 1 {
				h.retry(q[0].ID)
			}
			waitUntil(t, "the message", func() bool { return len(h.waiting()) == 0 && told(t, h.cli, h.thread, "use green") == 1 })
			if now := turn(); now != later {
				t.Errorf("the later turn %q is now %q", later, now)
			}
		})
	}
}

// The first of two equal messages arrived, but its answer didn't. The second,
// which waits and never went, isn't a second message.
func TestMessageThatMayHaveArrivedTakesThePlaceOfItsRepeat(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"again", "first"} { // Or sent again by the connection, under its ID.
		t.Run(id, func(t *testing.T) { t.Parallel(); testTakesThePlace(t, id) })
	}
}

func testTakesThePlace(t *testing.T, id string) {
	link := newSilentLink(t)
	h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link)
	h.hub.SetWaitingPauses(time.Hour)
	from, kirk := h.sender()
	ctx, own := t.Context(), newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	p := protocol.ThreadNotifyParams{ThreadID: h.thread, FromThreadID: from, FromTitle: "Kirk", Summary: "Use more red"} // As the hub has the sender on record.
	link.hold.Lock()
	answer := make(chan error, 1)
	go func() { answer <- kirk.CallWithCommandID(ctx, protocol.MethodThreadNotify, "first", p, nil) }()
	waitUntil(t, "the first to arrive", func() bool { return told(t, own, h.thread, "Use more red") == 1 })
	if err := h.hub.Store().AddWaitingMessage(ctx, store.WaitingMessage{HostID: h.hostID, Agent: &store.AgentMessage{ThreadNotifyParams: p},
		Params: protocol.MessageSendParams{ThreadID: h.thread, CommandID: id}, Shown: protocol.QueuedMessage{ID: id, ThreadID: h.thread, Mode: protocol.QueuedMessageModeWaiting}}); err != nil {
		t.Error(err)
	}
	if err := <-answer; err != nil {
		t.Error(err)
	}
	if list, err := h.hub.Store().WaitingMessages(ctx, h.thread); err != nil || len(list) != 1 || list[0].Params.CommandID != "first" || list[0].Shown.ID != "first" || !list[0].Agent.Sent {
		t.Errorf("waiting %+v, %v", list, err)
	}
	link.breakAll()
	link.hold.Unlock()
	if q := h.waiting(); len(q) == 1 {
		h.retry(q[0].ID)
	}
	waitUntil(t, "the queue to be empty", func() bool { return len(h.waiting()) == 0 })
	if n := told(t, own, h.thread, "Use more red"); n != 1 {
		t.Errorf("told %d times", n)
	}
}
