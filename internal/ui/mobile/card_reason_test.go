package mobile

import (
	"encoding/json"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

func phoneAsk(t *testing.T, takesReason bool) (*mockMobileBackend, *state.AppState, *Shell) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{{ID: "agent", Capabilities: protocol.ProviderCapabilities{DenyReason: takesReason}}})
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Ask", ProviderID: "agent", Status: protocol.ThreadStatusWaiting, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	return be, st, NewShell()
}

func TestPhoneDenialCarriesTheReason(t *testing.T) {
	for _, takes := range []bool{true, false} {
		be, st, sh := phoneAsk(t, takes)
		req := protocol.RuntimeRequest{ID: "r1", ThreadID: "t", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow Bash", ToolName: "Bash", Command: "make"}
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
		sh.openThread(st, "t")
		tt := newPhoneTester(t, st, sh)
		advanceFrames(tt, time.Second)
		if tt.HasText(chat.DenyReasonName) != takes {
			t.Fatalf("takes a reason %v; texts=%q", takes, tt.Texts())
		}
		chat.DenyReason(st, req).Set("Use make test")
		advanceFrames(tt, 100*time.Millisecond)
		tapByLabel(t, tt, "Deny")
		advanceFrames(tt, 200*time.Millisecond)
		want := ""
		if takes {
			want = "Use make test"
		}
		be.mu.Lock()
		if len(be.resolved) != 1 || be.resolved[0].ID != "r1" || be.resolved[0].Resolution.Decision != "deny" || be.resolved[0].Resolution.Note != want {
			t.Errorf("answers = %+v, want the note %q", be.resolved, want)
		}
		be.mu.Unlock()
		tt.Close()
	}
}

// The request can come before the call that it is about, in a chat that is open.
func TestPhonePlanMovesIntoTheOpenChat(t *testing.T) {
	_, st, sh := phoneAsk(t, true)
	const plan = "## Wrap long lines"
	sh.openThread(st, "t")
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, time.Second)
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "p", ThreadID: "t", ToolCallID: "call", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, ToolName: protocol.ToolExitPlan, Description: plan, RawInput: true}}
	st.Touch(state.DomainThreads, state.DomainData)
	advanceFrames(tt, 100*time.Millisecond)
	above := func() bool { return len(st.CardsAboveComposer("t")) == 1 }
	if !above() || !tt.HasText(chat.PlanCarryOut) {
		t.Fatalf("the plan has no card yet; texts=%q", tt.Texts())
	}
	meta, _ := json.Marshal(protocol.PlanCall{Plan: plan})
	st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: "item", ThreadID: "t", ToolCallID: "call", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseRunning, ToolName: protocol.ToolExitPlan, Meta: meta, CreatedAt: time.Now()}}
	st.TouchThreadMessages("t") // As the live event does, which touches nothing else.
	advanceFrames(tt, 300*time.Millisecond)
	n := 0
	for _, text := range tt.Texts() {
		if text == chat.PlanCarryOut {
			n++
		}
	}
	if above() || n != 1 {
		t.Errorf("the plan can be answered in %d places; texts=%q", n, tt.Texts())
	}
}

func TestPhoneQueueSaysThatItIsPaused(t *testing.T) {
	_, st, sh := phoneAsk(t, true)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Ask", Status: protocol.ThreadStatusIdle, LastRunStatus: protocol.RunStatusInterrupted, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	st.QueuedMessages["t"] = []protocol.QueuedMessage{{ID: "q", ThreadID: "t", Text: "next", Mode: "queue"}}
	messagesLoaded(st, sh, "t")
	sh.openThread(st, "t")
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, time.Second)
	if !tt.HasText("Queued (1)") || !tt.HasText(state.QueuePausedNote) {
		t.Errorf("texts = %q", tt.Texts())
	}
}

// A button for a new thread brings up the keyboard. A chat that opens doesn't.
func TestPhoneNewThreadIsTypedInAtOnce(t *testing.T) {
	_, st, sh := phoneAsk(t, true)
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, time.Second)
	sh.openThread(st, "t")
	advanceFrames(tt, time.Second)
	tt.Type("lost")
	if sh.DraftText != "" {
		t.Fatalf("an opened chat took %q", sh.DraftText)
	}
	sh.chooseNewThread(st)
	advanceFrames(tt, time.Second)
	tt.Type("Paint the shed")
	if got := sh.draftTextSig.Peek(); got != "Paint the shed" {
		t.Errorf("the draft is %q", got)
	}
}

// The field goes by the agent that asks, also once the chat has another model.
func TestReasonGoesByTheAgentThatAsks(t *testing.T) {
	_, st, _ := phoneAsk(t, true)
	st.SetProviders([]protocol.ProviderInfo{{ID: "agent", Capabilities: protocol.ProviderCapabilities{DenyReason: true}}, {ID: "other"}})
	for asks, want := range map[string]bool{"agent": true, "other": false, "": true} {
		if got := st.TakesDenyReason(protocol.RuntimeRequest{ThreadID: "t", Kind: protocol.RequestKindPermission, ProviderID: asks}); got != want {
			t.Errorf("asked by %q: %v", asks, got)
		}
	}
}
