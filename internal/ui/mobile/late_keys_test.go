package mobile

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// androidPhone is a phone whose keyboard hands over letters late, with "Qwer" typed.
func androidPhone(t *testing.T) (*mockMobileBackend, *state.AppState, *Shell, *ui.Tester, func(string)) {
	t.Helper()
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusIdle, ""
	st.Threads = append(st.Threads, protocol.Thread{ID: "th-other", Title: "Other", Status: protocol.ThreadStatusIdle, ProviderID: st.Threads[0].ProviderID, ModelID: st.Threads[0].ModelID})
	sh := NewShell()
	sh.keys.possible = true
	sh.openThread(st, "th-1")
	messagesLoaded(st, sh, "th-1")
	messagesLoaded(st, sh, "th-other")
	tt := newPhoneTester(t, st, sh)
	tt.Frame()
	sh.ComposerEl.Focus()
	tt.Frame()
	mark := func(word string) { // as Android's setComposingText
		t.Helper()
		c := tt.TextInputState().Client
		if c == nil {
			t.Fatalf("%q comes to no box", word)
		}
		end := ui.UTF16Len(word)
		c.SetMarkedText(nil, word, ui.TextInputRange{Start: end, End: end})
		tt.Frame()
	}
	mark("Qwer")
	return be, st, sh, tt, mark
}

func TestSendWaitsForLateLetters(t *testing.T) {
	be, _, sh, tt, mark := androidPhone(t)
	tapByLabel(t, tt, "Send message")
	if _, ok := tt.Find("Sending message"); !ok || len(be.sent) != 0 {
		t.Fatalf("after the tap: sent %+v", be.sent)
	}
	tapByLabel(t, tt, "Sending message") // A second tap sends nothing twice.
	tt.Advance(keysQuiet / 2)
	mark("Qwert")
	tt.Advance(keysQuiet / 2)
	mark("Qwertp")
	tt.Advance(keysQuiet / 2)
	if len(be.sent) != 0 {
		t.Fatalf("sent %+v while letters came", be.sent)
	}
	tt.Advance(keysQuiet)
	if len(be.sent) != 1 || be.sent[0].Text != "Qwertp" {
		t.Fatalf("sent %+v", be.sent)
	}
	wantDraft(t, tt, sh, "after it", "")
	tt.Advance(2 * keysLatest)
	if sh.ComposerEl.Focused() || len(be.sent) != 1 {
		t.Errorf("the keyboard stays, or it is sent again: %+v", be.sent)
	}
}

// There is a limit to the wait. What comes later stays in the box for the next
// message, and the keyboard with it.
func TestLettersAfterTheLimitStay(t *testing.T) {
	be, _, sh, tt, mark := androidPhone(t)
	tapByLabel(t, tt, "Send message")
	for len(be.sent) == 0 {
		mark("Qwert")
		tt.Advance(keysQuiet / 2)
	}
	if len(be.sent) != 1 || be.sent[0].Text != "Qwert" {
		t.Fatalf("sent %+v", be.sent)
	}
	mark("Qwertp") // The keyboard gives the whole word again.
	mark("Qwertpo")
	tt.Advance(2 * keysLatest)
	if !sh.ComposerEl.Focused() || !sh.composerText.Composing() {
		t.Fatal("the late letter is gone")
	}
	tapByLabel(t, tt, "Send message")
	tt.Advance(keysLatest)
	if len(be.sent) != 2 || be.sent[1].Text != "po" {
		t.Fatalf("sent %+v", be.sent)
	}
}

// A letter can also be late after a pause.
func TestSendWaitsAfterAPause(t *testing.T) {
	be, _, _, tt, mark := androidPhone(t)
	tt.Advance(time.Minute)
	tapByLabel(t, tt, "Send message")
	mark("Qwer?")
	tt.Advance(2 * keysQuiet)
	if len(be.sent) != 1 || be.sent[0].Text != "Qwer?" {
		t.Fatalf("sent %+v", be.sent)
	}
}

// Without the keyboard, no letter can be on its way.
func TestSendIsInstantWithoutTheKeyboard(t *testing.T) {
	be, _, sh, tt, _ := androidPhone(t)
	tapByLabel(t, tt, "Send message")
	tt.Advance(3 * keysLatest)
	if sh.ComposerEl.Focused() {
		t.Fatal("the keyboard stays")
	}
	sh.draftTextSig.Set("From a menu")
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	if len(be.sent) != 2 || be.sent[1].Text != "From a menu" {
		t.Fatalf("sent %+v", be.sent)
	}
}

// Only a word that goes on is taken for the one that was sent, not the next message.
func TestTheNextMessageCanRepeatAWord(t *testing.T) {
	for name, words := range map[string][]string{"typed anew": {"Q", "Qw", "Qwe", "Qwer", "Qwerty"}, "the same": {"Qwer"}, "the same and more": {"Qwer", "Qwerty"}, "after a late one": {"Qwert", "Qwe", "Qwer", "Qwerty"}, "after deleting a late one": {"Qwert", "", "Qwerty"}} {
		be, _, _, tt, mark := androidPhone(t)
		tapByLabel(t, tt, "Send message")
		tt.Advance(2 * keysQuiet)
		for _, w := range words {
			if mark(w); w == "" {
				tt.Advance(2 * keysQuiet)
			}
		}
		tapByLabel(t, tt, "Send message")
		tt.Advance(2 * keysQuiet)
		if last := words[len(words)-1]; len(be.sent) != 2 || be.sent[1].Text != last {
			t.Errorf("%s: sent %+v", name, be.sent)
		}
	}
}

// A message that waits goes to its own chat if the user opens another one.
func TestLeavingAChatSendsWhatWaits(t *testing.T) {
	be, st, sh, tt, _ := androidPhone(t)
	tapByLabel(t, tt, "Send message")
	sh.openThread(st, "th-other")
	tt.Frame()
	tt.Advance(2 * keysLatest)
	if len(be.sent) != 1 || be.sent[0].ThreadID != "th-1" || be.sent[0].Text != "Qwer" {
		t.Fatalf("sent %+v", be.sent)
	}
	wantDraft(t, tt, sh, "the other chat", "")
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "back", "")
}

// A new chat or a command isn't sent from elsewhere: it stays a draft.
func TestLeavingKeepsACommand(t *testing.T) {
	be, st, sh, tt, mark := androidPhone(t)
	mark("/compact")
	tapByLabel(t, tt, "Send message")
	sh.openThread(st, "th-other")
	tt.Frame()
	tt.Advance(2 * keysLatest)
	if len(be.sent) != 0 {
		t.Fatalf("sent %+v", be.sent)
	}
	sh.openThread(st, "th-1")
	wantDraft(t, tt, sh, "back", "/compact")
}

// Text that Send leaves in the box stays whole as the word goes on.
func TestAWordThatWasNotSentStaysWhole(t *testing.T) {
	_, _, sh, tt, _ := androidPhone(t)
	sh.files().Set([]DraftFile{{Chat: sh.DraftChat, uploading: true}})
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	tt.Advance(2 * keysQuiet)
	wantDraft(t, tt, sh, "not sent", "Qwer")
	c := tt.TextInputState().Client
	c.SetMarkedText(&ui.TextInputRange{Start: 0, End: 4}, "Qwert", ui.TextInputRange{Start: 5, End: 5})
	tt.Frame()
	sh.commitMarked()
	wantDraft(t, tt, sh, "after the next letter", "Qwert")
}
