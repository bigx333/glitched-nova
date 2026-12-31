package mobile

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// messagePhone shows a question with two versions and its answer.
func messagePhone(t *testing.T) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.ActiveMessages["th-1"] = []protocol.Message{
		{ID: "u1", ThreadID: "th-1", RunID: "r1", Role: protocol.RoleUser, Text: "Second try", CreatedAt: time.Now(), ActiveVersion: 2, VersionCount: 2,
			Versions: []protocol.MessageVersion{{Index: 1, Text: "First try"}, {Index: 2, Text: "Second try"}}},
		{ID: "a1", ThreadID: "th-1", RunID: "r1", Role: protocol.RoleAssistant, Status: "aborted", Text: "Harbor lights", CreatedAt: time.Now()},
	}
	st.ActiveTurnItems["th-1"], st.ActiveRequests["th-1"] = nil, nil
	st.SetThreadStatus("th-1", protocol.ThreadStatusIdle)
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.LastRunStatus = protocol.RunStatusInterrupted })
	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	return be, st, sh, tt
}

// Holding a message, also right on its text, opens what the desktop offers
// for it.
func TestHoldingAMessageOffersItsActions(t *testing.T) {
	all := []string{"Copy", "Select text", "Edit", "Retry", "Fork here", "Previous version", "Next version", "Add to chat"}
	for text, want := range map[string][]string{
		"Second try":    {"Copy", "Select text", "Edit", "Retry", "Fork here", "Previous version"},
		"Harbor lights": {"Copy", "Select text", "Add to chat"},
	} {
		_, _, sh, tt := messagePhone(t)
		holdByLabel(t, tt, text)
		if !sh.anySheetOpen() {
			t.Fatalf("%s: nothing opened", text)
		}
		for _, a := range all {
			if _, ok := tt.Find(a); ok != slices.Contains(want, a) {
				t.Errorf("%s: %q offered: %v", text, a, ok)
			}
		}
	}
}

// Without a turn that ended badly there is nothing to retry.
func TestAnAnsweredMessageOffersNoRetry(t *testing.T) {
	_, st, _, tt := messagePhone(t)
	st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.LastRunStatus = protocol.RunStatusCompleted })
	holdByLabel(t, tt, "Second try")
	if tt.HasText("Retry") || !tt.HasText("Edit") {
		t.Errorf("texts=%q", tt.Texts())
	}
	// The open sheet follows the chat.
	st.ActiveMessages["th-1"] = st.ActiveMessages["th-1"][:1]
	for _, as := range []protocol.RunStatus{protocol.RunStatusInterrupted, protocol.RunStatusRunning} {
		st.UpdateThreadCopies("th-1", func(th *protocol.Thread) { th.LastRunStatus = as })
		st.Touch(state.DomainThreads)
		advanceFrames(tt, time.Second)
		if want := as == protocol.RunStatusInterrupted; tt.HasText("Retry") != want || !tt.HasText("Edit") {
			t.Errorf("%s: texts=%q", as, tt.Texts())
		}
	}
}

// After a reconnect the thread can say that its turn was stopped before the messages do.
func TestTheOpenSheetFollowsTheMessages(t *testing.T) {
	_, st, _, tt := messagePhone(t)
	answer := &st.ActiveMessages["th-1"][1]
	answer.Status = "streaming"
	st.TouchThreadMessages("th-1")
	holdByLabel(t, tt, "Second try")
	if tt.HasText("Retry") {
		t.Fatalf("too early; texts=%q", tt.Texts())
	}
	answer.Status = "aborted"
	st.TouchThreadMessages("th-1")
	advanceFrames(tt, time.Second)
	if !tt.HasText("Retry") {
		t.Errorf("texts=%q", tt.Texts())
	}
}

func TestMessageActionsOnThePhone(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	do := func(text, action string) {
		t.Helper()
		st.Toasts = nil // The last notice may cover the message.
		st.Touch(state.DomainToasts)
		advanceFrames(tt, time.Second)
		holdByLabel(t, tt, text)
		press(t, tt, action)
		if sh.anySheetOpen() {
			t.Fatalf("%s: still open", action)
		}
	}
	if do("Harbor lights", "Copy"); tt.Clipboard() != "Harbor lights" {
		t.Fatalf("copied %q", tt.Clipboard())
	}
	if do("Harbor lights", "Add to chat"); sh.DraftText != "> Harbor lights\n\n" {
		t.Fatalf("draft %q", sh.DraftText)
	}
	do("Second try", "Previous version")
	if got := be.asked(protocol.MethodMessageSwitchVer); len(got) != 1 || got[0].(protocol.MessageSwitchVersionParams).Version != 1 || !tt.HasText("First try") || !tt.HasText("1/2") {
		t.Fatalf("switched %+v; texts=%q", got, tt.Texts())
	}
	do("First try", "Retry")
	if got := be.asked(protocol.MethodMessageRetry); len(got) != 1 || got[0].(protocol.MessageRetryParams).MessageID != "u1" {
		t.Fatalf("retried %+v", got)
	}
	do("First try", "Fork here")
	if got := be.asked(protocol.MethodThreadFork); len(got) != 1 || got[0].(protocol.ThreadForkParams).FromMessageID != "u1" {
		t.Fatalf("forked %+v", got)
	}
}

// A message is edited in the message box, which has the cursor. Leaving the chat
// keeps the text; Cancel and sending bring the chat's own draft back.
func TestEditingAMessageOnThePhone(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	hold := func(shown string) {
		t.Helper()
		st.Toasts = nil // The notice may cover the message.
		st.Touch(state.DomainToasts)
		advanceFrames(tt, time.Second)
		holdByLabel(t, tt, shown)
		press(t, tt, "Edit")
		advanceFrames(tt, time.Second)
		if sh.anySheetOpen() || !sh.ComposerEl.Focused() {
			t.Fatalf("sheet open %v, message box focused %v", sh.anySheetOpen(), sh.ComposerEl.Focused())
		}
	}
	typed := func(text string) {
		t.Helper()
		sh.ComposerEl.Focus()
		tt.Key(ui.Cmd, ui.KeyA)
		tt.Type(text)
		advanceFrames(tt, time.Second)
	}
	has := func(when, want string) {
		t.Helper()
		if box, _ := tt.AccessByRole(ui.RoleTextField, "Message"); box.Value != want || sh.DraftText != want {
			t.Fatalf("%s: the message box has %q, the draft is %q, want %q", when, box.Value, sh.DraftText, want)
		}
	}
	sh.setDraftText("My own")
	hold("Second try")
	has("after Edit", "Second try")
	if !tt.HasText("Editing a sent message") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	tt.Type("!")
	advanceFrames(tt, time.Second)
	has("after typing at its end", "Second try!")
	typed("Third try")
	st.ActiveMessages["th-1"][0].Text = "Elsewhere" // Another app has edited it.
	st.Touch(state.DomainMessages)
	advanceFrames(tt, time.Second)
	has("after the message changed", "Third try")
	press(t, tt, "Cancel edit")
	has("after Cancel", "My own")

	hold("Elsewhere")
	has("after Edit", "Elsewhere")
	typed("  ")
	_ = tt.Click("Send edited message")
	if len(be.asked(protocol.MethodMessageEdit)) != 0 {
		t.Fatal("sent nothing")
	}
	typed("Third tr")
	tt.Compose("y ", 2)
	be.messages = map[string][]protocol.Message{"th-1": slices.Clone(st.ActiveMessages["th-1"])}
	be.refuse = &refusal{protocol.MethodMessageEdit, errors.New("no")}
	press(t, tt, "Send edited message")
	has("after the refusal", "Third try ")
	if !tt.HasText("Elsewhere") {
		t.Fatalf("the refused text shows: %q", tt.Texts())
	}
	be.refuse, be.messages = nil, nil
	press(t, tt, "Send edited message")
	has("after sending", "My own")
	if got := be.asked(protocol.MethodMessageEdit); len(got) != 2 || got[1].(protocol.MessageEditParams).Text != "Third try" || !tt.HasText("3/3") {
		t.Fatalf("sent %+v; texts=%q", got, tt.Texts())
	}
}

// If files changed since the message, sending its edit asks whether they go back.
func TestSendingAnEditAsksAboutFilesOnThePhone(t *testing.T) {
	be, _, _, tt := messagePhone(t)
	at := time.Now()
	be.checkpointAt = &at
	holdByLabel(t, tt, "Second try")
	press(t, tt, "Edit")
	press(t, tt, "Send edited message")
	advanceFrames(tt, 2*time.Second)
	if !tt.HasText("Restore 1 file too?") || len(be.asked(protocol.MethodMessageEdit)) != 0 {
		t.Fatalf("texts=%q", tt.Texts())
	}
	press(t, tt, "Keep files and send")
	if len(be.asked(protocol.MethodMessageEdit)) != 1 || len(be.asked(protocol.MethodThreadRollback)) != 0 {
		t.Fatalf("edits %+v, rollbacks %+v", be.asked(protocol.MethodMessageEdit), be.asked(protocol.MethodThreadRollback))
	}
}

// A thread that failed before it had a message is asked to start again, by the
// hub that has it.
func TestRetryWithoutAMessage(t *testing.T) {
	be, st, sh, _ := messagePhone(t)
	st.ActiveMessages["th-1"] = nil
	st.SetThreadStatus("th-1", protocol.ThreadStatusError)
	be.refuse = &refusal{protocol.MethodMessageSend, errors.New("no")}
	th, _ := st.FindThread("th-1")
	retryMobileThread(st, sh, th, "th-1")
	th, _ = st.FindThread("th-1")
	if len(be.sent) != 1 || th.Status != protocol.ThreadStatusError || st.ThreadErrors["th-1"] != "no" || len(st.ActiveMessages["th-1"]) != 0 {
		t.Fatalf("sent %+v; the thread is %s, error %q, messages %+v", be.sent, th.Status, st.ThreadErrors["th-1"], st.ActiveMessages["th-1"])
	}
}

// Select text shows the message where holding a word selects it.
func TestSelectingTextOfAMessage(t *testing.T) {
	_, _, sh, tt := messagePhone(t)
	holdByLabel(t, tt, "Harbor lights")
	press(t, tt, "Select text")
	at := findRect(t, tt, "Harbor lights") // the one in the sheet
	p := ui.Point{X: at.X + 12, Y: at.Y + at.H/2}
	tt.FingerDown(p)
	advanceFrames(tt, time.Second)
	tt.FingerUp(p)
	tt.Key(ui.Cmd, ui.KeyC)
	if got := strings.TrimSpace(tt.Clipboard()); got != "Harbor" {
		t.Fatalf("copied %q", got)
	}
	press(t, tt, "Done")
	if sh.anySheetOpen() {
		t.Fatal("still open")
	}
}

// A message that is gone, or its hub, by the tap is left alone.
func TestMessageSheetGoesByTheMessageNow(t *testing.T) {
	be, st, sh, tt := messagePhone(t)
	holdByLabel(t, tt, "Second try")
	st.ActiveMessages["th-1"] = nil
	st.Touch(state.DomainMessages)
	press(t, tt, "Retry")
	if len(be.asked(protocol.MethodMessageRetry)) != 0 || !tt.HasText("The message has changed") || sh.anySheetOpen() {
		t.Fatalf("texts=%q", tt.Texts())
	}

	_, st, sh, tt = messagePhone(t)
	holdByLabel(t, tt, "Second try")
	st.ResetForHubSwitch()
	advanceFrames(tt, time.Second)
	if sh.anySheetOpen() {
		t.Fatal("still open on another hub")
	}
}

// Holding a reply does nothing while it is written: Copy would take half of it.
func TestReplyBeingWrittenOffersNoCopy(t *testing.T) {
	_, st, sh, tt := messagePhone(t)
	write := func(status string) {
		msgs := st.ActiveMessages["th-1"]
		for i := range msgs {
			if msgs[i].Text == "Harbor lights" {
				msgs[i].Status = status
			}
		}
		st.TouchThreadMessages("th-1")
		advanceFrames(tt, time.Second)
	}
	write("streaming")
	if holdByLabel(t, tt, "Harbor lights"); sh.anySheetOpen() {
		t.Fatalf("offers %q", tt.Texts())
	}
	write("complete")
	if holdByLabel(t, tt, "Harbor lights"); !sh.message.open.Peek() || !tt.HasText("Copy") {
		t.Fatalf("the written reply offers %q", tt.Texts())
	}
	if write("streaming"); sh.anySheetOpen() {
		t.Fatalf("still offers %q as the agent writes on", tt.Texts())
	}
}
