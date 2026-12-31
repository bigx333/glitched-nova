package mobile

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// PERM-01, PERM-02, PERM-03. Only the card shows the command until
// the user opens the tool group.
func TestPhoneApprovalBesideFoldedWork(t *testing.T) {
	const command = "go test -race -count=1 ./internal/ui/thread ./internal/ui/shell ./internal/ui/mobile\ngo test -run TestPaint ./cmd/nova"
	const group = "Ran a command · 1 running"
	for button, decision := range map[string]string{"Allow once": "allow", "Deny": "deny"} {
		t.Run(button, func(t *testing.T) {
			st, _, tt := toolsChat(t, 390, 0, true)
			be := st.Backend.(*mockMobileBackend)
			item := toolItem("test", "run-live", time.Now(), protocol.TurnPhaseRunning)
			item.ToolCallID, item.InputSummary = "call", command
			changeChat(st, tt, func() {
				st.ActiveTurnItems[toolsThread] = []protocol.TurnItem{item}
				st.ActiveRequests[toolsThread] = []protocol.RuntimeRequest{{
					ID: "r", ThreadID: toolsThread, ToolCallID: "call", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
					Title: "Allow Bash", ToolName: "Bash", Command: command, CreatedAt: time.Now(),
				}}
			})
			wantTexts(t, tt, group, "Allow once", "Deny", command)
			wantNoTexts(t, tt, "Step test")
			tt.Advance(stopGuard)
			tapByLabel(t, tt, button)
			wantNoTexts(t, tt, "Allow once", "Deny", command)
			be.mu.Lock()
			got := be.resolved
			if len(got) != 1 || got[0].ID != "r" || got[0].ThreadID != toolsThread || got[0].Resolution.Decision != decision {
				t.Errorf("answers = %+v", got)
			}
			be.mu.Unlock()
			tapByLabel(t, tt, group)
			wantTexts(t, tt, "Step test")
		})
	}
}

// PERM-07, PERM-09, PERM-10, PERM-11, PERM-14. The answer in progress
// and the follow-up in the composer belong to different fields.
func TestPhoneReturnsToAnUnfinishedQuestion(t *testing.T) {
	be, st, sh := phoneAsk(t, true)
	st.UpdateThreadCopies("t", func(th *protocol.Thread) { th.PermissionMode = protocol.PermissionFullAccess })
	messagesLoaded(st, sh, "t", "th-1")
	sh.openThread(st, "t")
	tt := newPhoneTester(t, st, sh)
	typeDraft(tt, sh, "my next message")
	changeChat(st, tt, func() {
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{{
			ID: "r", ThreadID: "t", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "Paint",
			Questions: []protocol.ClarifyQuestion{
				{ID: "color", Prompt: "Which color?", Options: []protocol.ClarifyOption{{ID: "red", Label: "Red"}, {ID: "blue", Label: "Blue"}}},
				{ID: "finish", Prompt: "Which finish?", AllowOther: true, Options: []protocol.ClarifyOption{{ID: "matte", Label: "Matte"}}},
			},
		}}
	})
	wantTexts(t, tt, "Which color?")
	wantNoTexts(t, tt, "Which finish?")
	tt.Advance(stopGuard)
	tapByLabel(t, tt, "Blue")
	tapByLabel(t, tt, "Next question")
	wantTexts(t, tt, "Which finish?")
	wantNoTexts(t, tt, "Which color?")
	tapByLabel(t, tt, "Previous")
	if blue, ok := tt.AccessNamed("Blue"); !ok || !blue.Checked {
		t.Fatal("Blue is no longer selected")
	}
	tapByLabel(t, tt, "Next question")
	tapByLabel(t, tt, "Other")
	tapByLabel(t, tt, "Other answer")
	tt.Type("Satin")
	tt.Frame()
	sh.openThread(st, "th-1")
	tt.Frame()
	wantNoTexts(t, tt, "Which finish?")
	sh.openThread(st, "t")
	tt.Frame()
	wantTexts(t, tt, "Which finish?")
	if field, ok := tt.AccessNamed("Other answer"); !ok || field.Value != "Satin" {
		t.Fatalf("answer on return = %q", field.Value)
	}
	tt.Advance(stopGuard)
	tapByLabel(t, tt, "Confirm")
	wantDraft(t, tt, sh, "after answering", "my next message")
	be.mu.Lock()
	defer be.mu.Unlock()
	if len(be.sent) != 0 || len(be.resolved) != 1 {
		t.Fatalf("sent = %v, answers = %+v", be.sent, be.resolved)
	}
	got := be.resolved[0].Resolution.Answers
	if !slices.Equal(got["color"], []string{"blue"}) || !slices.Equal(got["finish"], []string{"Satin"}) {
		t.Errorf("answers = %v", got)
	}
}

// PERM-18. A question from a subagent of a crew thread can be answered
// from the Captain's chat. The reply must reach the subagent.
func TestSubagentQuestionInTheCaptainChat(t *testing.T) {
	for _, device := range []string{"desktop", "phone"} {
		t.Run(device, func(t *testing.T) {
			be := &mockMobileBackend{}
			st := seededAppState(be, &mockMobileHubs{})
			st.Sound.SetMuted(true)
			st.UpsertThread(protocol.Thread{ID: "review", Kind: protocol.ThreadKindSubagent, ParentThreadID: "th-1", Title: "Reviewer"})
			st.ActiveRequests["review"] = needsYouAsk("review", protocol.RequestKindClarify, "Review what?", "The parser")
			var tt *ui.Tester
			if device == "phone" {
				sh := NewShell()
				messagesLoaded(st, sh, "cap-1")
				sh.openThread(st, "cap-1")
				tt = newPhoneTester(t, st, sh)
			} else {
				tt = ui.NewTester(func() {
					theme.ApplySystemTheme(theme.Overrides{})
					thread.ChatView(st, "cap-1")
				}, 980, 900)
				t.Cleanup(tt.Close)
				tt.Frame()
			}
			wantTexts(t, tt, "Reviewer", "Review what?")
			tt.Advance(stopGuard)
			for _, label := range []string{"The parser", "Confirm"} {
				if device == "phone" {
					tapByLabel(t, tt, label)
				} else if err := tt.Click(label); err != nil {
					t.Fatal(err)
				}
			}
			be.mu.Lock()
			defer be.mu.Unlock()
			if len(be.resolved) != 1 || be.resolved[0].ThreadID != "review" || !slices.Equal(be.resolved[0].Resolution.Answers["q"], []string{"o"}) {
				t.Errorf("answers = %+v", be.resolved)
			}
		})
	}
}
