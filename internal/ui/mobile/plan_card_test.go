package mobile

import (
	"encoding/json"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
)

func TestPhonePlanCard(t *testing.T) {
	const plan = "## Wrap long lines\n\n1. Measure the longest line\n2. Wrap it"
	for note, want := range map[string]struct{ button, decision, status string }{
		"":               {chat.PlanCarryOut, "allow", "Approved"},
		"Scroll instead": {chat.PlanAskChanges, "deny", "Changes requested"},
	} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Sound.SetMuted(true)
		meta, _ := json.Marshal(protocol.PlanCall{Plan: plan})
		req := protocol.RuntimeRequest{ID: "req-plan", ThreadID: "t", ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: plan, RawInput: true}
		st.UpsertThread(protocol.Thread{ID: "t", Title: "Plan it", Status: protocol.ThreadStatusWaiting, PermissionMode: protocol.PermissionPlan, CreatedAt: time.Now(), UpdatedAt: time.Now()})
		st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: "item-plan", ThreadID: "t", ToolCallID: "call-plan", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseRunning, ToolName: protocol.ToolExitPlan, Meta: meta, CreatedAt: time.Now()}}
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
		s := NewShell()
		s.openThread(st, "t")
		tt := newPhoneTester(t, st, s)
		advanceFrames(tt, time.Second)
		shows := func(text string) bool { _, ok := tt.Find(text); return ok }
		if !shows("Wrap long lines") || !shows("Ready") || !shows(chat.PlanCarryOut) || shows("Allow once") {
			t.Fatalf("the plan doesn't stand in the chat alone: %v %v %v %v", shows("Wrap long lines"), shows("Ready"), shows(chat.PlanCarryOut), shows("Allow once"))
		}
		chat.PlanChanges(st, req).Set(note)
		advanceFrames(tt, 200*time.Millisecond)
		tapByLabel(t, tt, want.button)
		var got []protocol.RequestResolveParams
		for end := time.Now().Add(3 * time.Second); len(got) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			tt.Frame()
			be.mu.Lock()
			got = append(got, be.resolved...)
			be.mu.Unlock()
		}
		if len(got) != 1 || got[0].Resolution.Decision != want.decision || got[0].Resolution.Note != note {
			t.Fatalf("answers = %+v", got)
		}
		advanceFrames(tt, 200*time.Millisecond)
		if !shows("Wrap long lines") || !shows(want.status) || shows(want.button) || note != "" && !shows(note) {
			t.Errorf("after %q the card doesn't keep the plan and the answer", want.decision)
		}
		tt.Close()
	}
}

// A chat that starts in plan mode tells the hub what was picked before it.
func TestPhoneChatStartedInPlanModeNamesTheAccessBefore(t *testing.T) {
	be, st, sh, write, _, tap := commandsPhone(t, "")
	mine := protocol.PermissionAutoEdit
	changeThreadSettings(st, sh, nil, protocol.ThreadUpdateParams{PermissionMode: &mine})
	write("/plan")
	tap("Send message")
	write("Plan it")
	tap("Send message")
	for end := time.Now().Add(3 * time.Second); len(be.asked(protocol.MethodLaunchStart)) == 0 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	got := be.asked(protocol.MethodLaunchStart)
	if len(got) != 1 {
		t.Fatalf("launches = %+v", got)
	}
	if th := got[0].(protocol.LaunchStartParams).Thread; th.PermissionMode != protocol.PermissionPlan || th.AccessBeforePlan != mine {
		t.Errorf("it starts with %q, before %q", th.PermissionMode, th.AccessBeforePlan)
	}
}
