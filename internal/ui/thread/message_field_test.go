package thread_test

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// Two chats start with the same model. The first agent is working.
func messageFieldApp(t *testing.T) *draftApp {
	t.Helper()
	a := openDraftApp(t, nil, true)
	a.st.SetProviders([]protocol.ProviderInfo{{
		ID: "claude", Available: true, Authenticated: true, DefaultModel: "a",
		Models: []protocol.ModelInfo{
			{ID: "a", ProviderID: "claude", Name: "Model A", Enabled: true},
			{ID: "b", ProviderID: "claude", Name: "Model B", Enabled: true},
		},
	}})
	for _, id := range []string{"th-1", "th-2"} {
		a.st.UpdateThreadCopies(id, func(th *protocol.Thread) {
			th.ProviderID, th.ModelID = "claude", "a"
			if id == "th-1" {
				th.Status, th.ActiveRunID = protocol.ThreadStatusWorking, "run"
			}
		})
	}
	a.open("th-1")
	return a
}

// COMP-02. Finishing a turn leaves typing in the message or in a search.
func TestTurnEndsWhileTyping(t *testing.T) {
	for _, field := range []string{"Message", "Search models"} {
		t.Run(field, func(t *testing.T) {
			a := messageFieldApp(t)
			a.click(composerHint)
			if field == "Search models" {
				a.click("Model: Model A")
			}
			a.Type("Mo")
			a.st.UpdateThreadCopies("th-1", func(th *protocol.Thread) {
				th.Status, th.ActiveRunID, th.LastRunStatus = protocol.ThreadStatusIdle, "", protocol.RunStatusCompleted
			})
			a.Frame()
			a.Type("del")
			a.Frame()
			if field == "Search models" {
				if search, ok := a.AccessNamed(field); !ok || search.Value != "Model" {
					t.Fatalf("search contains %q, found %v", search.Value, ok)
				}
				a.holds("")
			} else {
				a.holds("Model")
			}
		})
	}
}

// COMP-05. With Enter set to start a line, Cmd/Ctrl+Enter still sends.
func TestModifiedEnterSendsTheMultilineDraft(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.st.Preferences.EnterNewLine = true
	a.open("th-1")
	a.click(draftPrompt + ", Shift+Enter to send")
	a.Type("first")
	a.Key(0, ui.KeyEnter)
	a.Type("second")
	if len(a.backend.sentMessages) != 0 {
		t.Fatal("Enter sent the first line")
	}
	a.Key(ui.Cmd, ui.KeyEnter)
	if sent := a.backend.sentMessages; len(sent) != 1 || sent[0].Text != "first\nsecond" {
		t.Fatalf("sent %+v", sent)
	}
}

// COMP-06, COMP-08. After Stop the empty field has a disabled Send button.
func TestStopGivesBackSend(t *testing.T) {
	a := messageFieldApp(t)
	a.click("Stop")
	if stopped := a.backend.stoppedThreads; len(stopped) != 1 || stopped[0].ThreadID != "th-1" {
		t.Fatalf("stopped %+v", stopped)
	}
	if send, ok := a.AccessByRole(ui.RoleButton, "Send"); !ok || !send.Disabled || a.HasExactText("Stop") {
		t.Fatalf("after Stop: Send found %v, disabled %v, texts %q", ok, send.Disabled, a.Texts())
	}
	a.attach("notes.txt")
	a.click("Send")
	if sent := a.backend.sentMessages; len(sent) != 1 || sent[0].Text != "" || len(sent[0].AttachmentIDs) != 1 {
		t.Fatalf("sent %+v", sent)
	}
}

// COMP-09. The first Escape belongs to the menu, the second to the turn.
func TestEscapeClosesTheModelPickerBeforeStopping(t *testing.T) {
	a := messageFieldApp(t)
	a.click(composerHint)
	a.click("Model: Model A")
	if !a.Focused("Search models") {
		t.Fatal("the model picker did not open")
	}
	a.Key(0, ui.KeyEscape)
	a.Frame()
	if a.HasExactText("Search models") || len(a.backend.stoppedThreads) != 0 {
		t.Fatalf("first Escape: stopped %v, texts %q", a.backend.stoppedThreads, a.Texts())
	}
	a.Key(0, ui.KeyEscape)
	a.Frame()
	if len(a.backend.stoppedThreads) != 1 {
		t.Fatalf("second Escape stopped %v", a.backend.stoppedThreads)
	}
}

// COMP-10, COMP-28. Each follow-up appears once, in one group above the field.
func TestFollowUpsStayTogetherAboveTheMessage(t *testing.T) {
	a := messageFieldApp(t)
	const title = "Queued follow-ups (2)"
	const long = "Check the logs for the last three deployments and compare each failure with the previous successful run before making any changes."
	for _, text := range []string{long, "Run tests"} {
		a.click(composerHint)
		a.Type(text)
		a.Key(0, ui.KeyEnter)
		a.Frame()
	}
	heading, group := a.Find(title)
	first, one := a.Find(long)
	second, two := a.Find("Run tests")
	field, input := a.Find(composerHint)
	if !group || !one || !two || !input || first.H > second.H+1 ||
		heading.Y >= first.Y || first.Y+first.H > second.Y || second.Y+second.H > field.Y {
		t.Fatalf("queue %v, rows %v and %v, field %v, texts %q", heading, first, second, field, a.Texts())
	}
	count := map[string]int{}
	for _, text := range a.Texts() {
		count[text]++
	}
	if count[title] != 1 || count[long] != 1 || count["Run tests"] != 1 || count["Send now"] != 2 || a.HasText("Interrupt now") {
		t.Fatalf("want one queue with two messages and two Send now buttons: %q", a.Texts())
	}
}

// COMP-20. Filter the command list down to two skills. Enter picks the
// marked one without sending, and Escape leaves a partial command intact.
func TestSlashListNarrowsAndTakesTheKeys(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.st.Skills = []protocol.Skill{
		{Name: "Check build", Enabled: true, Content: "Build it."},
		{Name: "Check logs", Enabled: true, Content: "Read the logs."},
	}
	a.open("th-1")
	a.write("/")
	a.Frame()
	if !a.HasExactText("/clear") || !a.HasExactText("/check-logs") {
		t.Fatalf("commands and skills: %q", a.Texts())
	}
	a.Type("ch")
	a.Frame()
	if a.HasExactText("/clear") || !a.HasExactText("/check-build") || !a.HasExactText("/check-logs") {
		t.Fatalf("filtered list: %q", a.Texts())
	}
	a.Key(0, ui.KeyDown)
	a.Key(0, ui.KeyEnter)
	a.Frame()
	a.holds("Read the logs.")
	a.Key(ui.Cmd, ui.KeyA)
	a.Type("/cl")
	a.Frame()
	if !a.HasExactText("/clear") {
		t.Fatal("the command list did not reopen")
	}
	a.Key(0, ui.KeyEscape)
	a.Frame()
	a.holds("/cl")
	if a.HasExactText("/clear") || len(a.backend.sentMessages) != 0 {
		t.Fatalf("after Escape: sent %+v, texts %q", a.backend.sentMessages, a.Texts())
	}
}

// COMP-23. The model named beside a draft belongs to this chat alone.
func TestModelChangeKeepsTheDraftAndTheOtherChatsModel(t *testing.T) {
	a := messageFieldApp(t)
	a.open("th-2")
	a.write("Check the logs")
	a.click("Model: Model A")
	a.Type("Model B")
	a.Frame()
	a.Key(0, ui.KeyEnter)
	a.Key(0, ui.KeyEscape)
	a.Frame()
	a.holds("Check the logs")
	if !a.HasExactText("Model: Model B") {
		t.Fatalf("after choosing B: %q", a.Texts())
	}
	a.open("th-1")
	if !a.HasExactText("Model: Model A") {
		t.Fatalf("in the other chat: %q", a.Texts())
	}
	a.open("th-2")
	a.holds("Check the logs")
	a.click("Send")
	if sent := a.backend.sentMessages; len(sent) != 1 || sent[0].ModelID != "b" || sent[0].Text != "Check the logs" {
		t.Fatalf("sent %+v", sent)
	}
}

// COMP-26. The hub refuses the first message when it reconnects, after
// the user has started another draft. Neither failure nor retry replaces it.
func TestRetryKeepsTheDraftTypedWhileOffline(t *testing.T) {
	a := openDraftApp(t, nil, true)
	a.backend.uploadAtt.ID = "notes"
	a.open("th-1")
	a.attach("notes.txt")
	a.write("Read this")
	a.st.SetConnection(state.ConnReconnecting)
	a.click("Send")
	a.write("A different task")
	if len(a.backend.sentMessages) != 0 {
		t.Fatal("sent while offline")
	}

	a.backend.sendMessageErr = protocol.NewRPCError(protocol.ErrCodePrecondition, "disk full", false)
	a.st.SetConnection(state.ConnConnected)
	a.st.ShowThreads(a.st.Threads)
	a.Frame()
	a.holds("A different task")
	a.backend.sendMessageErr = nil
	a.click("Send again")
	a.holds("A different task")
	if sent := a.backend.sentMessages; len(sent) != 2 || sent[1].Text != "Read this" || !slices.Equal(sent[1].AttachmentIDs, []string{"notes"}) {
		t.Fatalf("sent %+v", sent)
	}
}
