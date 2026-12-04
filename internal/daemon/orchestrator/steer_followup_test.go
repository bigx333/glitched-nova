package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func sessionFor(t *testing.T, eng *Engine, threadID string) *activeSession {
	t.Helper()
	eng.sessionsMu.Lock()
	as := eng.sessions[threadID]
	eng.sessionsMu.Unlock()
	if as == nil {
		t.Fatal("no live session")
	}
	return as
}

func mockAdapter(t *testing.T, eng *Engine) *provider.MockAdapter {
	t.Helper()
	adapter, err := eng.registry.Get(provider.MockDriverID)
	if err != nil {
		t.Fatalf("registry.Get: %v", err)
	}
	return adapter.(*provider.MockAdapter)
}

func textEvent(providerMsgID, delta string) provider.AgentEvent {
	return provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{MessageID: providerMsgID, Delta: delta}}
}

func turnEndEvent(usage *protocol.TokenUsage) provider.AgentEvent {
	return provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled", Usage: usage}}
}

// steerAndAwaitWrite steers text into the running turn and waits until the
// provider has it pending.
func steerAndAwaitWrite(t *testing.T, ctx context.Context, eng *Engine, as *activeSession, threadID, text string) {
	t.Helper()
	if _, err := eng.SendMessage(ctx, "cmd-"+text, protocol.MessageSendParams{ThreadID: threadID, Text: text, Delivery: "steer"}); err != nil {
		t.Fatalf("steer SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.pendingSteerID != ""
	}, "steer was not written to the provider")
}

// startUnackedSteerThread streams "Before steer." from a provider that never
// confirms steers (like Claude), then steers "Change of plan" into the turn.
func startUnackedSteerThread(t *testing.T) (context.Context, *Engine, *activeSession, protocol.Thread, string) {
	t.Helper()
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before steer."},
		WaitUntilStopped: true,
		AckSteers:        &noAck,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")
	running, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	as := sessionFor(t, eng, th.ID)
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	return ctx, eng, as, th, running.ActiveRunID
}

// While a follow-up turn is expected, new input steers instead of starting a
// turn that would take the follow-up's output, and the queue is not drained
// until the follow-up settles.
func TestArmedFollowUpSteersNewInputAndHoldsQueue(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	st := eng.store
	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if !eng.followUpPending(th.ID) {
		t.Fatal("unanswered steer did not arm a follow-up")
	}

	res, err := eng.SendMessage(ctx, "cmd-more", protocol.MessageSendParams{ThreadID: th.ID, Text: "One more thing"})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if res.Queued != nil {
		t.Fatalf("input was queued, want it steered into the session")
	}
	waitUntil(t, 3*time.Second, func() bool {
		for _, s := range mockAdapter(t, eng).Sessions() {
			for _, steer := range s.RecordedSteers() {
				if steer.Text == "One more thing" {
					return true
				}
			}
		}
		return false
	}, "input was not steered while the follow-up was armed")
	time.Sleep(100 * time.Millisecond)
	if runs, _ := st.ListRuns(ctx, th.ID); len(runs) != 1 {
		t.Fatalf("a new run started while the follow-up was armed: %d runs", len(runs))
	}
	if q, _ := st.ListQueuedMessages(ctx, th.ID); len(q) != 1 {
		t.Fatalf("queue drained while the follow-up was armed: %+v", q)
	}

	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply to both."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	waitUntil(t, 3*time.Second, func() bool {
		q, _ := st.ListQueuedMessages(ctx, th.ID)
		return len(q) == 0
	}, "queue was not drained after the follow-up settled")

	msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var reply *protocol.Message
	for i := range msgs.Messages {
		if msgs.Messages[i].Text == "Reply to both." {
			reply = &msgs.Messages[i]
			if i < 4 || msgs.Messages[i-1].Text != "One more thing" {
				t.Fatalf("follow-up reply not after the steered messages:%s", describeMessages(msgs.Messages))
			}
		}
	}
	if reply == nil || reply.RunID != runID || reply.Status != "complete" {
		t.Fatalf("follow-up reply = %+v, want complete in run %q:%s", reply, runID, describeMessages(msgs.Messages))
	}
}

// A follow-up that never comes must not hold the run open: after the window
// the run's end is published and the queue drains.
func TestFollowUpWindowExpiryFinishesRun(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	eng.followUpWindow = 100 * time.Millisecond
	var mu sync.Mutex
	var ends []protocol.RunStatus
	eng.AddOnThreadRunEnd(func(threadID, endedRun string, status protocol.RunStatus, _ string) {
		if endedRun == runID {
			mu.Lock()
			ends = append(ends, status)
			mu.Unlock()
		}
	})
	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	mu.Lock()
	early := len(ends)
	mu.Unlock()
	if early != 0 {
		t.Fatal("run end was announced while a follow-up was expected")
	}

	waitUntil(t, 3*time.Second, func() bool { return !eng.followUpPending(th.ID) }, "follow-up window did not expire")
	waitUntil(t, 3*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(ends) == 1 && ends[0] == protocol.RunStatusCompleted
	}, "run end was not announced after the follow-up window")
	waitUntil(t, 3*time.Second, func() bool {
		q, _ := eng.store.ListQueuedMessages(ctx, th.ID)
		return len(q) == 0
	}, "queue was not drained after the follow-up window")
}

// A reopened run announces its end once, after the follow-up, with the usage
// of both turns; reopening tells clients the run is active again.
func TestReopenedRunEndsOnceWithSummedUsage(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	var mu sync.Mutex
	var ends int
	eng.AddOnThreadRunEnd(func(_, endedRun string, _ protocol.RunStatus, _ string) {
		if endedRun == runID {
			mu.Lock()
			ends++
			mu.Unlock()
		}
	})
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()

	eng.handleProviderEvent(ctx, as, turnEndEvent(&protocol.TokenUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15}))
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(&protocol.TokenUsage{InputTokens: 20, OutputTokens: 7, TotalTokens: 27}))

	run, err := eng.store.GetRun(ctx, runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if run.Status != protocol.RunStatusCompleted || run.Usage == nil || run.Usage.InputTokens != 30 || run.Usage.OutputTokens != 12 || run.Usage.TotalTokens != 42 {
		t.Fatalf("run = %+v usage %+v, want completed with summed usage 30/12/42", run, run.Usage)
	}
	mu.Lock()
	gotEnds := ends
	mu.Unlock()
	if gotEnds != 1 {
		t.Fatalf("run end announced %d times, want once", gotEnds)
	}

	var runStarts, runEnds int
	deadline := time.After(500 * time.Millisecond)
	for done := false; !done; {
		select {
		case ev := <-sub.Events():
			if ev.Delta == nil || ev.Delta.RunID != runID {
				continue
			}
			switch ev.Delta.Kind {
			case protocol.DeltaRunStart:
				runStarts++
			case protocol.DeltaRunEnd:
				runEnds++
				if ev.Delta.RunEnd == nil || ev.Delta.RunEnd.Usage == nil || ev.Delta.RunEnd.Usage.TotalTokens != 42 {
					t.Fatalf("RunEnd usage = %+v, want total 42", ev.Delta.RunEnd)
				}
			}
		case <-deadline:
			done = true
		}
	}
	if runStarts != 1 || runEnds != 1 {
		t.Fatalf("published %d RunStart and %d RunEnd for the run, want 1 each", runStarts, runEnds)
	}
}

// A turn that opens with a tool call has no text before the steer; the tool
// call's provider message is the baseline, so the reply still splits out.
func TestSteerAfterToolOnlyOpeningSplitsReply(t *testing.T) {
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
	waitUntil(t, 3*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not start")
	as := sessionFor(t, eng, th.ID)
	tool := func(providerMsgID string, phase protocol.TurnItemPhase) provider.AgentEvent {
		return provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
			MessageID: providerMsgID, ItemID: "tool-1", ToolCallID: "tool-1", Kind: protocol.TurnItemCommand, Phase: phase, ToolName: "Bash",
		}}
	}
	eng.handleProviderEvent(ctx, as, tool("api-msg-1", protocol.TurnPhaseRunning))
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	eng.handleProviderEvent(ctx, as, tool("", protocol.TurnPhaseDone))
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	if len(msgs) != 4 || msgs[2].Text != "Change of plan" || msgs[3].Text != "Reply." || msgs[1].Role != protocol.RoleAssistant {
		t.Fatalf("messages:%s", describeMessages(msgs))
	}
	items, err := st.ListTurnItems(ctx, th.ID, msgs[1].RunID)
	if err != nil || len(items) != 1 || items[0].MessageID != msgs[1].ID {
		t.Fatalf("tool item = (%+v, %v), want it under the pre-steer message %q", items, err, msgs[1].ID)
	}
}

// Two confirmed steers in a row must not leave an empty assistant message.
func TestBackToBackSteersLeaveNoEmptyMessage(t *testing.T) {
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before steer."},
		WaitUntilStopped: true,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")
	as := sessionFor(t, eng, th.ID)
	splitCount := func() int {
		as.mu.Lock()
		defer as.mu.Unlock()
		return len(as.splitSteers)
	}
	for i, text := range []string{"First steer", "Second steer"} {
		if _, err := eng.SendMessage(ctx, "cmd-"+text, protocol.MessageSendParams{ThreadID: th.ID, Text: text, Delivery: "steer"}); err != nil {
			t.Fatalf("steer SendMessage: %v", err)
		}
		waitUntil(t, 3*time.Second, func() bool { return splitCount() == i+1 }, "steer was not confirmed")
	}
	eng.handleProviderEvent(ctx, as, textEvent("", "Reply."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	want := []string{"Start", "Before steer.", "First steer", "Second steer", "Reply."}
	if len(msgs) != len(want) {
		t.Fatalf("got %d messages, want %d:%s", len(msgs), len(want), describeMessages(msgs))
	}
	for i, w := range want {
		if msgs[i].Text != w {
			t.Fatalf("message %d = %q, want %q:%s", i, msgs[i].Text, w, describeMessages(msgs))
		}
	}
}

// Notification steers don't split the reply, and a rejected steer disarms the
// follow-up it armed.
func TestNotificationSteerAndRejectedSteer(t *testing.T) {
	ctx, _, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before steer."},
		WaitUntilStopped: true,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")
	as := sessionFor(t, eng, th.ID)
	activeMsg := func() string {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.activeMessageID
	}
	before := activeMsg()
	eng.armSteer(as, "notify-1", true)
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: "notify-1"}})
	if got := activeMsg(); got != before {
		t.Fatalf("notification steer split the reply: %q -> %q", before, got)
	}

	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.armSteer(as, "late-steer", false)
	if !eng.followUpPending(th.ID) {
		t.Fatal("steer after the turn ended did not arm a follow-up")
	}
	eng.disarmSteer(as, "late-steer")
	if eng.followUpPending(th.ID) {
		t.Fatal("rejected steer left its follow-up armed")
	}
}

// A turn dispatched while a reopened follow-up is streaming must settle the
// follow-up first rather than overwrite it and strand its run as running.
func TestDispatchSettlesSupersededFollowUp(t *testing.T) {
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before steer.", " Done."},
		StepDelay:  200 * time.Millisecond,
		AckSteers:  &noAck,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")
	as := sessionFor(t, eng, th.ID)
	running, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	runID := running.ActiveRunID
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	// The provider ends its turn with the steer unanswered.
	waitUntil(t, 3*time.Second, func() bool { return eng.followUpPending(th.ID) }, "follow-up was not armed at the provider turn end")
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Partial follow-up."))
	if !eng.hasActiveRun(th.ID) {
		t.Fatal("follow-up output did not reopen the run")
	}

	thread, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	res, err := eng.startTurnLocked(ctx, "cmd-new", thread, protocol.MessageSendParams{ThreadID: th.ID, Text: "New turn"}, thread.ProviderID, thread.ModelID, thread.Effort, thread.Speed, thread.PermissionMode)
	if err != nil {
		t.Fatalf("startTurnLocked: %v", err)
	}
	newRunID := res.Message.RunID
	waitUntil(t, 3*time.Second, func() bool {
		run, err := st.GetRun(ctx, newRunID)
		return err == nil && run.Status != protocol.RunStatusStarting
	}, "new turn was not dispatched")

	run, err := st.GetRun(ctx, runID)
	if err != nil || run.Status != protocol.RunStatusCompleted {
		t.Fatalf("superseded run = (%+v, %v), want completed", run, err)
	}
	if newRun, _ := st.GetRun(ctx, newRunID); newRun.Status == protocol.RunStatusFailed {
		t.Fatalf("new run failed: %s", newRun.Error)
	}
	msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	found := false
	for _, m := range msgs.Messages {
		if m.RunID == runID && m.Role == protocol.RoleAssistant && m.Status != "complete" {
			t.Fatalf("superseded run left message %q %q [%s]:%s", m.ID, m.Text, m.Status, describeMessages(msgs.Messages))
		}
		if m.Text == "Partial follow-up." {
			found = m.RunID == runID
		}
	}
	if !found {
		t.Fatalf("follow-up text not kept in run %q:%s", runID, describeMessages(msgs.Messages))
	}
}

// A user steer followed by a notification steer still splits the reply at the
// next provider message, and a later confirmation of either doesn't split it
// again.
func TestUserThenNotificationSteerSplitsOnce(t *testing.T) {
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks:       []string{"Before steer."},
		WaitUntilStopped: true,
		AckSteers:        &noAck,
	})
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")
	as := sessionFor(t, eng, th.ID)
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	as.mu.Lock()
	userSteer := as.pendingSteerID
	as.mu.Unlock()
	eng.armSteer(as, "notify-1", true)

	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply"))
	for _, id := range []string{userSteer, "notify-1"} {
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: id}})
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", " continues."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	want := []string{"Start", "Before steer.", "Change of plan", "Reply continues."}
	if len(msgs) != len(want) {
		t.Fatalf("got %d messages, want %d:%s", len(msgs), len(want), describeMessages(msgs))
	}
	for i, w := range want {
		if msgs[i].Text != w {
			t.Fatalf("message %d = %q, want %q:%s", i, msgs[i].Text, w, describeMessages(msgs))
		}
	}
	if eng.followUpPending(th.ID) {
		t.Fatal("answered steers armed a follow-up")
	}
}

// A steer confirmation arriving after its follow-up turn reopened the run must
// not split the follow-up's reply.
func TestLateSteerAckDuringFollowUpDoesNotSplit(t *testing.T) {
	ctx, eng, as, th, _ := startUnackedSteerThread(t)
	as.mu.Lock()
	steerID := as.pendingSteerID
	as.mu.Unlock()
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply"))
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: steerID}})
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", " continues."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, eng.store, eng, th.ID)
	if last := msgs[len(msgs)-1]; len(msgs) != 4 || last.Text != "Reply continues." {
		t.Fatalf("follow-up reply split by a late ack:%s", describeMessages(msgs))
	}
}
