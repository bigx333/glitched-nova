package mobile

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

func openChatContents(t *testing.T, tt *ui.Tester) {
	t.Helper()
	press(t, tt, "Thread menu")
	pressRow(t, tt, "Contents")
}

// timesShown counts text on screen. The chat stays there behind its contents.
func timesShown(tt *ui.Tester, text string) (n int) {
	for _, s := range tt.Texts() {
		if s == text {
			n++
		}
	}
	return n
}

func TestPhoneContentsGoToAMessage(t *testing.T) {
	_, sh, tt := toolsChat(t, 390, 30, false)
	openChatContents(t, tt)
	wantTexts(t, tt, "Your messages", "Agent messages", "Question 29")
	if timesShown(tt, "Question 29") != 2 || timesShown(tt, "Answer 29") != 1 || tt.HasText("Load earlier messages") {
		t.Errorf("shows %q", tt.Texts())
	}
	press(t, tt, "Question 25")
	if sh.contents.open.Peek() || !tt.HasText("Question 25") || !tt.HasText("Answer 25") || tt.HasText("Answer 29") {
		t.Errorf("after the tap: open %t, %q", sh.contents.open.Peek(), tt.Texts())
	}

	// It opens at the message on screen, on either tab.
	openChatContents(t, tt)
	if got := thread.NearestContents(sh.contents.at, len(sh.contents.at)-1, thread.ContentsUser); got != "u-run-25" {
		t.Errorf("the message on screen is %q", got)
	}
	if timesShown(tt, "Question 25") != 2 || tt.HasText("Question 0") {
		t.Errorf("the list opens elsewhere: %q", tt.Texts())
	}
	press(t, tt, "Agent messages")
	wantTexts(t, tt, "Answer 25")
	press(t, tt, "Answer 24")
	if sh.contents.open.Peek() || !tt.HasText("Answer 24") {
		t.Errorf("after the tap on a reply: %q", tt.Texts())
	}
}

// The contents of what isn't loaded come with the chat's own earlier messages.
func TestPhoneContentsLoadEarlierMessages(t *testing.T) {
	b := newLongChat(40)
	for i := range b.msgs {
		if i%2 == 0 {
			b.msgs[i].Role, b.msgs[i].RunID = protocol.RoleUser, ""
		}
		b.msgs[i].Text = longText(i) // one line, to be found by it
	}
	st, tt := openLongChat(t, b, nil)
	reads := b.reads
	openChatContents(t, tt)
	b.fail = errors.New("host is away")
	press(t, tt, "Load earlier messages")
	wantTexts(t, tt, "host is away", "Try again")
	b.fail = nil
	for st.HasEarlierMessages(toolsThread) {
		had := len(st.MessagesFor(toolsThread))
		label := "Load earlier messages"
		if tt.HasText("Try again") {
			label = "Try again"
		}
		press(t, tt, label)
		if len(st.MessagesFor(toolsThread)) == had {
			t.Fatalf("nothing more was loaded: %q", tt.Texts())
		}
	}
	if tt.HasText("Load earlier messages") || b.reads <= reads+1 {
		t.Errorf("all are loaded after %d reads, but it shows %q", b.reads-reads, tt.Texts())
	}
	for range 4 {
		tt.Scroll(ui.Point{X: 195, Y: 600}, 0, -5000)
		settle(tt)
	}
	press(t, tt, longText(0))
	if !tt.HasText(longText(0)) || !tt.HasText(longText(1)) || len(st.Toasts) != 0 {
		t.Errorf("after the tap: %q, %+v", tt.Texts(), st.Toasts)
	}
}

func TestPhoneContentsOnlyOfALongChatOnScreen(t *testing.T) {
	has := func(st *state.AppState, sh *Shell) bool {
		th, _ := chatThread(st, toolsThread)
		_, ok := sh.contentsRow(st, *th)
		return ok
	}
	st, sh, tt := toolsChat(t, 390, 2, false)
	if has(st, sh) {
		t.Error("a short chat has contents")
	}
	changeChat(st, tt, func() {
		st.NoteEarlierMessages(toolsThread)
		if !has(st, sh) { // before the chat, all of it on screen, loads them
			t.Error("a chat with earlier messages has none")
		}
	})

	st, sh, tt = toolsChat(t, 390, 5, false)
	if !has(st, sh) {
		t.Error("a long chat has none")
	}
	openChatContents(t, tt)
	sh.openThread(st, "th-1")
	advanceFrames(tt, time.Second)
	if sh.contents.open.Peek() || has(st, sh) {
		t.Error("they stay as another chat opens")
	}
}

// New messages join the list while it shows, and one without text has a name.
func TestPhoneContentsFollowTheChat(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 4, false)
	openChatContents(t, tt)
	changeChat(st, tt, func() {
		at := time.Now()
		st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread],
			protocol.Message{ID: "new", ThreadID: toolsThread, Role: protocol.RoleUser, Status: "complete", Text: "One more", CreatedAt: at},
			protocol.Message{ID: "pic", ThreadID: toolsThread, Role: protocol.RoleUser, Status: "complete", CreatedAt: at.Add(time.Second),
				Attachments: []protocol.Attachment{{ID: "a", MimeType: "image/png"}}})
	})
	advanceFrames(tt, time.Second)
	wantTexts(t, tt, fmt.Sprint("Question ", 3), "One more", "Image attachment")
}

// The sheet works with the chat's list, so it goes with it.
func TestPhoneContentsCloseWithTheList(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 5, false)
	openChatContents(t, tt)
	changeChat(st, tt, func() { st.ActiveMessages[toolsThread], st.ActiveTurnItems[toolsThread] = nil, nil })
	if sh.contents.open.Peek() || sh.chatView != nil {
		t.Errorf("open %t, list kept %t", sh.contents.open.Peek(), sh.chatView != nil)
	}
}

// A notification can open the chat of the Chat tab once more, over the tab. The
// contents belong to the list that was there before.
func TestPhoneContentsCloseWhenTheChatOpensAgain(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 30, false)
	st.Dispatch(func() {
		sh.ActiveThreadID, sh.ActiveTab = "", TabChat
		sh.touch()
	})
	advanceFrames(tt, time.Second)
	if sh.currentChatThreadID(st) != toolsThread || sh.chatView == nil {
		t.Fatalf("the Chat tab shows %q: %q", sh.currentChatThreadID(st), tt.Texts())
	}
	openChatContents(t, tt)
	old := sh.chatView
	if sh.contents.view.Peek() != old || !sh.contents.open.Peek() {
		t.Fatal("the contents are not open")
	}
	sh.openThread(st, toolsThread)
	advanceFrames(tt, time.Second)
	if sh.contents.open.Peek() || !old.gone || sh.chatView == nil || sh.chatView == old {
		t.Errorf("open %t, old list gone %t, new one %t", sh.contents.open.Peek(), old.gone, sh.chatView != nil && sh.chatView != old)
	}
	sh.openContents(st, old)
	if sh.contents.open.Peek() {
		t.Error("the contents of a list that is gone open")
	}

	openChatContents(t, tt)
	press(t, tt, "Question 25")
	if !tt.HasText("Question 25") || tt.HasText("Answer 29") {
		t.Errorf("after the tap: %q", tt.Texts())
	}
	back(tt)
	advanceFrames(tt, time.Second)
	openChatContents(t, tt) // the Chat tab has its own again
	wantTexts(t, tt, "Your messages")
}

// Without messages of the agent there is no tab to leave theirs, so the user's
// show.
func TestPhoneContentsLeaveAnEmptyTab(t *testing.T) {
	st, _, tt := toolsChat(t, 390, 5, false)
	openChatContents(t, tt)
	press(t, tt, "Agent messages")
	changeChat(st, tt, func() {
		st.ActiveMessages[toolsThread] = slices.DeleteFunc(slices.Clone(st.ActiveMessages[toolsThread]), func(m protocol.Message) bool { return m.Role != protocol.RoleUser })
	})
	advanceFrames(tt, time.Second)
	if timesShown(tt, "Question 3") != 2 || tt.HasText("Agent messages") || tt.HasText("None of the loaded messages are yours.") {
		t.Errorf("shows %q", tt.Texts())
	}
}
