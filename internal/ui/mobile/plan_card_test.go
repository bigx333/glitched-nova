package mobile

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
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
		if note != "" {
			tapByLabel(t, tt, chat.PlanChangesName)
			tt.Compose(note, len(note))
		}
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

// On a small phone with the keyboard open, the button of a long plan is a scroll
// away.
func TestPhoneLongPlanInALowWindow(t *testing.T) {
	plan := "## Wrap long lines"
	for i := range 80 {
		plan += fmt.Sprintf("\n\nPart %d of the plan has a paragraph of its own.", i)
	}
	for name, inChat := range map[string]bool{"in the chat": true, "above the composer": false} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Sound.SetMuted(true)
		meta, _ := json.Marshal(protocol.PlanCall{Plan: plan})
		st.UpsertThread(protocol.Thread{ID: "t", Title: "Plan it", Status: protocol.ThreadStatusWaiting, PermissionMode: protocol.PermissionPlan, CreatedAt: time.Now(), UpdatedAt: time.Now()})
		if inChat {
			st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: "item-plan", ThreadID: "t", ToolCallID: "call-plan", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseRunning, ToolName: protocol.ToolExitPlan, Meta: meta, CreatedAt: time.Now()}}
		}
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "req-plan", ThreadID: "t", ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: plan, RawInput: true}}
		s := NewShell()
		s.openThread(st, "t")
		tt := ui.NewTester(func() { RootView(st, s) }, 320, 568)
		t.Cleanup(tt.Close)
		tt.SetInsets(20, 0, 216, 0)
		advanceFrames(tt, time.Second)
		for _, dy := range []float32{-100000, 100000} { // to the top and back to the end
			tt.Scroll(ui.Point{X: 160, Y: 130}, 0, dy)
			advanceFrames(tt, time.Second)
		}
		r, ok := tt.Find(chat.PlanCarryOut)
		if !ok || r.Y < 20 || r.Y+r.H > 568-216 {
			t.Errorf("%s: the button is at %+v, %v", name, r, ok)
		}
		answers := func() []protocol.RequestResolveParams {
			be.mu.Lock()
			defer be.mu.Unlock()
			return append([]protocol.RequestResolveParams(nil), be.resolved...)
		}
		// Return is a new line on the phone: only the button answers.
		tt.Scroll(ui.Point{X: 160, Y: 130}, 0, -60)
		advanceFrames(tt, time.Second)
		tapByLabel(t, tt, chat.PlanChangesName)
		if !tt.Focused(chat.PlanChangesName) {
			t.Fatalf("%s: a tap doesn't reach the field", name)
		}
		tt.Key(0, ui.KeyEnter)
		advanceFrames(tt, 200*time.Millisecond)
		if got := answers(); len(got) != 0 {
			t.Errorf("%s: Return answers %+v", name, got)
		}
		tt.Scroll(ui.Point{X: 160, Y: 130}, 0, 100000)
		advanceFrames(tt, time.Second)
		tapByLabel(t, tt, chat.PlanCarryOut)
		for end := time.Now().Add(3 * time.Second); len(answers()) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			tt.Frame()
		}
		if got := answers(); len(got) != 1 || got[0].Resolution.Decision != "allow" {
			t.Errorf("%s: a tap on the button answers %+v", name, got)
		}
	}
}

// The phone's card names the access, offers what the agent can have, and sends
// what was picked.
func TestPhonePlanCardPicksTheAccess(t *testing.T) {
	const why = "Claude Code was started without it."
	for _, inChat := range []bool{false, true} {
		be := &mockMobileBackend{}
		st := seededAppState(be, &mockMobileHubs{})
		st.Sound.SetMuted(true)
		st.Hosts = []protocol.Host{{ID: "hub", IsLocal: true, Capabilities: []string{protocol.CapabilityPlanAccess}}}
		st.UpsertThread(protocol.Thread{ID: "t", Title: "Plan it", Status: protocol.ThreadStatusWaiting, PermissionMode: protocol.PermissionPlan, AccessAfterPlan: protocol.PermissionFullAccess, CreatedAt: time.Now(), UpdatedAt: time.Now()})
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "req-plan", ThreadID: "t", ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: "Wrap it", RawInput: true, FullAccessProblem: why}}
		if inChat {
			meta, _ := json.Marshal(protocol.PlanCall{Plan: "Wrap it"})
			st.ActiveTurnItems["t"] = []protocol.TurnItem{{ID: "item-plan", ThreadID: "t", ToolCallID: "call-plan", Kind: protocol.TurnItemToolCall, Phase: protocol.TurnPhaseRunning, ToolName: protocol.ToolExitPlan, Meta: meta, CreatedAt: time.Now()}}
		}
		s := NewShell()
		s.openThread(st, "t")
		tt := newPhoneTester(t, st, s)
		advanceFrames(tt, time.Second)
		tapByLabel(t, tt, chat.PlanAccessName+": "+state.AccessAutoEdit)
		advanceFrames(tt, time.Second)
		st.ActiveMessages["t"] = append(st.ActiveMessages["t"], protocol.Message{ID: "late", ThreadID: "t", Role: protocol.RoleUser, Status: "complete", Text: "One more", CreatedAt: time.Now().Add(-time.Hour)})
		st.TouchThreadMessages("t") // The chat draws its rows anew.
		advanceFrames(tt, time.Second)
		if _, ok := tt.Find(why); !ok {
			t.Fatalf("in the chat %v: the sheet doesn't say why full access isn't there: %q", inChat, tt.Texts())
		}
		tapByLabel(t, tt, state.AccessSupervised)
		advanceFrames(tt, time.Second)
		tapByLabel(t, tt, chat.PlanChangesName)
		tt.Compose(" ", 1)
		advanceFrames(tt, 200*time.Millisecond)
		if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessSupervised); ok {
			t.Errorf("in the chat %v: text that is still composed goes with an access", inChat)
		}
		tapByLabel(t, tt, chat.PlanAskChanges) // Only a space, which asks for nothing and approves nothing.
		advanceFrames(tt, time.Second)
		tapByLabel(t, tt, chat.PlanCarryOut)
		var got []protocol.RequestResolveParams
		for end := time.Now().Add(3 * time.Second); len(got) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			tt.Frame()
			be.mu.Lock()
			got = append(got, be.resolved...)
			be.mu.Unlock()
		}
		if len(got) != 1 || got[0].Resolution.Decision != "allow" || got[0].Resolution.Access != protocol.PermissionSupervised {
			t.Errorf("in the chat %v: answers = %+v", inChat, got)
		}
		tt.Close()
	}
}
