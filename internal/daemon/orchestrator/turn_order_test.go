package orchestrator

import (
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The hub notes where in a reply its thoughts and calls came, tells the apps as
// it happens, and keeps it, also in a fork.
func TestTurnKeepsItsOrder(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	var as *activeSession
	send := func(ev provider.AgentEvent) { eng.handleProviderEvent(ctx, as, ev) }
	think := func(block, s string) {
		send(provider.AgentEvent{Kind: provider.EventReasoningDelta, ReasoningDelta: &provider.ReasoningDeltaEvent{BlockID: block, Delta: s}})
	}
	say := func(block, s string) {
		send(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{BlockID: block, Delta: s}})
	}
	call := func(tc provider.ToolCallUpdateEvent, mid bool) {
		tc.Phase = protocol.TurnPhaseDone
		send(provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &tc, MidBlock: mid})
	}
	awaitTurnSent(t, eng, th.ID)
	as = eng.liveSession(th.ID)

	think("r1", "Hm.")
	say("t1", "One.")
	call(provider.ToolCallUpdateEvent{ItemID: "task", Kind: protocol.TurnItemSubagent, ToolName: "Task"}, false)
	think("r2", "Oh")
	think("r2", ".")
	say("t2", "Tw")
	call(provider.ToolCallUpdateEvent{ItemID: "mid", Kind: protocol.TurnItemCommand, ToolName: "Bash"}, true)
	as.mu.Lock()
	as.unconfirmedAnswers = as.activeRunID
	as.mu.Unlock()
	call(provider.ToolCallUpdateEvent{ItemID: "said", ParentID: "task", Kind: protocol.TurnItemSubagentText, OutputPreview: "Start" + strings.Repeat("é", maxSubagentText)}, true)
	as.mu.Lock()
	if as.unconfirmedAnswers == "" {
		t.Error("a subagent's text says that the agent has the user's answer")
	}
	as.unconfirmedAnswers = ""
	as.mu.Unlock()
	say("t2", "o.")
	send(turnEndEvent(nil))

	list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	reply := list.Messages[len(list.Messages)-1]
	if reply.Text != "One.\n\nTwo." || reply.Reasoning != "Hm.\n\nOh." {
		t.Fatalf("reply %q, reasoning %q", reply.Text, reply.Reasoning)
	}
	if len(reply.Thoughts) != 2 || reply.Thoughts[0] != (protocol.Thought{}) || reply.Thoughts[1] != (protocol.Thought{At: 3, Text: 4}) {
		t.Errorf("thoughts %v", reply.Thoughts)
	}
	items := map[string]protocol.TurnItem{}
	for _, it := range list.TurnItems {
		items[it.ID] = it
	}
	if p := items["task"].Place; p == nil || *p != (protocol.Place{Text: 4, Thought: 3}) {
		t.Errorf("the first call is at %v", p)
	}
	if p := items["mid"].Place; p == nil || p.Text != 4 {
		t.Errorf("a call in the middle of a text is at %v, want before that text", p)
	}
	if said := items["said"]; said.ParentID != "task" || said.Place != nil || !strings.HasPrefix(said.OutputPreview, "Start") || len(said.OutputPreview) < maxSubagentText || len(said.OutputPreview) > maxSubagentText+len("…") {
		t.Errorf("the subagent's text is under %q at %v with %d bytes", said.ParentID, said.Place, len(said.OutputPreview))
	}

	var thoughts []protocol.Thought
	told := map[string]protocol.ToolActivityDelta{}
	for done := false; !done; {
		select {
		case ev := <-sub.Events():
			switch d := ev.Delta; {
			case d == nil:
			case d.Reasoning != nil && d.Reasoning.Thought != nil:
				if n := len(thoughts); n == 0 || thoughts[n-1] != *d.Reasoning.Thought {
					thoughts = append(thoughts, *d.Reasoning.Thought)
				}
			case d.ToolActivity != nil:
				told[d.ToolActivity.ItemID] = *d.ToolActivity
			case d.Kind == protocol.DeltaRunEnd:
				done = true
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the run did not end")
		}
	}
	if len(thoughts) != 2 || thoughts[1] != reply.Thoughts[1] {
		t.Errorf("apps were told of the thoughts %v", thoughts)
	}
	if d := told["task"]; d.Place == nil || *d.Place != *items["task"].Place || d.MessageID != reply.ID || told["said"].ParentID != "task" {
		t.Errorf("apps were told %+v and %+v", d, told["said"])
	}

	fork, err := st.ForkThread(ctx, protocol.ThreadForkParams{ThreadID: th.ID})
	if err != nil {
		t.Fatalf("ForkThread: %v", err)
	}
	copied, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: fork.ID, Limit: 50})
	if err != nil || len(copied.Messages) == 0 || len(copied.Messages[len(copied.Messages)-1].Thoughts) != 2 {
		t.Errorf("the fork has %+v, %v", copied.Messages, err)
	}
}

// An ACP agent can go on with a message after a call, in the middle of a secret.
// The call's place is then a few bytes off, but the text is whole, live and
// stored, and the secret is hidden in both.
func TestSecretCutByACall(t *testing.T) {
	const begun, rest = "hunter-22-and-quite-some", "-more-of-it"
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true}, func(e *Engine, _ protocol.Thread) {
		e.SetExtraRedactions(func() map[string]string { return map[string]string{"KEY": begun + rest} })
	})
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	awaitTurnSent(t, eng, th.ID)
	as := eng.liveSession(th.ID)
	send := func(ev provider.AgentEvent) { eng.handleProviderEvent(ctx, as, ev) }
	say := func(s string) {
		send(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{BlockID: "y", Delta: s}})
	}
	say("It is " + begun)
	send(provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{ItemID: "ran", Kind: protocol.TurnItemCommand, ToolName: "Bash", Phase: protocol.TurnPhaseDone}})
	say(rest + ". Then more.")
	send(turnEndEvent(nil))

	const want = "It is [KEY]. Then more."
	list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if got := list.Messages[len(list.Messages)-1].Text; got != want {
		t.Errorf("stored %q, want %q", got, want)
	}
	if len(list.TurnItems) != 1 || list.TurnItems[0].Place == nil {
		t.Errorf("calls %+v, want one with a place", list.TurnItems)
	}
	live := ""
	for done := false; !done; {
		select {
		case ev := <-sub.Events():
			switch d := ev.Delta; {
			case d == nil:
			case d.Text != nil && d.Text.Delta != "":
				if d.Text.Offset == nil || *d.Text.Offset != len(live) {
					t.Errorf("%q came at %v after %q", d.Text.Delta, d.Text.Offset, live)
				}
				live += d.Text.Delta
			case d.Kind == protocol.DeltaRunEnd:
				done = true
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the run did not end")
		}
	}
	if live != want {
		t.Errorf("live %q, want %q", live, want)
	}
}

// Pieces of two thoughts must not reach an app as one: it would not know that
// text goes between them.
func TestThoughtsAreNotMerged(t *testing.T) {
	piece := func(at int, delta string, block protocol.Thought) protocol.RealtimeEvent {
		return protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaReasoningDelta,
			Reasoning: &protocol.ReasoningDelta{MessageID: "m", Delta: delta, Offset: &at, Thought: &block}}}
	}
	first, second := protocol.Thought{}, protocol.Thought{At: 2, Text: 5}
	if !continues(piece(0, "A", first), piece(1, ".", first)) {
		t.Error("pieces of one thought stay apart")
	}
	if continues(piece(0, "A.", first), piece(2, "B", second)) {
		t.Error("two thoughts are merged")
	}
}

// A subagent that works on after the turn doesn't answer the steer that the
// thread waits for, and its steps stay with the call that started it.
func TestSubagentStepAfterTheTurn(t *testing.T) {
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	awaitTurnSent(t, eng, th.ID)
	as := eng.liveSession(th.ID)
	call := func(tc provider.ToolCallUpdateEvent) {
		tc.Phase = protocol.TurnPhaseDone
		eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &tc})
	}
	call(provider.ToolCallUpdateEvent{ItemID: "task", Kind: protocol.TurnItemSubagent, ToolName: "Task"})
	eng.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
		ItemID: "ran", ParentID: "task", Kind: protocol.TurnItemCommand, ToolName: "Bash", Phase: protocol.TurnPhaseRunning}})
	eng.handleProviderEvent(ctx, as, turnEndEvent(nil))
	waitUntil(t, 3*time.Second, func() bool { return !eng.hasActiveRun(th.ID) }, "the turn did not end")
	task, err := st.GetTurnItem(ctx, "task")
	if err != nil {
		t.Fatal(err)
	}
	if ran, err := st.GetTurnItem(ctx, "ran"); err != nil || ran.Phase != protocol.TurnPhaseRunning {
		t.Errorf("the subagent's command is %q after the turn (%v), want it running", ran.Phase, err)
	}
	waits := &followUpTurn{runID: task.RunID, steerID: "steer"}
	as.mu.Lock()
	as.followUp = waits
	as.mu.Unlock()

	call(provider.ToolCallUpdateEvent{ItemID: "said", ParentID: "task", Kind: protocol.TurnItemSubagentText, OutputPreview: "Still at it."})
	call(provider.ToolCallUpdateEvent{ItemID: "ran", ParentID: "task", Kind: protocol.TurnItemCommand, ToolName: "Bash", OutputPreview: "built"})
	if ran, err := st.GetTurnItem(ctx, "ran"); err != nil || ran.Phase != protocol.TurnPhaseDone || ran.OutputPreview != "built" {
		t.Errorf("the command ended as %q with %q (%v)", ran.Phase, ran.OutputPreview, err)
	}

	as.mu.Lock()
	open, active := as.followUp == waits && !waits.opening, as.activeRunID
	as.followUp = nil
	as.mu.Unlock()
	if !open || active != "" {
		t.Errorf("the subagent's text answered the steer: waiting %v, active run %q", open, active)
	}
	if said, err := st.GetTurnItem(ctx, "said"); err != nil || said.MessageID != task.MessageID || said.RunID != task.RunID || said.MessageID == "" {
		t.Errorf("the step is in message %q of run %q, its call in %q of %q (%v)", said.MessageID, said.RunID, task.MessageID, task.RunID, err)
	}
}

// Text that waits, as it may be the start of a longer secret, counts with the
// length that it has once it is hidden.
func TestPlaceAfterHeldSecret(t *testing.T) {
	const short = "hunter-22-and-quite-some-more-of-it"
	ctx, st, eng, th := startInterleaveThread(t, provider.MockTurnScript{WaitUntilStopped: true}, func(e *Engine, _ protocol.Thread) {
		e.SetExtraRedactions(func() map[string]string { return map[string]string{"A": short, "B": short + "-longer"} })
	})
	awaitTurnSent(t, eng, th.ID)
	as := eng.liveSession(th.ID)
	send := func(ev provider.AgentEvent) { eng.handleProviderEvent(ctx, as, ev) }
	send(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{BlockID: "t1", Delta: "It is " + short}})
	send(provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{ItemID: "ran", Kind: protocol.TurnItemCommand, ToolName: "Bash", Phase: protocol.TurnPhaseDone}})
	send(provider.AgentEvent{Kind: provider.EventReasoningDelta, ReasoningDelta: &provider.ReasoningDeltaEvent{BlockID: "r1", Delta: "Hm."}})
	send(provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{BlockID: "t2", Delta: "Next."}})
	send(turnEndEvent(nil))
	list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	reply := list.Messages[len(list.Messages)-1]
	before, _, ok := strings.Cut(reply.Text, "\n\nNext.")
	if !ok || strings.Contains(before, "hunter") {
		t.Fatalf("reply %q", reply.Text)
	}
	ran, err := st.GetTurnItem(ctx, "ran")
	if err != nil || ran.Place == nil || ran.Place.Text != len(before) {
		t.Errorf("the call is at %+v (%v), want %d", ran.Place, err, len(before))
	}
	if len(reply.Thoughts) != 1 || reply.Thoughts[0].Text != len(before) {
		t.Errorf("thoughts %v, want one at %d", reply.Thoughts, len(before))
	}
}

// awaitTurnSent waits until the agent has been given the turn. Until then the
// hub takes an end of turn for that of an earlier one.
func awaitTurnSent(t *testing.T, eng *Engine, threadID string) {
	t.Helper()
	waitUntil(t, 10*time.Second, func() bool {
		as := eng.liveSession(threadID)
		if as == nil {
			return false
		}
		as.mu.Lock()
		defer as.mu.Unlock()
		return as.activeRunID != "" && !as.turnUnsent
	}, "the turn was not sent")
}
