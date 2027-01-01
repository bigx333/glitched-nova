package thread_test

import (
	"encoding/json"
	"fmt"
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
	be, _, tt := planChat(t, nil)
	readCard(tt)
	if err := tt.Click(chat.PlanChangesName); err != nil {
		t.Fatal(err)
	}
	tt.Compose("Scroll instead", len("Scroll instead"))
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

func TestPlanComposingSpacesDoesNotApprove(t *testing.T) {
	be, _, tt := planChat(t, nil)
	readCard(tt)
	if err := tt.Click(chat.PlanChangesName); err != nil {
		t.Fatal(err)
	}
	tt.Compose(" ", 1)
	r, ok := tt.Find(chat.PlanAskChanges)
	if !ok {
		t.Fatal("the plan still offers approval while composing")
	}
	tt.FingerDown(r.Center())
	tt.FingerUp(r.Center())
	if len(answersOf(be)) != 0 {
		t.Fatal("asking for changes approved the plan")
	}
	wantTexts(t, tt, true, chat.PlanCarryOut)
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

// Enter asks for the changes that are written, and never carries out the plan.
func TestEnterInTheChangesOfAPlan(t *testing.T) {
	for name, c := range map[string]struct {
		newLine bool // the setting
		mods    ui.Modifiers
		text    string
		note    string // that is sent, if any
	}{
		"empty":                      {},
		"spaces":                     {text: "  "},
		"text":                       {text: "Skip 1", note: "Skip 1"},
		"new line":                   {text: "Skip 1", mods: ui.Shift},
		"Enter is a new line":        {text: "Skip 1", newLine: true},
		"Enter is a new line, empty": {newLine: true, mods: ui.Shift},
		"Shift+Enter sends":          {text: "Skip 1", newLine: true, mods: ui.Shift, note: "Skip 1"},
		"Cmd+Enter allows no plan":   {mods: ui.Cmd},
		"Cmd+Enter sends nothing":    {text: "Skip 2", mods: ui.Cmd},
	} {
		t.Run(name, func(t *testing.T) {
			be, st, tt := planChat(t, func(st *state.AppState) { st.Preferences.EnterNewLine = c.newLine })
			if err := tt.Click(chat.PlanChangesName); err != nil {
				t.Fatal(err)
			}
			if c.text != "" {
				tt.Type(c.text)
			}
			tt.Key(c.mods, ui.KeyEnter)
			tt.Frame()
			if c.note != "" {
				if got := waitAnswer(t, be, tt); got.Decision != "deny" || got.Note != c.note {
					t.Errorf("answer = %+v", got)
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
			tt.Frame()
			if got := answersOf(be); len(got) != 0 {
				t.Errorf("answers = %+v", got)
			}
			if got := chat.PlanChanges(st, planRequest("t")).Peek(); c.text == "Skip 1" && got != "Skip 1\n" {
				t.Errorf("the field has %q", got)
			}
		})
	}
}

// In a low window the button of a long plan is in view, or a scroll away.
func TestLongPlanInALowWindow(t *testing.T) {
	long := testPlan
	for i := range 80 {
		long += fmt.Sprintf("\n\nPart %d of the plan has a paragraph of its own.", i)
	}
	for name, inChat := range map[string]bool{"in the chat": true, "above the composer": false} {
		be := &mockBackend{}
		st := state.NewAppState(be)
		st.Sound.SetMuted(true)
		st.UpsertThread(protocol.Thread{ID: "t", Title: "Plan it", Status: protocol.ThreadStatusWaiting, PermissionMode: protocol.PermissionPlan, CreatedAt: time.Now(), UpdatedAt: time.Now()})
		req := planRequest("t")
		req.Description = long
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{req}
		if inChat {
			it := planItem("t", "", "", protocol.TurnPhaseRunning)
			it.Meta, _ = json.Marshal(protocol.PlanCall{Plan: long})
			st.ActiveTurnItems["t"] = []protocol.TurnItem{it}
		}
		tt := ui.NewTester(func() {
			theme.ApplyTheme(true, s.Color{})
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Box().Style(s.Height(80), s.NoShrink(true)) // the tabs and the header
				thread.ChatView(st, "t")
			})
		}, 900, 480)
		t.Cleanup(tt.Close)
		tt.Frame()
		tt.Frame()
		if inChat { // to the top and back to the end
			for _, dy := range []float32{-100000, 100000} {
				tt.Scroll(ui.Point{X: 450, Y: 220}, 0, dy)
				for range 3 {
					tt.Frame()
				}
				if r, _ := tt.Find(chat.PlanCarryOut); (r.Y > 480) != (dy < 0) {
					t.Errorf("scrolled by %v, the button is at %+v", dy, r)
				}
			}
		}
		composer, _ := tt.Find("Ask anything, / for commands, @ for context")
		r, ok := tt.Find(chat.PlanCarryOut)
		if !ok || r.Y < 80 || r.Y+r.H > composer.Y {
			t.Errorf("%s: the button is at %+v, %v, the composer at %+v", name, r, ok, composer)
			continue
		}
		readCard(tt)
		if err := tt.Click(chat.PlanCarryOut); err != nil {
			t.Fatal(err)
		}
		if got := waitAnswer(t, be, tt); got.Decision != "allow" {
			t.Errorf("%s: answer = %+v", name, got)
		}
	}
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

func planTakesAccess(st *state.AppState) {
	st.Hosts = []protocol.Host{{ID: "hub", IsLocal: true, Capabilities: []string{protocol.CapabilityPlanAccess}}}
	st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.AccessAfterPlan = protocol.PermissionFullAccess })
}

// The card names the access and sends it, with another picked there.
func TestThePlanCardNamesAndPicksTheAccess(t *testing.T) {
	for name, inChat := range map[string]bool{"in the chat": true, "above the composer": false} {
		be, st, tt := planChat(t, func(st *state.AppState) {
			planTakesAccess(st)
			if !inChat {
				delete(st.ActiveTurnItems, "t")
			}
		})
		if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessFull); !ok {
			t.Fatalf("%s: the card doesn't name the access", name)
		}
		readCard(tt)
		if err := tt.Click(chat.PlanAccessName + ": " + state.AccessFull); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		tt.Frame()
		if err := tt.Click(state.AccessSupervised); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		tt.Frame()
		if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessSupervised); !ok {
			t.Errorf("%s: the card doesn't name what was picked", name)
		}
		if th, _ := st.KnownThread("t"); th.PermissionMode != protocol.PermissionPlan {
			t.Errorf("%s: the pick changed the thread to %s", name, th.PermissionMode)
		}
		chat.PlanChanges(st, planRequest("t")).Set("Scroll")
		tt.Frame()
		if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessSupervised); ok {
			t.Errorf("%s: asking for changes names an access", name)
		}
		chat.PlanChanges(st, planRequest("t")).Set("")
		tt.Frame()
		if err := tt.Click(chat.PlanChangesName); err != nil {
			t.Fatal(err)
		}
		tt.Compose(" ", 1)
		tt.Frame()
		if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessSupervised); ok {
			t.Errorf("%s: text that is still composed goes with an access", name)
		}
		if err := tt.Click(chat.PlanAskChanges); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if got := answersOf(be); len(got) != 0 {
			t.Fatalf("%s: asking for changes with only a space answered %+v", name, got)
		}
		if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessSupervised); !ok {
			t.Errorf("%s: the picked access is gone", name)
		}
		if err := tt.Click(chat.PlanCarryOut); err != nil {
			t.Fatal(err)
		}
		if got := waitAnswer(t, be, tt); got.Decision != "allow" || got.Access != protocol.PermissionSupervised {
			t.Errorf("%s: answer = %+v", name, got)
		}
	}
}

// Full access that the agent can't have isn't offered, and the choice says why.
// A plan that wasn't begun says that too.
func TestThePlanCardSaysWhatTheAgentCannotHave(t *testing.T) {
	const why = "Claude Code was started without it."
	be, _, tt := planChat(t, func(st *state.AppState) {
		planTakesAccess(st)
		st.ActiveRequests["t"][0].FullAccessProblem = why
	})
	readCard(tt)
	if err := tt.Click(chat.PlanAccessName + ": " + state.AccessAutoEdit); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	wantTexts(t, tt, true, why)
	_ = tt.Click(why)
	tt.Frame()
	if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessAutoEdit); !ok || len(answersOf(be)) != 0 {
		t.Error("full access could be picked")
	}

	// A turn with less access can't get more of any kind.
	const less = "The running turn has less access."
	be, _, tt = planChat(t, func(st *state.AppState) {
		planTakesAccess(st)
		st.ActiveRequests["t"][0].FullAccessProblem, st.ActiveRequests["t"][0].AutoEditProblem = why, less
	})
	readCard(tt)
	if err := tt.Click(chat.PlanAccessName + ": " + state.AccessSupervised); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	wantTexts(t, tt, true, why, less)
	_ = tt.Click(less)
	tt.Frame()
	if _, ok := tt.AccessNamed(chat.PlanAccessName + ": " + state.AccessSupervised); !ok || len(answersOf(be)) != 0 {
		t.Error("auto-accept edits could be picked")
	}

	_, _, tt = planChat(t, func(st *state.AppState) {
		it := planItem("t", "allow", "", protocol.TurnPhaseDone)
		it.Meta, _ = json.Marshal(protocol.PlanCall{Plan: testPlan, Decision: "allow", Problem: "no such sandbox"})
		st.ActiveTurnItems["t"] = []protocol.TurnItem{it}
		delete(st.ActiveRequests, "t")
	})
	wantTexts(t, tt, true, "Not started", "no such sandbox")
	wantTexts(t, tt, false, "Approved")
}
