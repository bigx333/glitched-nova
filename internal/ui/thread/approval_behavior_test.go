package thread_test

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// PERM-01, PERM-02, PERM-03, PERM-10. The approval arrives while the
// command is folded and the user is writing an unrelated follow-up.
func TestApprovalBesideFoldedWork(t *testing.T) {
	const command = "go test -race -count=1 ./internal/ui/thread ./internal/ui/shell ./internal/ui/mobile\ngo test -run TestPaint ./cmd/nova"
	const group = "Ran a command · 1 running"
	for button, decision := range map[string]string{"Allow": "allow", "Deny": "deny"} {
		t.Run(button, func(t *testing.T) {
			be, st, tt := askingChat(t, true)
			focusComposer(t, tt)
			tt.Type("my next message")
			st.ActiveTurnItems["th"] = []protocol.TurnItem{{
				ID: "item", ThreadID: "th", RunID: "run", ToolCallID: "call", Kind: protocol.TurnItemCommand,
				Phase: protocol.TurnPhaseRunning, Title: "Run tests", InputSummary: command, CreatedAt: time.Now(),
			}}
			st.TouchThreadMessages("th")
			tt.Frame()
			wantTexts(t, tt, true, group)
			wantTexts(t, tt, false, "Run tests")
			st.ActiveRequests["th"] = []protocol.RuntimeRequest{{
				ID: "r", ThreadID: "th", ToolCallID: "call", Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending,
				Title: "Allow Bash", ToolName: "Bash", Command: command, CreatedAt: time.Now(),
			}}
			st.Touch(state.DomainThreads, state.DomainData)
			tt.Frame()
			wantTexts(t, tt, true, group, "Allow", "Deny", "$ "+command)
			readCard(tt)
			clickText(t, tt, button)
			wantTexts(t, tt, false, "Allow", "Deny", "$ "+command)
			got := answersOf(be)
			if len(got) != 1 || got[0].ID != "r" || got[0].ThreadID != "th" ||
				got[0].Resolution.Decision != decision || got[0].Resolution.Note != "" {
				t.Fatalf("answers = %+v", got)
			}
			if field, _ := tt.AccessNamed(composerHint); field.Value != "my next message" || len(be.sentMessages) != 0 {
				t.Fatalf("draft = %q, sent = %v", field.Value, be.sentMessages)
			}
			clickText(t, tt, group)
			wantTexts(t, tt, true, "Run tests")
		})
	}
}

// PERM-09, PERM-14. Full access still lets the agent ask. Going back
// should let us continue without picking the first answer again.
func TestPreviousQuestionKeepsTheChoice(t *testing.T) {
	be, st, tt := askingChat(t, false, protocol.RuntimeRequest{
		Kind: protocol.RequestKindClarify, Title: "Paint",
		Questions: []protocol.ClarifyQuestion{
			{ID: "color", Prompt: "Which color?", Options: []protocol.ClarifyOption{{ID: "red", Label: "Red"}, {ID: "blue", Label: "Blue"}}},
			{ID: "finish", Prompt: "Which finish?", Options: []protocol.ClarifyOption{{ID: "matte", Label: "Matte"}}},
		},
	})
	st.UpdateThreadCopies("th", func(th *protocol.Thread) { th.PermissionMode = protocol.PermissionFullAccess })
	st.Touch(state.DomainThreads)
	tt.Frame()
	wantTexts(t, tt, true, "Full access", "Which color?")
	wantTexts(t, tt, false, "Which finish?")
	readCard(tt)
	tt.Key(0, ui.Key2)
	clickText(t, tt, "Next question")
	wantTexts(t, tt, true, "Which finish?")
	wantTexts(t, tt, false, "Which color?")
	clickText(t, tt, "Previous")
	wantTexts(t, tt, true, "Which color?")
	clickText(t, tt, "Next question")
	clickText(t, tt, "Matte")
	clickText(t, tt, "Confirm")
	got := waitAnswer(t, be, tt)
	if !slices.Equal(got.Answers["color"], []string{"blue"}) || !slices.Equal(got.Answers["finish"], []string{"matte"}) {
		t.Errorf("answers = %+v", got)
	}
}
