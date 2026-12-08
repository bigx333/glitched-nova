package mobile

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type replyActionMobileBackend struct {
	*mockMobileBackend
	presses []string
	result  *protocol.ReplyActionPressResult
}

func (b *replyActionMobileBackend) PressReplyAction(_ context.Context, _, actionID string) (*protocol.ReplyActionPressResult, error) {
	b.presses = append(b.presses, actionID)
	return b.result, nil
}

func TestMobileReplyActionLaunchesThenOpens(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	action := protocol.ReplyAction{ID: "act_review", ThreadID: "th-1", MessageID: "msg-a", Label: "Review the diff", Prompt: "Review it", Target: protocol.ReplyActionTargetSubagent, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now}
	started := action
	started.State, started.StartedThreadID, started.UpdatedAt = protocol.ReplyActionStateStarted, "th-sub", now.Add(time.Second)
	be := &replyActionMobileBackend{
		mockMobileBackend: &mockMobileBackend{},
		result: &protocol.ReplyActionPressResult{
			Action: started,
			Thread: &protocol.Thread{ID: "th-sub", Kind: protocol.ThreadKindSubagent, ParentThreadID: "th-1", Title: "Review the diff", Status: protocol.ThreadStatusWorking},
		},
	}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.ActiveMessages["th-1"] = []protocol.Message{
		{ID: "msg-a", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "The fix is in.", CreatedAt: now, UpdatedAt: now},
	}
	st.ApplyReplyActionDelta(action)

	sh := NewShell()
	sh.MessagesLoaded["th-1"] = true
	sh.MachinesFetched = true
	sh.HubsFetched = true
	sh.ActiveThreadID = "th-1"
	tt := newPhoneTester(st, sh)

	if !tt.HasText("Review the diff") || !tt.HasText("Subagent") {
		t.Fatalf("reply action button missing on the mobile reply; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Review the diff")
	tt.Frame()
	if len(be.presses) != 1 || sh.ActiveThreadID != "th-1" {
		t.Fatalf("first tap: presses=%v active=%q; want one press and to stay on th-1", be.presses, sh.ActiveThreadID)
	}
	if a, _ := st.ReplyAction("th-1", action.ID); st.ReplyActionPhaseOf(a) != state.ReplyActionRunning {
		t.Fatalf("phase after launch = %v, want running", st.ReplyActionPhaseOf(a))
	}

	tapByLabel(t, tt, "Review the diff")
	tt.Frame()
	if len(be.presses) != 1 || sh.ActiveThreadID != "th-sub" {
		t.Fatalf("second tap: presses=%v active=%q; want no new press and th-sub open", be.presses, sh.ActiveThreadID)
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads detected: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned writes detected: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static effects detected: %v", got)
	}
}
