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
	waitUntil(t, 3*time.Second, func() bool { id, _ := activeSessionState(eng, th.ID); return id != "" }, "the turn did not start")
	as = eng.liveSession(th.ID)

	think("r1", "Hm.")
	say("t1", "One.")
	call(provider.ToolCallUpdateEvent{ItemID: "task", Kind: protocol.TurnItemSubagent, ToolName: "Task"}, false)
	think("r2", "Oh")
	think("r2", ".")
	say("t2", "Tw")
	call(provider.ToolCallUpdateEvent{ItemID: "mid", Kind: protocol.TurnItemCommand, ToolName: "Bash"}, true)
	call(provider.ToolCallUpdateEvent{ItemID: "said", ParentID: "task", Kind: protocol.TurnItemSubagentText, OutputPreview: "Start" + strings.Repeat("é", maxSubagentText)}, true)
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
	if said := items["said"]; said.ParentID != "task" || said.Place != nil || !strings.HasPrefix(said.OutputPreview, "Start") || len(said.OutputPreview) > maxSubagentText+len("…") {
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
