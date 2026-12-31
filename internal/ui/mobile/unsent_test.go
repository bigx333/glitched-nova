package mobile

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// lostAnswerBackend takes messages without the answers getting back.
type lostAnswerBackend struct {
	*mockMobileBackend
	answers bool
}

func (b *lostAnswerBackend) SendMessage(ctx context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	res, err := b.mockMobileBackend.SendMessage(ctx, p)
	if !b.answers {
		return protocol.MessageSendResult{}, context.DeadlineExceeded
	}
	return res, err
}

func TestPhoneKeepsUnsentMessagesOutOfTheBox(t *testing.T) {
	be := &lostAnswerBackend{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()

	texts := []string{"Check the build", "And a second message that is far too long for one line"}
	for _, text := range texts {
		sh.DraftText = text
		sh.Sync()
		tt.Frame()
		tt.Frame()
		tapByLabel(t, tt, "Send message")
		if sh.DraftText != "" {
			t.Fatalf("the box got %q back", sh.DraftText)
		}
		if tt.Focused("Send message") {
			t.Error("Send keeps the keyboard's focus")
		}
		n := len(be.sent)
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if len(be.sent) != n {
			t.Fatalf("Enter sent %+v", be.sent[n:])
		}
	}
	sh.ComposerEl.Focus()
	tt.Frame()
	tt.Compose("Ch", 2)
	tt.Type("Changelog")
	tt.Frame()
	if sh.DraftText != "Changelog" || len(be.sent) != 2 {
		t.Fatalf("typed %q, sent %d", sh.DraftText, len(be.sent))
	}
	if !tt.HasText("Not sent, or no answer came (2)") {
		t.Fatalf("no list of unsent messages; texts=%q", tt.Texts())
	}
	for _, text := range texts {
		again, drop := findRect(t, tt, "Send again: "+text), findRect(t, tt, "Discard: "+text)
		if again.H < HitMin || drop.W < HitMin || drop.H < HitMin || again.X < 0 || again.X+again.W > drop.X || drop.X+drop.W > 320 {
			t.Errorf("%q: Send again %+v, Discard %+v", text, again, drop)
		}
	}

	tapByLabel(t, tt, "Discard: "+texts[1])
	be.answers = true
	tapByLabel(t, tt, "Send again: "+texts[0])
	if len(be.sent) != 3 || be.sent[2].Text != texts[0] || be.sent[2].CommandID == "" || be.sent[2].CommandID != be.sent[0].CommandID {
		t.Fatalf("sent %+v", be.sent)
	}
	if len(st.UnsentMessages["th-1"]) != 0 || sh.DraftText != "Changelog" {
		t.Fatalf("left %+v, box %q", st.UnsentMessages["th-1"], sh.DraftText)
	}
}

// A chat left with an unsent message shows it again, and only there.
func TestPhoneUnsentMessageStaysWithItsChat(t *testing.T) {
	st := seededAppState(&mockMobileBackend{}, &mockMobileHubs{})
	st.SaveUnsentMessage("th-1", state.UnsentMessage{CommandID: "c1", Text: "for the first chat"})
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	if !tt.HasText("Not sent (1)") {
		t.Fatalf("texts=%q", tt.Texts())
	}
	sh.ComposingNew, sh.ActiveThreadID = true, ""
	sh.Sync()
	tt.Frame()
	tt.Frame()
	if sh.DraftText != "" || tt.HasText("Not sent (1)") || len(st.UnsentMessages["th-1"]) != 1 {
		t.Fatalf("draft %q, unsent %+v", sh.DraftText, st.UnsentMessages)
	}
}

// As on the desktop, a message written while the hub is away waits above the box.
func TestPhoneMessageWaitsForTheHub(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = "th-1", "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)
	tt.Resize(320, 640)
	tt.Frame()
	st.SetConnection(state.ConnReconnecting)
	st.Touch(state.DomainConnection)
	send := func(text string) {
		sh.DraftText = text
		sh.Sync()
		tt.Frame()
		tt.Frame()
		tapByLabel(t, tt, "Send message")
		tt.Frame()
	}
	texts := []string{"Check the build", "And a second message that is far too long for one line"}
	send(texts[0])
	send(texts[1])
	if sh.DraftText != "" || len(be.sent) != 0 || len(st.Toasts) != 0 {
		t.Fatalf("box %q, sent %+v, toasts %+v", sh.DraftText, be.sent, st.Toasts)
	}
	wantTexts(t, tt, "Goes out when the hub is back (2)")
	wantNoTexts(t, tt, "Send again")
	for _, text := range texts {
		edit, drop := findRect(t, tt, "Edit: "+text), findRect(t, tt, "Remove: "+text)
		if edit.H < HitMin || drop.H < HitMin || edit.X < 0 || edit.X+edit.W > drop.X || drop.X+drop.W > 320 {
			t.Errorf("%q: Edit %+v, Remove %+v", text, edit, drop)
		}
	}
	tapByLabel(t, tt, "Edit: "+texts[1])
	tt.Frame()
	if sh.DraftText != texts[1] || len(st.Unsent("th-1")) != 1 {
		t.Fatalf("box %q, waiting %+v", sh.DraftText, st.Unsent("th-1"))
	}
	st.SetConnection(state.ConnConnected)
	st.ShowThreads(st.Threads)
	st.Touch(state.DomainConnection)
	tt.Frame()
	if len(be.sent) != 1 || be.sent[0].Text != texts[0] || len(st.UnsentMessages) != 0 {
		t.Fatalf("sent %+v, left %+v", be.sent, st.UnsentMessages)
	}

	// Nor is anything lost that can't wait, or whose thread is deleted.
	st.LoadUnsent(nil, nil, context.Canceled)
	st.SetConnection(state.ConnReconnecting)
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	if sh.DraftText != texts[1] {
		t.Errorf("box %q", sh.DraftText)
	}
	st.LoadUnsent(nil, nil, nil)
	send(texts[0])
	st.RemoveThread("th-1")
	tt.Frame()
	st.Toasts[len(st.Toasts)-1].OnAction()
	tt.Frame()
	if !sh.ComposingNew || sh.DraftText != texts[0] {
		t.Errorf("a new chat has %q", sh.DraftText)
	}
}
