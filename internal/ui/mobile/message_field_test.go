package mobile

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func wantPhoneMessage(t *testing.T, tt *ui.Tester, want string) {
	t.Helper()
	tt.Frame()
	if field, ok := tt.AccessNamed("Message"); !ok || field.Value != want {
		t.Fatalf("Message found %v, value %q, want %q", ok, field.Value, want)
	}
}

// COMP-02, COMP-05. Typing continues through the end of a turn. On a
// phone Return adds a line, and the Send button sends both lines.
func TestPhoneTurnEndsWhileTyping(t *testing.T) {
	be, st, sh, tt := busyPhone(t, false, "")
	typeDraft(tt, sh, "first")
	changeChat(st, tt, func() {
		st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
		st.Threads[0].LastRunStatus = protocol.RunStatusCompleted
	})
	tt.Key(0, ui.KeyEnter)
	tt.Type("second")
	tt.Frame()
	if field, ok := tt.AccessNamed("Message"); !ok || field.Value != "first\nsecond" || len(be.sent) != 0 {
		t.Fatalf("field %q, sent %+v", field.Value, be.sent)
	}
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || be.sent[0].Text != "first\nsecond" {
		t.Fatalf("sent %+v", be.sent)
	}
}

// COMP-06, COMP-07, COMP-08. Clearing a draft brings Stop back. Stopping
// leaves a disabled Send until the user has something to send.
func TestPhoneStopGivesBackSend(t *testing.T) {
	be, _, sh, tt := busyPhone(t, false, "")
	findRect(t, tt, "Stop run")
	typeDraft(tt, sh, "x")
	findRect(t, tt, "Send message")
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	tt.Advance(stopGuard) // A new Stop ignores the second tap of a double tap.
	tapByLabel(t, tt, "Stop run")
	if !slices.Equal(be.stopped, []string{"th-1"}) {
		t.Fatalf("stopped %v", be.stopped)
	}
	if send, ok := tt.AccessNamed("Send message"); !ok || !send.Disabled || tt.HasExactText("Stop run") {
		t.Fatalf("after Stop: Send found %v, disabled %v, texts %q", ok, send.Disabled, tt.Texts())
	}
}

// COMP-10, COMP-28. Both messages stay together just above the field,
// with a separate Send now action for each.
func TestPhoneFollowUpsStayTogetherAboveTheMessage(t *testing.T) {
	_, _, sh, tt := busyPhone(t, false, "")
	const long = "Check the logs for the last three deployments before making any changes."
	for _, text := range []string{long, "Run tests"} {
		typeDraft(tt, sh, text)
		tapByLabel(t, tt, "Send message")
	}
	const title = "Queued for after this turn (2)"
	heading := findRect(t, tt, title)
	first := findRect(t, tt, "Send now: "+long)
	second := findRect(t, tt, "Send now: Run tests")
	field := findRect(t, tt, "Message")
	if findRect(t, tt, long).H > findRect(t, tt, "Run tests").H+1 ||
		heading.Y >= first.Y || first.Y+first.H > second.Y || second.Y+second.H > field.Y {
		t.Fatalf("queue %v, rows %v and %v, field %v", heading, first, second, field)
	}
	count := map[string]int{}
	for _, text := range tt.Texts() {
		count[text]++
	}
	if count[title] != 1 || count[long] != 1 || count["Run tests"] != 1 || tt.HasText("Interrupt now") {
		t.Fatalf("want one queue with two messages: %q", tt.Texts())
	}
}

// COMP-06, COMP-19. A large paste can be sent on its own, in full.
func TestPhoneSendsTheWholePasteAsAFile(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	be, _, _, tt, _ := pickPhone(t, "th-1")
	tapByLabel(t, tt, "Message")
	text := strings.Repeat("0123456789 é\n", 5000) + "end"
	tt.SetClipboard(text)
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	if field, ok := tt.AccessNamed("Message"); !ok || field.Value != "" || len(be.uploads) != 1 {
		t.Fatalf("field has %d bytes, %d uploads", len(field.Value), len(be.uploads))
	}
	file := be.uploads[0]
	findRect(t, tt, "Remove "+file.Filename)
	if file.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(text))) {
		t.Fatalf("the upload differs from the paste (%d bytes uploaded, want %d)", file.Size, len(text))
	}
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || be.sent[0].Text != "" || !slices.Equal(be.sent[0].AttachmentIDs, []string{file.ID}) {
		t.Fatalf("sent %+v", be.sent)
	}
}

// COMP-23. A change in one chat leaves its draft and the other chat alone.
func TestPhoneModelChangeKeepsTheDraftAndTheOtherChatsModel(t *testing.T) {
	be, st, sh, tt := settingsPhone(t)
	other := protocol.Thread{ID: "th-2", Title: "Other", Status: protocol.ThreadStatusIdle, ProviderID: "claude", ModelID: "a", Effort: protocol.EffortLow}
	st.UpsertThread(other)
	messagesLoaded(st, sh, other.ID)
	typeDraft(tt, sh, "Check the logs")
	const original = "Model Model A · Low"
	findRect(t, tt, original)
	phoneSettings()[0].pick(t, st, sh, tt, false) // Model B
	back(tt)
	findRect(t, tt, "Model Model B · Low")
	wantPhoneMessage(t, tt, "Check the logs")
	sh.openThread(st, other.ID)
	wantPhoneMessage(t, tt, "")
	findRect(t, tt, original)
	sh.openThread(st, "th-1")
	wantPhoneMessage(t, tt, "Check the logs")
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 1 || be.sent[0].ModelID != "b" || be.sent[0].Text != "Check the logs" {
		t.Fatalf("sent %+v", be.sent)
	}
}

// COMP-26. Retrying sends the original text and file and leaves the new draft.
func TestPhoneRetriesTheFileWithoutReplacingTheDraft(t *testing.T) {
	be, st, sh, tt, _ := pickPhone(t, "th-1", "notes.txt")
	pickFrom(t, tt, "Files")
	typeDraft(tt, sh, "Read this")
	st.SetConnection(state.ConnReconnecting)
	tapByLabel(t, tt, "Send message")
	typeDraft(tt, sh, "A different task")
	if len(be.sent) != 0 {
		t.Fatal("sent while offline")
	}

	be.refuse = &refusal{protocol.MethodMessageSend, protocol.NewRPCError(protocol.ErrCodePrecondition, "disk full", false)}
	st.SetConnection(state.ConnConnected)
	st.ShowThreads(st.Threads)
	wantPhoneMessage(t, tt, "A different task")
	be.refuse = nil
	tapByLabel(t, tt, "Send again: Read this")
	if len(be.uploads) != 1 || len(be.sent) != 2 || be.sent[1].Text != "Read this" || !slices.Equal(be.sent[1].AttachmentIDs, []string{be.uploads[0].ID}) {
		t.Fatalf("sent %+v", be.sent)
	}
	wantPhoneMessage(t, tt, "A different task")
}
