package thread

import (
	"context"
	"slices"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type recordingSendBackend struct {
	state.BaseBackend
	sent []protocol.MessageSendParams
	err  error
}

func (b *recordingSendBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.sent = append(b.sent, p)
	return protocol.MessageSendResult{}, b.err
}

func TestUnsentMessagesWaitApartFromTheComposer(t *testing.T) {
	be := &recordingSendBackend{err: context.DeadlineExceeded}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ChatView(st, "th")
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	files := []composerAttachment{{ID: "a1", Filename: "notes.txt"}}
	sendThreadMessage(st, newComposerState(), "th", "first message", files, false, "")
	tt.Frame()
	tt.Frame()
	typeDraft(t, tt, "second message")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if got := draftValue(tt); got != "" || len(be.sent) != 2 {
		t.Fatalf("the box holds %q after %d sends", got, len(be.sent))
	}
	tt.Key(0, ui.KeyEnter)
	if len(be.sent) != 2 {
		t.Fatalf("Enter sent %+v", be.sent[2:])
	}
	if !tt.HasText("Not sent, or no answer came (2)") || !tt.HasText("first message") {
		t.Fatalf("texts=%q", tt.Texts())
	}

	be.err = nil
	if err := tt.Click("Send again"); err != nil {
		t.Fatal(err)
	}
	if len(be.sent) != 3 || be.sent[2].Text != "first message" || be.sent[2].CommandID != be.sent[0].CommandID ||
		!slices.Equal(be.sent[2].AttachmentIDs, []string{"a1"}) {
		t.Fatalf("sent %+v", be.sent)
	}
	if err := tt.Click("Discard"); err != nil {
		t.Fatal(err)
	}
	if left := st.UnsentMessages["th"]; len(left) != 0 || len(be.sent) != 3 {
		t.Fatalf("left %+v, sent %d", left, len(be.sent))
	}
}

// Send again keeps what is known of the message's first try.
func TestSendAgainRefusedAfterNoAnswer(t *testing.T) {
	be := &recordingSendBackend{err: context.DeadlineExceeded}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ChatView(st, "th")
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	const review = "Review feedback (2 inline comments)\n\nFirst.\n\nWith it."
	st.KeepUnsent("th", state.UnsentMessage{CommandID: "c", Text: review}, context.DeadlineExceeded)
	be.err = protocol.NewRPCError(protocol.ErrCodeNotFound, "no such thread", false)
	tt.Frame()
	if err := tt.Click("Send again"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(be.sent) != 1 || be.sent[0].CommandID != "c" || be.sent[0].Text != review {
		t.Errorf("sent %+v", be.sent)
	}
	if !tt.HasText("Not sent, or no answer came (1)") || len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, protocol.MayHaveArrived) {
		t.Errorf("toasts %+v, texts=%q", st.Toasts, tt.Texts())
	}
}

// Text that comes with its line breaks, pasted or from an input method, stays
// in the box. Only a pressed Enter sends.
func TestComposerKeepsLineBreaksOfInsertedText(t *testing.T) {
	_, _, tt, sent := composerSubmitFixture(t)
	typeDraft(t, tt, "one\ntwo\n")
	tt.SetClipboard("three\nfour\n")
	tt.Key(ui.Cmd, ui.KeyV)
	tt.Frame()
	if got := draftValue(tt); len(*sent) != 0 || got != "one\ntwo\nthree\nfour\n" {
		t.Fatalf("the box holds %q, sent %q", got, *sent)
	}
}

// A message written while the hub is away stays above the box, to edit or take
// back, and goes out once the hub is back.
func TestMessageWaitsForTheHub(t *testing.T) {
	be := &recordingSendBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "th"})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ChatView(st, "th")
	}, 900, 700)
	t.Cleanup(tt.Close)
	st.SetConnection(state.ConnReconnecting)
	st.Touch(state.DomainConnection)
	tt.Frame()
	for _, text := range []string{"first message", "second message"} {
		typeDraft(t, tt, text)
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
	}
	if got := draftValue(tt); got != "" || len(be.sent) != 0 || len(st.Toasts) != 0 || !tt.HasText("Goes out when the hub is back (2)") || tt.HasText("Send again") {
		t.Fatalf("box %q, sent %d, texts=%q", got, len(be.sent), tt.Texts())
	}
	if err := tt.Click("Edit"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if got := draftValue(tt); got != "first message" || !tt.HasText("Goes out when the hub is back (1)") {
		t.Fatalf("box %q, texts=%q", got, tt.Texts())
	}
	st.SetConnection(state.ConnConnected)
	st.ShowThreads(st.Threads)
	st.Touch(state.DomainConnection, state.DomainThreads)
	tt.Frame()
	if len(be.sent) != 1 || be.sent[0].Text != "second message" || tt.HasText("Goes out") {
		t.Fatalf("sent %+v, texts=%q", be.sent, tt.Texts())
	}
}

// Text that can't be kept for later stays in the box.
func TestMessageThatCannotWaitStaysInTheBox(t *testing.T) {
	st := state.NewAppState(&recordingSendBackend{})
	st.Sound.SetMuted(true)
	st.LoadUnsent(nil, nil, context.Canceled)
	st.UpsertThread(protocol.Thread{ID: "th", Status: protocol.ThreadStatusIdle})
	st.SetConnection(state.ConnReconnecting)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(ui.Current().Theme().Dark, s.Color{})
		ChatView(st, "th")
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	typeDraft(t, tt, "keep me")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	tt.Frame()
	if got := draftValue(tt); got != "keep me" || len(st.Unsent("th")) != 0 {
		t.Fatalf("box %q, waiting %+v", got, st.Unsent("th"))
	}
}
