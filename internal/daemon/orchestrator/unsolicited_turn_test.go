package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// settledFirstRun runs one turn to its end, including its queue drain, so
// that drain cannot take input the test queues later. It returns the run's
// ID. The mock provider then idles with its session live and, like Claude,
// does not confirm steers. more are the scripts of the turns after it; one
// without a script answers and ends by itself.
func settledFirstRun(t *testing.T, more ...provider.MockTurnScript) (context.Context, *store.Store, *Engine, *activeSession, protocol.Thread, string) {
	t.Helper()
	noAck := false
	ctx, st, eng, th := newSteerSplitThread(t, provider.MockTurnScript{TextChunks: []string{"First."}, AckSteers: &noAck}, more...)
	finished := make(chan struct{})
	eng.afterRunFinish = sync.OnceFunc(func() { close(finished) })
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("first run did not finish")
	}
	var runs []protocol.Run
	waitUntil(t, 3*time.Second, func() bool {
		var err error
		runs, err = st.ListRuns(ctx, th.ID)
		return err == nil && len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted &&
			!eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID)
	}, "first run did not settle")
	as := sessionFor(t, eng, th.ID)
	as.session.(*provider.MockSession).TakeLateSteers()
	return ctx, st, eng, as, th, runs[0].ID
}

func providerTurnStart() provider.AgentEvent {
	return provider.AgentEvent{Kind: provider.EventSessionStarted, SessionStarted: &provider.SessionStartedEvent{ProviderID: provider.MockDriverID}}
}

func runCount(t *testing.T, ctx context.Context, st *store.Store, threadID string) int {
	t.Helper()
	runs, err := st.ListRuns(ctx, threadID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	return len(runs)
}

// A turn the provider starts on its own between runs (Claude's system init
// after waking on a background task notification) streams into a run of its
// own, so its reply is persisted and settled instead of streaming run-less
// forever in the UI (#99).
func TestUnsolicitedProviderTurnOpensAndSettlesRun(t *testing.T) {
	ctx, st, eng, as, th, firstRunID := settledFirstRun(t)

	// Run-less output without a new provider turn (a background subagent's)
	// does not open a run.
	eng.handleProviderEvent(ctx, as, textEvent("api-sub-1", "Subagent output."))
	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatal("run-less output without a provider turn start made the thread busy")
	}

	eng.handleProviderEvent(ctx, as, providerTurnStart())
	if !eng.followUpPending(th.ID) {
		t.Fatal("provider turn start did not keep the thread busy")
	}
	const text = "A background task finished."
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", text))
	as.mu.Lock()
	adoptedRunID := as.activeRunID
	as.mu.Unlock()
	if adoptedRunID == "" || adoptedRunID == firstRunID {
		t.Fatalf("provider turn output ran in run %q (first run %q), want a new run", adoptedRunID, firstRunID)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(&protocol.TokenUsage{InputTokens: 3, OutputTokens: 4}))

	res, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var got *protocol.Message
	for i := range res.Messages {
		if res.Messages[i].Text == text {
			got = &res.Messages[i]
		}
	}
	if got == nil {
		t.Fatalf("provider turn reply was not persisted:%s", describeMessages(res.Messages))
	}
	if got.Status != "complete" || got.RunID != adoptedRunID || got.Usage == nil {
		t.Fatalf("provider turn reply: status=%q run=%q usage=%v, want complete in %q with usage", got.Status, got.RunID, got.Usage, adoptedRunID)
	}
	run, err := st.GetRun(ctx, adoptedRunID)
	if err != nil || run.Status != protocol.RunStatusCompleted {
		t.Fatalf("provider turn run status=%q err=%v, want completed", run.Status, err)
	}
	if run.StartedBy != protocol.RunByItself {
		t.Errorf("the provider's turn is by %q", run.StartedBy)
	}
	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatal("thread still busy after the provider turn settled")
	}
}

// Input sent between the provider's turn start and its first output steers
// into that turn rather than starting a run the provider turn would take over.
// The steer's reply lands after it, in the provider turn's run.
func TestSendDuringProviderTurnStartSteers(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.handleProviderEvent(ctx, as, providerTurnStart())

	const userText = "Sent before the provider turn's output"
	if _, err := eng.SendMessage(ctx, "cmd-gap", protocol.MessageSendParams{ThreadID: th.ID, Text: userText, StartedBy: protocol.RunByUser}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if eng.hasActiveRun(th.ID) {
		t.Fatal("a send during the provider turn start dispatched a turn of its own")
	}
	if got := countUserMessages(t, eng, th.ID, userText); got != 1 {
		t.Fatalf("steered user messages = %d, want 1", got)
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d, want only the first run before the provider turn's output", n)
	}
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.followUp != nil && len(as.followUp.extraSteers) == 1
	}, "steer was not written into the provider turn")

	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Handling the notification."))
	as.mu.Lock()
	providerRunID := as.activeRunID
	as.mu.Unlock()
	if providerRunID == "" {
		t.Fatal("provider turn output did not open a run")
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-3", "Answer to the user."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	msgs := settledMessages(t, ctx, st, eng, th.ID)
	userIdx, answerIdx := -1, -1
	for i, m := range msgs {
		switch m.Text {
		case userText:
			userIdx = i
		case "Answer to the user.":
			answerIdx = i
		}
	}
	if userIdx < 0 || answerIdx != len(msgs)-1 || answerIdx < userIdx {
		t.Fatalf("steer reply not last and after the steer:%s", describeMessages(msgs))
	}
	if a := msgs[answerIdx]; a.RunID != providerRunID || a.Status != "complete" {
		t.Fatalf("steer reply in run %q [%s], want complete in %q:%s", a.RunID, a.Status, providerRunID, describeMessages(msgs))
	}
	if run, err := st.GetRun(ctx, providerRunID); err != nil || run.Status != protocol.RunStatusCompleted || run.StartedBy != protocol.RunByUser {
		t.Fatalf("provider turn run = (%q by %q, %v), want completed, by the user", run.Status, run.StartedBy, err)
	}
	if n := runCount(t, ctx, st, th.ID); n != 2 {
		t.Fatalf("runs = %d, want 2", n)
	}
}

// The provider may confirm what the user sent before its turn says anything.
func TestConfirmedSteerMakesTheProviderTurnTheUsers(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "Look", StartedBy: protocol.RunByUser}); err != nil {
		t.Fatal(err)
	}
	steer := ""
	waitUntil(t, 3*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		if as.followUp != nil && len(as.followUp.extraSteers) == 1 {
			steer = as.followUp.extraSteers[0]
		}
		return steer != ""
	}, "no steer")
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventSteered, Steered: &provider.SteeredEvent{SteerID: steer}})
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "I looked."))
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	if runs, err := st.ListRuns(ctx, th.ID); err != nil || len(runs) != 2 || runs[1].StartedBy != protocol.RunByUser {
		t.Fatalf("runs = %+v, %v, want the second by the user", runs, err)
	}
}

// An interrupting send between the provider's turn start and its first output
// waits for that turn's result, so the late result can't settle the new run.
func TestInterruptDuringProviderTurnStartWaitsForResult(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t, provider.MockTurnScript{WaitUntilStopped: true})
	eng.handleProviderEvent(ctx, as, providerTurnStart())

	sent := make(chan error, 1)
	go func() {
		_, err := eng.SendMessage(ctx, "cmd-interrupt", protocol.MessageSendParams{ThreadID: th.ID, Text: "Stop that", Delivery: "interrupt"})
		sent <- err
	}()
	select {
	case err := <-sent:
		t.Fatalf("interrupt send returned before the provider turn ended (err=%v)", err)
	case <-time.After(150 * time.Millisecond):
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d before the provider turn's result, want 1", n)
	}

	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "interrupted"}})
	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("interrupt SendMessage: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("interrupt send did not start its turn after the provider turn's result")
	}
	waitUntil(t, 3*time.Second, func() bool { return runCount(t, ctx, st, th.ID) == 2 }, "interrupt did not start a run")
	runs, err := st.ListRuns(ctx, th.ID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if last := runs[len(runs)-1]; last.Status == protocol.RunStatusInterrupted || last.Status == protocol.RunStatusCompleted {
		t.Fatalf("the provider turn's result settled the user's new run: status %q", last.Status)
	}
}

// A provider turn whose first output takes longer than followUpWindow (a
// retry, a large context) still gets its run.
func TestProviderTurnFirstOutputAfterFollowUpWindow(t *testing.T) {
	ctx, _, eng, as, th, firstRunID := settledFirstRun(t)
	eng.followUpWindow = 20 * time.Millisecond
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	time.Sleep(100 * time.Millisecond)
	if !eng.followUpPending(th.ID) {
		t.Fatal("provider turn start expired after followUpWindow")
	}
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "Slow first token."))
	as.mu.Lock()
	runID := as.activeRunID
	as.mu.Unlock()
	if runID == "" || runID == firstRunID {
		t.Fatalf("late first output ran in run %q, want a new run", runID)
	}
}

// A steer only inferred as answered is answered by the provider's next turn:
// that turn's init must reopen the steer's run, not open a new one.
func TestProviderTurnStartReopensInferredSteerRun(t *testing.T) {
	ctx, eng, as, th := steerBetweenProviderMessages(t)
	as.mu.Lock()
	runID := as.activeRunID
	as.mu.Unlock()
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-3", "Answer to steer."))
	as.mu.Lock()
	reopened := as.activeRunID
	as.mu.Unlock()
	if reopened != runID {
		t.Fatalf("steer's reply ran in run %q, want the steer's run %q reopened", reopened, runID)
	}
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	runs, err := eng.store.ListRuns(ctx, th.ID)
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = (%d, %v), want 1", len(runs), err)
	}
}

// A provider turn that ends without output leaves no run or message behind.
func TestProviderTurnWithoutOutputLeavesNoRun(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	before, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}

	eng.handleProviderEvent(ctx, as, providerTurnStart())
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))

	if eng.hasActiveRun(th.ID) || eng.followUpPending(th.ID) {
		t.Fatal("thread still busy after a provider turn with no output")
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d, want 1", n)
	}
	after, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(after.Messages) != len(before.Messages) {
		t.Fatalf("messages %d -> %d, want none added:%s", len(before.Messages), len(after.Messages), describeMessages(after.Messages))
	}
}

// A provider turn start never followed by output or a result does not keep
// the thread busy past the watchdog.
func TestProviderTurnStartWithoutOutputExpires(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.turnStartWatch = 50 * time.Millisecond
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	if !eng.followUpPending(th.ID) {
		t.Fatal("provider turn start did not keep the thread busy")
	}
	waitUntil(t, 3*time.Second, func() bool { return !eng.followUpPending(th.ID) }, "provider turn start without output kept the thread busy")
	if eng.hasActiveRun(th.ID) {
		t.Fatal("expired provider turn start opened a run")
	}
	if n := runCount(t, ctx, st, th.ID); n != 1 {
		t.Fatalf("runs = %d, want 1", n)
	}
}

// A session start before the session has ended any turn is the provider's
// handshake (Codex and ACP send one when the session opens; so does the mock)
// or the start of the turn being dispatched: it never arms a provider turn,
// so nothing can be left armed if that dispatch then fails.
func TestHandshakeSessionStartDoesNotArmProviderTurn(t *testing.T) {
	ctx, _, eng, th := startSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	waitUntil(t, 3*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not start")
	if eng.followUpPending(th.ID) {
		t.Fatal("the mock's handshake session start left a follow-up armed next to the run")
	}

	// A fresh session's handshake, with no turn dispatched after it (as when
	// the dispatch's message write fails), arms nothing.
	fresh := &activeSession{threadID: "th-handshake"}
	eng.handleProviderEvent(ctx, fresh, providerTurnStart())
	fresh.mu.Lock()
	armed := fresh.followUp != nil
	fresh.mu.Unlock()
	if armed {
		t.Fatal("a handshake session start armed a provider turn")
	}
}

// Input queued while a provider turn holds the thread is dispatched when that
// turn ends without output, or when its start expires.
func TestQueuedDuringProviderTurnStartDrainsWithoutOutput(t *testing.T) {
	for _, tc := range []struct {
		name string
		end  func(ctx context.Context, eng *Engine, as *activeSession)
	}{
		{"result", func(ctx context.Context, eng *Engine, as *activeSession) {
			eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
		}},
		{"watchdog", func(_ context.Context, _ *Engine, as *activeSession) {
			fireProviderTurnWatchdog(as)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st, eng, as, th, _ := settledFirstRun(t)
			// The watchdog fires only when the test fires it, after the send
			// has queued.
			eng.turnStartWatch = time.Hour
			eng.handleProviderEvent(ctx, as, providerTurnStart())
			const text = "Queued during the provider turn"
			if _, err := eng.SendMessage(ctx, "cmd-queue", protocol.MessageSendParams{ThreadID: th.ID, Text: text, Delivery: "queue"}); err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			if q, _ := st.ListQueuedMessages(ctx, th.ID); len(q) != 1 {
				t.Fatalf("queued = %d, want 1", len(q))
			}

			tc.end(ctx, eng, as)
			waitUntil(t, 3*time.Second, func() bool {
				q, _ := st.ListQueuedMessages(ctx, th.ID)
				return len(q) == 0 && countUserMessages(t, eng, th.ID, text) == 1 && runCount(t, ctx, st, th.ID) == 2
			}, "queued message was not dispatched after the provider turn ended")
		})
	}
}

// fireProviderTurnWatchdog expires the armed provider turn start now.
func fireProviderTurnWatchdog(as *activeSession) {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.followUp.timer.Reset(0)
}

// A send that saw the provider turn holding the thread queues behind it even
// when the turn's watchdog fires before the queued row is written: the drain
// waits for the send, so the message is not stranded in the queue.
func TestProviderTurnWatchdogDrainWaitsForInFlightSend(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.turnStartWatch = time.Hour
	eng.handleProviderEvent(ctx, as, providerTurnStart())

	// The send holds the thread lock between its busy check and the enqueue.
	unlock := eng.threadLocks.Lock(th.ID)
	fireProviderTurnWatchdog(as)
	waitUntil(t, 3*time.Second, func() bool { return !eng.followUpPending(th.ID) }, "watchdog did not disarm the provider turn")
	const text = "Queued while the watchdog fired"
	_, err := eng.enqueueMessageLocked(ctx, "cmd-queue", th, protocol.MessageSendParams{ThreadID: th.ID, Text: text, Delivery: "queue"})
	unlock()
	if err != nil {
		t.Fatalf("enqueueMessageLocked: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		q, _ := st.ListQueuedMessages(ctx, th.ID)
		return len(q) == 0 && countUserMessages(t, eng, th.ID, text) == 1 && runCount(t, ctx, st, th.ID) == 2
	}, "message queued while the watchdog fired was stranded in the queue")
}

// A send that saw a run holding the thread queues behind it even when the run
// ends before the queued row is written: the run's drain waits for the send,
// so the message is not stranded in the queue.
func TestRunEndDrainWaitsForInFlightSend(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.turnStartWatch = time.Hour
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-2", "A background task finished."))
	if !eng.hasActiveRun(th.ID) {
		t.Fatal("provider turn output did not open a run")
	}

	// The send holds the thread lock between its busy check and the enqueue.
	unlock := eng.threadLocks.Lock(th.ID)
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	const text = "Queued while the run ended"
	_, err := eng.enqueueMessageLocked(ctx, "cmd-queue", th, protocol.MessageSendParams{ThreadID: th.ID, Text: text, Delivery: "queue"})
	unlock()
	if err != nil {
		t.Fatalf("enqueueMessageLocked: %v", err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		q, _ := st.ListQueuedMessages(ctx, th.ID)
		return len(q) == 0 && countUserMessages(t, eng, th.ID, text) == 1 && runCount(t, ctx, st, th.ID) == 3
	}, "message queued while the run ended was stranded in the queue")
}

// A provider turn that ends with no output but not cleanly (an interrupt's
// teardown aborts it, or it fails) leaves queued input queued, as a run that
// did not complete does.
func TestQueuedDuringProviderTurnStartStaysQueuedAfterUncleanEnd(t *testing.T) {
	for _, outcome := range []string{"interrupted", "aborted", "error"} {
		t.Run(outcome, func(t *testing.T) {
			ctx, st, eng, as, th, _ := settledFirstRun(t)
			eng.handleProviderEvent(ctx, as, providerTurnStart())
			if _, err := eng.SendMessage(ctx, "cmd-queue", protocol.MessageSendParams{ThreadID: th.ID, Text: "Queued", Delivery: "queue"}); err != nil {
				t.Fatalf("SendMessage: %v", err)
			}
			eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: outcome, Error: "boom"}})
			if eng.followUpPending(th.ID) {
				t.Fatal("the provider turn's end did not disarm it")
			}
			time.Sleep(150 * time.Millisecond)
			if q, _ := st.ListQueuedMessages(ctx, th.ID); len(q) != 1 {
				t.Fatalf("queued = %d after a %s end, want the message still queued", len(q), outcome)
			}
			if n := runCount(t, ctx, st, th.ID); n != 1 {
				t.Fatalf("runs = %d after a %s end, want 1", n, outcome)
			}
		})
	}
}
