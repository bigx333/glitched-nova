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
	// The follow-up answers both steers, so the run then waits for a turn
	// answering the second; the test expires that wait itself.
	eng.followUpWindow = time.Minute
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
	as.mu.Lock()
	fu := as.followUp
	as.mu.Unlock()
	if fu == nil {
		t.Fatal("follow-up for the second steer was not armed")
	}
	if q, _ := st.ListQueuedMessages(ctx, th.ID); len(q) != 1 {
		t.Fatalf("queue drained while the second steer was awaited: %+v", q)
	}
	eng.expireFollowUp(as, fu)
	waitUntil(t, 3*time.Second, func() bool {
		q, _ := st.ListQueuedMessages(ctx, th.ID)
		return len(q) == 0
	}, "queue was not drained after the follow-up expired")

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
				if start := ev.Delta.RunStart; start == nil || start.LivePermissionMode == "" {
					t.Fatalf("reopened without live access: %+v", start)
				}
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
	res, err := eng.startTurnLocked(ctx, "cmd-new", thread, protocol.MessageSendParams{ThreadID: th.ID, Text: "New turn"}, thread.ProviderID, thread.ModelID, thread.Effort, thread.Speed, thread.PermissionMode, nil)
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

// runEndCounter counts run-end hook calls for one run.
type runEndCounter struct {
	mu    sync.Mutex
	count int
}

func countRunEnds(eng *Engine, runID *string) *runEndCounter {
	c := &runEndCounter{}
	eng.AddOnThreadRunEnd(func(_, endedRun string, _ protocol.RunStatus, _ string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if endedRun == *runID {
			c.count++
		}
	})
	return c
}

func (c *runEndCounter) get() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.count
}

// startSelfEndingSteerThread steers into a turn the provider then ends on its
// own with the steer unanswered, leaving a follow-up armed.
func startSelfEndingSteerThread(t *testing.T, window time.Duration, more ...provider.MockTurnScript) (context.Context, *Engine, *activeSession, protocol.Thread, string) {
	t.Helper()
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{
		TextChunks: []string{"Before steer.", " Done."},
		StepDelay:  200 * time.Millisecond,
		AckSteers:  &noAck,
	}, more...)
	eng.followUpWindow = window
	waitUntil(t, 3*time.Second, func() bool { return streamedText(eng, th.ID) == "Before steer." }, "pre-steer text did not stream")
	as := sessionFor(t, eng, th.ID)
	running, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	waitUntil(t, 3*time.Second, func() bool { return eng.followUpPending(th.ID) }, "follow-up was not armed at the provider turn end")
	return ctx, eng, as, th, running.ActiveRunID
}

// A session that exits between turns emits no turn end. The run waiting for a
// follow-up must end then, once, and its expiry must not fire later in the
// middle of the run that re-sends the unanswered steer.
func TestSessionExitWhileFollowUpArmedEndsRunOnce(t *testing.T) {
	ctx, eng, as, th, runID := startSelfEndingSteerThread(t, 200*time.Millisecond, provider.MockTurnScript{WaitUntilStopped: true})
	ends := countRunEnds(eng, &runID)
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()

	if err := mockAdapter(t, eng).Sessions()[0].Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-as.pumpDone
	if eng.followUpPending(th.ID) || ends.get() != 1 {
		t.Fatalf("after session exit: follow-up pending=%v, run ends=%d; want ended once", eng.followUpPending(th.ID), ends.get())
	}
	// The unanswered steer is re-sent as a new run.
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := eng.store.ListRuns(ctx, th.ID)
		return len(runs) == 2
	}, "unanswered steer was not re-sent")
	time.Sleep(400 * time.Millisecond) // past the follow-up window

	if got := ends.get(); got != 1 {
		t.Fatalf("run end announced %d times, want once", got)
	}
	runEnds := 0
	for drained := false; !drained; {
		select {
		case ev := <-sub.Events():
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaRunEnd && ev.Delta.RunID == runID {
				runEnds++
			}
		default:
			drained = true
		}
	}
	if runEnds != 1 {
		t.Fatalf("published %d RunEnd for the old run, want 1", runEnds)
	}
}

// A steer written while a follow-up is awaited is answered by a turn of its
// own: the run waits for it too and keeps its reply.
func TestSteerWhileFollowUpArmedIsAnsweredInItsOwnTurn(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	ends := countRunEnds(eng, &runID)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if _, err := eng.SendMessage(ctx, "cmd-second", protocol.MessageSendParams{ThreadID: th.ID, Text: "Second steer"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.followUp != nil && len(as.followUp.extraSteers) == 1
	}, "second steer was not tracked on the follow-up")

	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Answer one."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if !eng.followUpPending(th.ID) || ends.get() != 0 {
		t.Fatalf("after the first follow-up: pending=%v ends=%d, want still waiting", eng.followUpPending(th.ID), ends.get())
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-3", "Answer two."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, eng.store, eng, th.ID)
	want := []string{"Start", "Before steer.", "Change of plan", "Second steer", "Answer one.", "Answer two."}
	if len(msgs) != len(want) {
		t.Fatalf("got %d messages, want %d:%s", len(msgs), len(want), describeMessages(msgs))
	}
	for i, w := range want {
		if msgs[i].Text != w {
			t.Fatalf("message %d = %q, want %q:%s", i, msgs[i].Text, w, describeMessages(msgs))
		}
	}
	if msgs[5].RunID != runID || ends.get() != 1 {
		t.Fatalf("second answer run %q (want %q), run ends %d (want 1)", msgs[5].RunID, runID, ends.get())
	}
}

// Stopping the thread ends a run waiting for a follow-up right away, without
// draining the queue.
func TestStopThreadFinishesArmedFollowUp(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	ends := countRunEnds(eng, &runID)
	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if err := eng.StopThread(ctx, "cmd-stop", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatalf("StopThread: %v", err)
	}
	if eng.followUpPending(th.ID) || ends.get() != 1 {
		t.Fatalf("after stop: pending=%v ends=%d, want ended once", eng.followUpPending(th.ID), ends.get())
	}
	time.Sleep(100 * time.Millisecond)
	if q, _ := eng.store.ListQueuedMessages(ctx, th.ID); len(q) != 1 {
		t.Fatalf("stop drained the queue: %+v", q)
	}
}

// Shutdown ends runs waiting for a follow-up before it returns.
func TestShutdownFinishesArmedFollowUp(t *testing.T) {
	ctx, eng, as, _, runID := startUnackedSteerThread(t)
	ends := countRunEnds(eng, &runID)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if err := eng.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if got := ends.get(); got != 1 {
		t.Fatalf("run end announced %d times by shutdown, want once", got)
	}
}

// A turn dispatched while a follow-up is armed ends the waiting run without
// draining the queue into a send that would race the new turn.
func TestDispatchOverArmedFollowUpDoesNotDrainQueue(t *testing.T) {
	ctx, eng, _, th, runID := startSelfEndingSteerThread(t, time.Minute, provider.MockTurnScript{WaitUntilStopped: true})
	st := eng.store
	ends := countRunEnds(eng, &runID)
	if _, err := st.EnqueueMessage(ctx, protocol.QueuedMessage{ThreadID: th.ID, Text: "Queued for later", Mode: "queue"}); err != nil {
		t.Fatalf("EnqueueMessage: %v", err)
	}
	thread, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	res, err := eng.startTurnLocked(ctx, "cmd-new", thread, protocol.MessageSendParams{ThreadID: th.ID, Text: "New turn"}, thread.ProviderID, thread.ModelID, thread.Effort, thread.Speed, thread.PermissionMode, nil)
	if err != nil {
		t.Fatalf("startTurnLocked: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		run, err := st.GetRun(ctx, res.Message.RunID)
		return err == nil && run.Status == protocol.RunStatusRunning
	}, "new turn was not dispatched")
	time.Sleep(100 * time.Millisecond)
	if eng.followUpPending(th.ID) || ends.get() != 1 {
		t.Fatalf("after dispatch: pending=%v ends=%d, want the waiting run ended once", eng.followUpPending(th.ID), ends.get())
	}
	if q, _ := st.ListQueuedMessages(ctx, th.ID); len(q) != 1 {
		t.Fatalf("dispatch drained the queue: %+v", q)
	}
}

// A rejected steer leaves other pending steers pending.
func TestRejectedSteerKeepsOtherPendingSteers(t *testing.T) {
	ctx, eng, as, _, _ := startUnackedSteerThread(t)
	_ = ctx
	as.mu.Lock()
	first := as.pendingSteerID
	as.mu.Unlock()
	eng.armSteer(as, "rejected", false)
	eng.disarmSteer(as, "rejected")
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.pendingSteerID != first || len(as.pendingSteerIDs) != 1 || !as.pendingSteerSplit {
		t.Fatalf("pending after rejecting one steer = %q %v split=%v, want %q", as.pendingSteerID, as.pendingSteerIDs, as.pendingSteerSplit, first)
	}
}

// A follow-up expiring on a session that has closed ends the run without
// draining the queue into whatever runs next.
func TestFollowUpExpiryOnClosedSessionDoesNotDrain(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	eng.followUpWindow = 100 * time.Millisecond
	ends := countRunEnds(eng, &runID)
	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	queued, _ := eng.store.ListQueuedMessages(ctx, th.ID)
	if len(queued) != 1 {
		t.Fatalf("queue = %+v, want 1 item", queued)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	as.mu.Lock()
	as.closed = true
	as.mu.Unlock()
	waitUntil(t, 3*time.Second, func() bool { return ends.get() == 1 }, "run did not end at expiry")
	time.Sleep(100 * time.Millisecond)
	// A drain would dequeue the item (and possibly queue its text again).
	if q, _ := eng.store.ListQueuedMessages(ctx, th.ID); len(q) != 1 || q[0].ID != queued[0].ID {
		t.Fatalf("expiry on a closed session drained the queue: %+v", q)
	}
}

// Input sent while a follow-up's message is being written must still steer:
// the thread stays busy until the reopened run is claimed.
func TestSendWhileFollowUpReopensSteers(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	eng.followUpWindow = 200 * time.Millisecond
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	var res protocol.MessageSendResult
	var sendErr error
	var busy bool
	eng.beforeFollowUpReopen = func() {
		eng.beforeFollowUpReopen = nil
		busy = eng.followUpPending(th.ID)
		res, sendErr = eng.SendMessage(ctx, "cmd-gap", protocol.MessageSendParams{ThreadID: th.ID, Text: "Sent mid-reopen"})
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply."))
	if sendErr != nil || !busy {
		t.Fatalf("send in the reopen gap: busy=%v err=%v", busy, sendErr)
	}
	if res.Message == nil || res.Queued != nil {
		t.Fatalf("send in the reopen gap = %+v, want it steered", res)
	}
	if runs, _ := eng.store.ListRuns(ctx, th.ID); len(runs) != 1 {
		t.Fatalf("send in the reopen gap started a run: %d runs", len(runs))
	}
	as.mu.Lock()
	active := as.activeRunID
	as.mu.Unlock()
	if active != runID {
		t.Fatalf("follow-up output claimed by run %q, want %q", active, runID)
	}
}

// A stop landing while a follow-up's message is being written ends the run;
// the message nothing streamed into is deleted and clients are told.
func TestStopDuringFollowUpReopenDeletesUnusedMessage(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	ends := countRunEnds(eng, &runID)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	eng.beforeFollowUpReopen = func() {
		eng.beforeFollowUpReopen = nil
		if err := eng.StopThread(ctx, "cmd-stop", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
			t.Errorf("StopThread: %v", err)
		}
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Reply."))
	if eng.hasActiveRun(th.ID) || ends.get() != 1 {
		t.Fatalf("after stop in the reopen gap: active=%v ends=%d, want ended once and not reopened", eng.hasActiveRun(th.ID), ends.get())
	}

	var deleted string
	deadline := time.After(time.Second)
	for deleted == "" {
		select {
		case ev := <-sub.Events():
			if ev.Hint != nil && ev.Hint.Table == protocol.TableMessages && ev.Hint.Op == protocol.HintDelete {
				deleted = ev.Hint.EntityID
			}
		case <-deadline:
			t.Fatal("no message delete hint for the unused follow-up message")
		}
	}
	msgs, err := eng.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	for _, m := range msgs.Messages {
		if m.ID == deleted {
			t.Fatalf("deleted message %q still stored:%s", deleted, describeMessages(msgs.Messages))
		}
	}
}

// A steer written between two provider messages: the second was already in
// flight, so it doesn't answer the steer even though it follows it. Claude
// answers in a turn after the run settled, and that reply must be kept.
func TestSteerBetweenProviderMessagesAnsweredAfterTurnEnd(t *testing.T) {
	noAck := false
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
	waitUntil(t, 3*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not start")
	as := sessionFor(t, eng, th.ID)
	running, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	runID := running.ActiveRunID

	eng.handleProviderEvent(ctx, as, textEvent("api-msg-1", "Looking."))
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Done."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-3", "Answer to steer."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	last := msgs[len(msgs)-1]
	if last.Text != "Answer to steer." || last.RunID != runID || last.Status != "complete" {
		t.Fatalf("late answer = %q run %q [%s], want complete in run %q:%s", last.Text, last.RunID, last.Status, runID, describeMessages(msgs))
	}
	steerIdx := -1
	for i, m := range msgs {
		if m.Text == "Change of plan" {
			steerIdx = i
		}
	}
	if steerIdx < 0 || steerIdx > len(msgs)-2 {
		t.Fatalf("late answer not after the steered message:%s", describeMessages(msgs))
	}
	if run, err := st.GetRun(ctx, runID); err != nil || run.Status != protocol.RunStatusCompleted {
		t.Fatalf("run = (%+v, %v), want completed", run, err)
	}
	// Only one late reopen: output after that turn is not taken as an answer.
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-4", "stray"))
	if eng.hasActiveRun(th.ID) {
		t.Fatal("stray output reopened the run a second time")
	}
}

// A follow-up taken (here by a stop) while the settle that armed it is still
// finishing ends the run without draining the queue.
func TestFollowUpTakenDuringSettleDoesNotDrain(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	ends := countRunEnds(eng, &runID)
	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	queued, _ := eng.store.ListQueuedMessages(ctx, th.ID)
	if len(queued) != 1 {
		t.Fatalf("queue = %+v, want 1 item", queued)
	}
	eng.beforeFollowUpFinishSet = func() {
		eng.beforeFollowUpFinishSet = nil
		eng.finishThreadFollowUp(th.ID)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if eng.followUpPending(th.ID) || ends.get() != 1 {
		t.Fatalf("after the follow-up was taken mid-settle: pending=%v ends=%d, want ended once", eng.followUpPending(th.ID), ends.get())
	}
	time.Sleep(100 * time.Millisecond)
	if q, _ := eng.store.ListQueuedMessages(ctx, th.ID); len(q) != 1 || q[0].ID != queued[0].ID {
		t.Fatalf("follow-up taken mid-settle drained the queue: %+v", q)
	}
}

// A steer rejected while the settle that armed its follow-up is still
// finishing ends the run and, like any rejected steer, drains the queue.
func TestSteerRejectedDuringSettleDrains(t *testing.T) {
	ctx, eng, as, th, runID := startUnackedSteerThread(t)
	ends := countRunEnds(eng, &runID)
	if _, err := eng.SendMessage(ctx, "cmd-q", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued for later", Delivery: "queue"}); err != nil {
		t.Fatalf("queue SendMessage: %v", err)
	}
	queued, _ := eng.store.ListQueuedMessages(ctx, th.ID)
	if len(queued) != 1 {
		t.Fatalf("queue = %+v, want 1 item", queued)
	}
	as.mu.Lock()
	steerID := as.pendingSteerID
	as.mu.Unlock()
	eng.beforeFollowUpFinishSet = func() {
		eng.beforeFollowUpFinishSet = nil
		eng.disarmSteer(as, steerID)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if eng.followUpPending(th.ID) || ends.get() != 1 {
		t.Fatalf("after the steer was rejected mid-settle: pending=%v ends=%d, want ended once", eng.followUpPending(th.ID), ends.get())
	}
	waitUntil(t, 3*time.Second, func() bool {
		q, _ := eng.store.ListQueuedMessages(ctx, th.ID)
		return len(q) == 0 || q[0].ID != queued[0].ID
	}, "steer rejected mid-settle did not drain the queue")
}

// steerBetweenProviderMessages runs a turn in which a steer's answer is only
// inferred (output from a later provider message), then settles it.
func steerBetweenProviderMessages(t *testing.T) (context.Context, *Engine, *activeSession, protocol.Thread) {
	t.Helper()
	noAck := false
	ctx, _, eng, th := startSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &noAck})
	waitUntil(t, 3*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not start")
	as := sessionFor(t, eng, th.ID)
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-1", "Looking."))
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Change of plan")
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Done."))
	return ctx, eng, as, th
}

// Run-less output long after the settle is not a late answer to an inferred
// steer: the reopen allowance lasts followUpWindow.
func TestInferredSteerReopenExpires(t *testing.T) {
	ctx, eng, as, th := steerBetweenProviderMessages(t)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	as.mu.Lock()
	as.lastSettledAt = as.lastSettledAt.Add(-2 * eng.followUpWindow)
	as.mu.Unlock()
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-3", "Much later."))
	if eng.hasActiveRun(th.ID) {
		t.Fatal("output after followUpWindow reopened the settled run")
	}
}

// A provider confirming the steer inside the run means it was answered there,
// so later run-less output does not reopen the run.
func TestConfirmedSteerDropsInferredReopen(t *testing.T) {
	ctx, eng, as, th := steerBetweenProviderMessages(t)
	as.mu.Lock()
	steerIDs := append([]string(nil), as.inferredSteerIDs...)
	as.mu.Unlock()
	if len(steerIDs) != 1 {
		t.Fatalf("inferred steers = %v, want 1", steerIDs)
	}
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: steerIDs[0]}})
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-3", "Unrelated."))
	if eng.hasActiveRun(th.ID) {
		t.Fatal("output after a confirmed steer reopened the settled run")
	}
}
