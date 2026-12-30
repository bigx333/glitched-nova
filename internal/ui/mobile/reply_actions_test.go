package mobile

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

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
	messagesLoaded(st, sh, "th-1")
	sh.MachinesFetched = true
	sh.HubsFetched = true
	sh.ActiveThreadID = "th-1"
	tt := newPhoneTester(t, st, sh)

	if !tt.HasText("Review the diff") {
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

func TestMobileInlineReplyActionPills(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	review := protocol.ReplyAction{ID: "act_review", ThreadID: "th-1", MessageID: "msg-a", Label: "Review the diff", Prompt: "Review it", Target: protocol.ReplyActionTargetSubagent, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now}
	extra := protocol.ReplyAction{ID: "act_extra", ThreadID: "th-1", MessageID: "msg-a", Ordinal: 1, Label: "Ship it", Prompt: "Ship", Target: protocol.ReplyActionTargetThread, State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now}
	started := review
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
		{ID: "msg-a", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", CreatedAt: now, UpdatedAt: now,
			Text: "- The fix is in. [Review the diff](action:act_review)\n- Old idea. [Gone action](action:missing)\n"},
	}
	st.ApplyReplyActionDelta(review)
	st.ApplyReplyActionDelta(extra)

	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.MachinesFetched = true
	sh.HubsFetched = true
	sh.ActiveThreadID = "th-1"
	tt := newPhoneTester(t, st, sh)

	if _, ok := tt.Find("The fix is in. ￼"); !ok {
		t.Fatalf("inline pill not in its bullet; texts=%q", tt.Texts())
	}
	n := 0
	for _, a := range tt.AccessAll() {
		if a.Role == ui.RoleButton && a.Name == "Review the diff" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("inline action renders as %d buttons, want 1", n)
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Ship it"); !ok {
		t.Fatalf("unplaced action missing from the row below; texts=%q", tt.Texts())
	}
	if !tt.HasText("Gone action") {
		t.Fatalf("unknown action link text missing; texts=%q", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "Gone action"); ok {
		t.Fatal("unknown action link renders as a button")
	}
	if _, ok := tt.AccessByRole(ui.RoleLink, "Gone action"); ok {
		t.Fatal("unknown action link renders as a link")
	}

	tapByLabel(t, tt, "Review the diff")
	tt.Frame()
	if len(be.presses) != 1 || be.presses[0] != "act_review" || sh.ActiveThreadID != "th-1" {
		t.Fatalf("inline tap: presses=%v active=%q; want one press and to stay on th-1", be.presses, sh.ActiveThreadID)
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

func TestMobileChatTabRendersInlineReplyActionForLastThread(t *testing.T) {
	now := time.Now()
	mb := &mockMobileBackend{}
	st := seededAppState(mb, &mockMobileHubs{})
	st.Backend = &replyActionMobileBackend{mockMobileBackend: mb}
	act := protocol.ReplyAction{
		ID: "act_tab", ThreadID: "th-1", MessageID: "m-asst",
		Label: "Run checks", Prompt: "Run checks", Target: protocol.ReplyActionTargetSubagent,
		State: protocol.ReplyActionStateReady, CreatedAt: now, UpdatedAt: now,
	}
	st.ActiveMessages["th-1"] = []protocol.Message{
		{ID: "m-asst", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "- Ready to verify. [Run checks](action:act_tab)", CreatedAt: now},
	}
	st.ApplyReplyActionDelta(act)

	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.MachinesFetched = true
	sh.HubsFetched = true
	sh.ActiveTab = TabChat
	sh.LastThreadID = "th-1"
	sh.ActiveThreadID = ""
	tt := newPhoneTester(t, st, sh)

	if _, ok := tt.AccessByRole(ui.RoleButton, "Run checks"); !ok {
		t.Fatalf("inline reply action missing on mobile Chat tab with ActiveThreadID empty; texts=%q", tt.Texts())
	}
}

func TestMobileInlineReplyActionOnDeletedMachineIsText(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.UpsertThread(protocol.Thread{ID: "kept", Title: "Kept", HostID: "gone", Status: protocol.ThreadStatusIdle})
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "gone", Name: "blue-box"}}
	st.ActiveMessages["kept"] = []protocol.Message{
		{ID: "m", ThreadID: "kept", Role: protocol.RoleAssistant, Status: "complete", Text: "- Idea. [Try it](action:a)\n"},
	}
	st.ApplyReplyActionDelta(protocol.ReplyAction{ID: "a", ThreadID: "kept", MessageID: "m", Label: "Try it", State: protocol.ReplyActionStateReady})
	sh := NewShell()
	messagesLoaded(st, sh, "kept")
	sh.MachinesFetched, sh.HubsFetched = true, true
	sh.ActiveThreadID = "kept"
	tt := newPhoneTester(t, st, sh)
	if _, ok := tt.AccessByRole(ui.RoleButton, "Try it"); ok || !tt.HasText("Try it") {
		t.Fatalf("button = %v; texts=%q", ok, tt.Texts())
	}
}
