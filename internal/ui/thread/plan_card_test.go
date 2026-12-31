package thread_test

import (
	"encoding/json"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const testPlan = "## Wrap long lines\n\n1. Measure the longest line\n2. Wrap it"

func planItem(tid, decision, note string, phase protocol.TurnItemPhase) protocol.TurnItem {
	meta, _ := json.Marshal(protocol.PlanCall{Plan: testPlan, Decision: decision, Note: note})
	return protocol.TurnItem{ID: "item-plan", ThreadID: tid, ToolCallID: "call-plan", Kind: protocol.TurnItemToolCall, Phase: phase, ToolName: protocol.ToolExitPlan, Meta: meta, CreatedAt: time.Now()}
}

func planRequest(tid string) protocol.RuntimeRequest {
	return protocol.RuntimeRequest{ID: "req-plan", ThreadID: tid, ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Approve plan", ToolName: protocol.ToolExitPlan, Description: testPlan, RawInput: true, OnceOnly: true}
}

func planChat(t *testing.T, change func(st *state.AppState)) (*mockBackend, *state.AppState, *ui.Tester) {
	t.Helper()
	be := &mockBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "t", Title: "Plan it", Status: protocol.ThreadStatusWaiting, PermissionMode: protocol.PermissionPlan, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	st.ActiveTurnItems["t"] = []protocol.TurnItem{planItem("t", "", "", protocol.TurnPhaseRunning)}
	st.ActiveRequests["t"] = []protocol.RuntimeRequest{planRequest("t")}
	if change != nil {
		change(st)
	}
	tt := ui.NewTester(func() {
		theme.ApplyTheme(true, s.Color{})
		thread.ChatView(st, "t")
	}, 980, 900)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	return be, st, tt
}

func wantTexts(t *testing.T, tt *ui.Tester, shown bool, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if _, ok := tt.Find(text); ok != shown {
			t.Errorf("%q shows = %v, want %v", text, ok, shown)
		}
	}
}

func answersOf(be *mockBackend) []protocol.RequestResolveParams {
	be.mu.Lock()
	defer be.mu.Unlock()
	return append([]protocol.RequestResolveParams(nil), be.resolvedRequests...)
}

func waitAnswer(t *testing.T, be *mockBackend, tt *ui.Tester) protocol.RuntimeRequestResolution {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		tt.Frame()
		if got := answersOf(be); len(got) == 1 {
			return got[0].Resolution
		}
	}
	t.Fatalf("answers = %+v", answersOf(be))
	return protocol.RuntimeRequestResolution{}
}

func TestPlanIsReadInTheChatAndCarriedOut(t *testing.T) {
	be, st, tt := planChat(t, nil)
	wantTexts(t, tt, true, "Wrap long lines", "Measure the longest line", "Ready", chat.PlanCarryOut)
	wantTexts(t, tt, false, "Allow", "Deny", "Minimize", chat.PlanAskChanges) // no card above the composer as well
	if st.OpenPlanKey("t") == "" || len(st.CardsAboveComposer("t")) != 0 {
		t.Error("the plan isn't the chat's own")
	}
	readCard(tt)
	if err := tt.Click(chat.PlanCarryOut); err != nil {
		t.Fatal(err)
	}
	if got := waitAnswer(t, be, tt); got.Decision != "allow" || got.Note != "" {
		t.Errorf("answer = %+v", got)
	}
	tt.Frame()
	wantTexts(t, tt, true, "Wrap long lines", "Approved")
	wantTexts(t, tt, false, chat.PlanCarryOut)
}

func TestPlanChangesAreWrittenInItsCard(t *testing.T) {
	be, st, tt := planChat(t, nil)
	chat.PlanChanges(st, planRequest("t")).Set("Scroll instead")
	readCard(tt)
	wantTexts(t, tt, false, chat.PlanCarryOut) // It would lose the text.
	if err := tt.Click(chat.PlanAskChanges); err != nil {
		t.Fatal(err)
	}
	if got := waitAnswer(t, be, tt); got.Decision != "deny" || got.Note != "Scroll instead" {
		t.Errorf("answer = %+v", got)
	}
	tt.Frame()
	wantTexts(t, tt, true, "Wrap long lines", "Changes requested", chat.PlanYouAsked, "Scroll instead")
}

// Once the app has only what the hub keeps, the plan still says what became of
// it.
func TestAnsweredPlanStaysReadable(t *testing.T) {
	for decision, want := range map[string]string{"allow": "Approved", "always": "Approved", "deny": "Not approved", "later": "Not approved", "": "Not answered"} {
		_, _, tt := planChat(t, func(st *state.AppState) {
			st.ActiveTurnItems["t"] = []protocol.TurnItem{planItem("t", decision, "", protocol.TurnPhaseDone)}
			delete(st.ActiveRequests, "t")
		})
		wantTexts(t, tt, true, "Wrap long lines", want)
		wantTexts(t, tt, false, chat.PlanCarryOut)
	}
}

// Without the call in the chat, as in the Captain's, the plan has a card above
// the composer. An older hub sends no plan: its card stays what it was.
func TestPlanWithoutItsCallHasACardAboveTheComposer(t *testing.T) {
	_, _, tt := planChat(t, func(st *state.AppState) { delete(st.ActiveTurnItems, "t") })
	wantTexts(t, tt, true, "Measure the longest line", chat.PlanCarryOut, "Minimize")
	wantTexts(t, tt, false, "Allow", "Always allow")

	_, _, tt = planChat(t, func(st *state.AppState) {
		delete(st.ActiveTurnItems, "t")
		st.ActiveRequests["t"][0].RawInput = false
		st.ActiveRequests["t"][0].Description = "Claude wants to exit plan mode and start implementing."
	})
	wantTexts(t, tt, true, "Claude wants to exit plan mode and start implementing.", "Allow", "Deny")
}

// A click that was on its way as the plan came doesn't carry it out unread.
func TestPlanTakesNoClickRightAway(t *testing.T) {
	for name, change := range map[string]func(*state.AppState){"in the chat": nil, "above the composer": func(st *state.AppState) { delete(st.ActiveTurnItems, "t") }} {
		t.Run(name, func(t *testing.T) {
			be, _, tt := planChat(t, change)
			if err := tt.Click(chat.PlanCarryOut); err != nil {
				t.Fatal(err)
			}
			tt.Advance(200 * time.Millisecond)
			if got := answersOf(be); len(got) != 0 {
				t.Fatalf("answers = %+v", got)
			}
			readCard(tt)
			if err := tt.Click(chat.PlanCarryOut); err != nil {
				t.Fatal(err)
			}
			if got := waitAnswer(t, be, tt); got.Decision != "allow" {
				t.Errorf("answer = %+v", got)
			}
		})
	}
}
