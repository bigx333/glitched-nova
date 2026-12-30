package mobile

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

// hubAnswer is a hub that answers each read of a chat so.
type hubAnswer struct {
	state.BaseBackend
	res protocol.MessageListResult
	err error
}

func (a hubAnswer) ListMessages(context.Context, protocol.MessageListParams) (protocol.MessageListResult, error) {
	return a.res, a.err
}

// messagesLoaded has the chats read from a hub that holds what st holds, so that
// opening them doesn't replace that with the backend's messages.
func messagesLoaded(st *state.AppState, sh *Shell, threadIDs ...string) {
	for _, id := range threadIDs {
		messagesAnswered(st, sh, hubAnswer{res: protocol.MessageListResult{
			Unchanged: true, HasMore: st.HasEarlierMessages(id), Messages: st.ActiveMessages[id], TurnItems: st.ActiveTurnItems[id],
			Requests: st.ActiveRequests[id], Queue: st.QueuedMessages[id], ReplyActions: st.ActiveReplyActions[id],
		}}, id)
	}
}

// messagesAnswered has the chats read their messages from a, until they don't
// try again.
func messagesAnswered(st *state.AppState, sh *Shell, a hubAnswer, threadIDs ...string) {
	backend, conn, pause := st.Backend, st.Connection, chat.RetryPause
	defer func() { st.Backend, st.Connection, chat.RetryPause = backend, conn, pause }()
	st.Backend, st.Connection, chat.RetryPause = a, state.ConnConnected, 0
	for _, id := range threadIDs {
		sh.history(st, id).Reload()
		for range 2 {
			sh.history(st, id).Ensure()
		}
	}
}

// A piece of a reply that got lost on its way comes with the messages, which
// the chat reads again.
func TestPhoneBringsALostPieceOfAReply(t *testing.T) {
	const tid = "th-1"
	reply := protocol.Message{ID: "m", ThreadID: tid, RunID: "r", Role: agent, Status: "streaming", Text: "The quick ", CreatedAt: time.Unix(1, 0)}
	be := &mockMobileBackend{messages: map[string][]protocol.Message{tid: {reply}}}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	sh.openThread(st, tid)
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	tt.Frame()
	arrives := func(offset int, text string) {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, ThreadID: tid, RunID: "r",
			Text: &protocol.TextDelta{MessageID: "m", Delta: text, Offset: &offset}}})
		tt.Frame()
	}
	reads := be.listMessagesCalls
	arrives(16, "jumps") // after "brown ", which is lost
	reply.Text = "The quick brown "
	be.messages[tid] = []protocol.Message{reply}
	arrives(21, " over")
	tt.Advance(time.Second)
	if n := be.listMessagesCalls - reads; n != 1 {
		t.Errorf("read the messages %d times for one lost piece, want 1", n)
	}
	if !tt.HasText("The quick brown jumps over") {
		t.Errorf("the reply lacks a piece: %q", tt.Texts())
	}
}

// A hub that keeps giving the reply without the lost piece is asked a few times.
func TestPhoneStopsAskingForALostPiece(t *testing.T) {
	const tid = "th-1"
	be := &mockMobileBackend{messages: map[string][]protocol.Message{tid: {{ID: "m", ThreadID: tid, RunID: "r", Role: agent, Status: "streaming", Text: "The ", CreatedAt: time.Unix(1, 0)}}}}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	sh.openThread(st, tid)
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	tt.Frame()
	reads, offset := be.listMessagesCalls, 10
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaTextDelta, ThreadID: tid, RunID: "r",
		Text: &protocol.TextDelta{MessageID: "m", Delta: "brown", Offset: &offset}}})
	for range 60 {
		tt.Advance(250 * time.Millisecond)
	}
	if n := be.listMessagesCalls - reads; n < 2 || n > 6 {
		t.Errorf("read the messages %d times in 15 seconds, want a few", n)
	}
}

// A chat that closes takes its waiting reads with it, also to another hub.
func TestPhoneClosedChatAsksNoOtherHub(t *testing.T) {
	const tid = "th-1"
	be := &mockMobileBackend{messages: map[string][]protocol.Message{tid: {{ID: "m", ThreadID: tid, Role: user, Status: "complete", Text: "Of the first hub", CreatedAt: time.Unix(1, 0)}}}}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	sh.openThread(st, tid)
	tt := newPhoneTester(t, st, sh)
	defer tt.Close()
	tt.Frame()
	st.NoteEventStreamStarted()
	tt.Frame() // it will read again
	reads := be.listMessagesCalls
	switchHub(st, sh, "other")
	st.Connection = state.ConnConnected
	st.Notify()
	for range 8 {
		tt.Advance(250 * time.Millisecond)
	}
	if n := be.listMessagesCalls - reads; n != 0 {
		t.Errorf("the other hub was asked %d times for the chat before", n)
	}
}

// A chat that is left before it was drawn isn't read.
func TestPhoneChatThatIsNotThereReadsNothing(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	sh := NewShell()
	var window *ui.Context
	tt := ui.NewTester(func() {
		window = ui.Current()
		RootView(st, sh)
	}, 390, 844)
	defer tt.Close()
	tt.Frame()
	reads := be.listMessagesCalls
	window.Post(func() { // as an event does, all in one
		sh.openThread(st, "th-1")
		switchHub(st, sh, "other")
	})
	tt.Frame()
	tt.Advance(time.Second)
	if n := be.listMessagesCalls - reads; n != 0 {
		t.Errorf("read a chat that never showed %d times", n)
	}
}
