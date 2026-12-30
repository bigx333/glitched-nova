package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// blockThread is a running turn that the test feeds with a provider's events.
type blockThread struct {
	t    *testing.T
	ctx  context.Context
	st   *store.Store
	eng  *Engine
	as   *activeSession
	id   string
	acks bool // The provider confirms steers.
}

func startBlockThread(t *testing.T, ackSteers bool, secrets map[string]string) *blockThread {
	t.Helper()
	ctx, st, eng, th := newSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true, AckSteers: &ackSteers})
	if err := eng.Vault().Put(th.ID, secrets); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "Start"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool { return eng.hasActiveRun(th.ID) && eng.hasLiveSession(th.ID) }, "run did not start")
	as := sessionFor(t, eng, th.ID)
	waitUntil(t, 3*time.Second, func() bool { // An end of the turn before that is taken for one of an earlier turn.
		as.mu.Lock()
		defer as.mu.Unlock()
		return !as.turnUnsent
	}, "the turn was not sent")
	return &blockThread{t, ctx, st, eng, as, th.ID, ackSteers}
}

func (b *blockThread) text(msg, block, delta string) {
	b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventTextDelta, TextDelta: &provider.TextDeltaEvent{MessageID: msg, BlockID: block, Delta: delta}})
}

// tool starts a tool; mid is set for one of a subagent in the background, while
// a block of the agent's own text streams.
func (b *blockThread) tool(msg, id string, mid bool) {
	b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, MidBlock: mid, ToolCallUpdate: &provider.ToolCallUpdateEvent{
		MessageID: msg, ItemID: id, ToolCallID: id, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseRunning, ToolName: "Bash",
	}})
}

func (b *blockThread) card() { deliverCrewCard(b.t, b.ctx, b.eng, b.id) }

func (b *blockThread) steer(text string) {
	b.t.Helper()
	if _, err := b.eng.SendMessage(b.ctx, "cmd-"+text, protocol.MessageSendParams{ThreadID: b.id, Text: text, Delivery: "steer"}); err != nil {
		b.t.Fatal(err)
	}
	waitUntil(b.t, 3*time.Second, func() bool {
		b.as.mu.Lock()
		defer b.as.mu.Unlock()
		return len(b.as.splitSteers) > 0 || !b.acks && b.as.pendingSteerID != ""
	}, "steer did not reach the provider, or was not confirmed")
}

// shown ends the turn and lists the timeline: messages and cards by the time
// they were created, and each message's tools after its text.
func (b *blockThread) shown() []string {
	b.t.Helper()
	b.eng.handleProviderEvent(b.ctx, b.as, turnEndEvent(nil))
	msgs := settledMessages(b.t, b.ctx, b.st, b.eng, b.id)
	items, err := b.st.ListTurnItems(b.ctx, b.id, "")
	if err != nil {
		b.t.Fatal(err)
	}
	slices.SortStableFunc(items, func(x, y protocol.TurnItem) int { return x.Ordinal - y.Ordinal })
	type row struct {
		at   time.Time
		text string
	}
	var rows []row
	for _, m := range msgs {
		text := m.Text
		for _, it := range items {
			if it.MessageID == m.ID {
				text += " [" + it.ID + "]"
			}
		}
		rows = append(rows, row{m.CreatedAt, text})
	}
	for _, it := range items {
		if it.Kind == protocol.TurnItemKindNotification {
			rows = append(rows, row{it.CreatedAt, "(card)"})
		}
	}
	slices.SortStableFunc(rows, func(x, y row) int { return x.at.Compare(y.at) })
	var out []string
	for _, r := range rows {
		out = append(out, r.text)
	}
	return out
}

// A card or a message that comes while a block of text streams must wait for
// the end of the block: a sentence is not cut in two around it.
func TestSplitWaitsForTheBlockThatStreams(t *testing.T) {
	const first, second = "I'll check what I asked you for", ", what's on main."
	for _, tc := range []struct {
		name  string
		noAck bool // The provider does not confirm steers.
		run   func(b *blockThread)
		want  []string
	}{
		{"card, then a tool", false, func(b *blockThread) {
			b.text("m1", "1", first)
			b.card()
			b.text("m1", "1", second)
			b.tool("m1", "tool-1", false)
			b.tool("m1", "tool-2", false)
			b.text("m2", "2", "Done.")
		}, []string{"Start", first + second, "(card)", "Done. [tool-1] [tool-2]"}},
		{"card, then another block", false, func(b *blockThread) {
			b.text("m1", "1", first)
			b.card()
			b.text("m1", "1", second)
			b.text("m1", "2", "Done.")
		}, []string{"Start", first + second, "(card)", "Done."}},
		{"card after the last block", false, func(b *blockThread) {
			b.text("m1", "1", first)
			b.card()
			b.text("m1", "1", second)
		}, []string{"Start", first + second, "(card)"}},
		{"card after a tool in a block that goes on", false, func(b *blockThread) {
			b.text("m1", "1", "Before.")
			b.tool("m1", "tool-1", false)
			b.card()
			b.text("m1", "1", "After.")
		}, []string{"Start", "Before. [tool-1]", "(card)", "After."}},
		{"steer confirmed at once", false, func(b *blockThread) {
			b.text("m1", "1", first)
			b.steer("Wait")
			b.text("m1", "1", second)
			b.tool("m1", "tool-1", false)
			b.text("m2", "2", "Done.")
		}, []string{"Start", first + second, "Wait", "Done. [tool-1]"}},
		{"steer, card and a subagent in the background", true, func(b *blockThread) {
			b.text("m1", "1", first)
			b.steer("Wait")
			b.card()
			b.tool("sub1", "tool-sub", true)
			b.text("sub1", "1", second) // Claude's frames after a subagent's carry its message ID.
			b.text("m2", "2", "Done.")
		}, []string{"Start", first + second + " [tool-sub]", "Wait", "(card)", "Done."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := startBlockThread(t, !tc.noAck, nil)
			tc.run(b)
			if got := b.shown(); !slices.Equal(got, tc.want) {
				t.Errorf("timeline\n%q, want\n%q", got, tc.want)
			}
		})
	}
}

// Text held back because it may start a secret stays with its block, and a
// secret on both sides of the place to split is still hidden.
func TestSplitKeepsHeldTextWithItsBlock(t *testing.T) {
	secrets := map[string]string{"TOKEN": "supersecretvalue123"}
	t.Run("not a secret", func(t *testing.T) {
		b := startBlockThread(t, true, secrets)
		b.text("m1", "1", "It is super")
		b.card()
		b.tool("m1", "tool-1", false)
		b.text("m2", "2", "Done.")
		if got, want := b.shown(), []string{"Start", "It is super [tool-1]", "(card)", "Done."}; !slices.Equal(got, want) {
			t.Errorf("timeline\n%q, want\n%q", got, want)
		}
	})
	for _, late := range []string{"(card)", "Wait"} {
		t.Run("a secret around a tool and "+late, func(t *testing.T) {
			b := startBlockThread(t, true, secrets)
			b.text("m1", "1", "Key is supersec")
			if late == "(card)" {
				b.card()
			}
			b.tool("m1", "tool-1", false)
			if late == "Wait" {
				b.steer(late)
			}
			b.text("m1", "1", "retvalue123 done.")
			b.text("m1", "2", "Next.")
			got := b.shown()
			all := strings.Join(got, "\n")
			if strings.Contains(all, "supersec") || strings.Contains(all, "retvalue") || !strings.Contains(all, "TOKEN") {
				t.Errorf("the secret shows: %q", got)
			}
			if got[len(got)-1] != "Next." || got[len(got)-2] != late {
				t.Errorf("the next block is not below %s: %q", late, got)
			}
		})
	}
}
