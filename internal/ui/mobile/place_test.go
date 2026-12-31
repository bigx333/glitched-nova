package mobile

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// sentFromPhone sends "Mine" in a long chat and returns where it shows.
func sentFromPhone(t *testing.T) (st *state.AppState, sh *Shell, tt *ui.Tester, top float32) {
	t.Helper()
	st, sh, tt = toolsChat(t, 390, 30, false)
	changeChat(st, tt, func() {
		st.Backend.(*mockMobileBackend).sendRes = &protocol.MessageSendResult{Message: &protocol.Message{ID: "hub", ThreadID: toolsThread, Role: protocol.RoleUser, Status: "complete", Text: "Mine", CreatedAt: time.Now()}}
		sh.DraftText = "Mine"
		sh.draftTextSig.Set("Mine")
	})
	tapByLabel(t, tt, "Send message")
	advanceFrames(tt, 300*time.Millisecond)
	top = inChat(t, tt, "sent", "Mine").Y
	if top > 200 {
		t.Fatalf("the message is at %v", top)
	}
	return st, sh, tt, top
}

func replyOnPhone(st *state.AppState, tt *ui.Tester, text string) {
	changeChat(st, tt, func() {
		msgs := st.ActiveMessages[toolsThread]
		if n := len(msgs); msgs[n-1].ID == "reply" {
			msgs = msgs[:n-1]
		}
		st.ActiveMessages[toolsThread] = append(msgs[:len(msgs):len(msgs)], answer("reply", text))
	})
}

func stays(t *testing.T, tt *ui.Tester, when, text string, at float32) {
	t.Helper()
	if y := inChat(t, tt, when, text).Y; math.Abs(float64(y-at)) > 1 {
		t.Errorf("%s: %q is at %v, was at %v", when, text, y, at)
	}
}

func TestSentMessageStaysAtTheTopOfThePhone(t *testing.T) {
	st, sh, tt, top := sentFromPhone(t)
	// The keyboard opens over the room below the reply.
	replyOnPhone(st, tt, "Working.")
	tt.SetInsets(47, 0, 336, 0)
	advanceFrames(tt, 300*time.Millisecond)
	stays(t, tt, "keyboard open", "Mine", top)
	tt.SetInsets(47, 0, 34, 0)
	advanceFrames(tt, 300*time.Millisecond)
	stays(t, tt, "keyboard closed", "Mine", top)

	for i := range 6 {
		replyOnPhone(st, tt, "Working."+strings.Repeat("\n\nA line.", i))
		stays(t, tt, fmt.Sprint("part ", i), "Mine", top)
	}
	// Steps come, and their group opens and closes.
	changeChat(st, tt, func() {
		for i := range 4 {
			it := toolItem(fmt.Sprint("live-", i), "", time.Now(), protocol.TurnPhaseDone)
			it.MessageID = "reply"
			st.ActiveTurnItems[toolsThread] = append(st.ActiveTurnItems[toolsThread], it)
		}
	})
	stays(t, tt, "steps", "Mine", top)
	for _, when := range []string{"group open", "group closed"} {
		st.Dispatch(func() {
			sh.holdChat()
			setClusterOpen(sh.ExpandedItems, st.ActiveTurnItems[toolsThread][len(st.ActiveTurnItems[toolsThread])-4:], when == "group open")
			sh.touch()
		})
		advanceFrames(tt, 300*time.Millisecond)
		stays(t, tt, when, "Mine", top)
	}

	// A reply longer than the view is followed.
	replyOnPhone(st, tt, strings.Repeat("A line.\n\n", 80)+"The very end")
	advanceFrames(tt, 300*time.Millisecond)
	inChat(t, tt, "long", "The very end")
}

func TestPhoneChatOpensWhereItWasRead(t *testing.T) {
	st, sh, tt := toolsChat(t, 390, 60, false)
	open := func(id string) {
		st.Dispatch(func() { sh.openThread(st, id) })
		advanceFrames(tt, 300*time.Millisecond)
	}
	sh.ChatScroll.ScrollTo(0, 3000)
	advanceFrames(tt, 300*time.Millisecond)
	var read string
	for _, s := range tt.Texts() {
		if r, ok := tt.Find(s); ok && strings.HasPrefix(s, "Answer ") && r.Y > 200 && r.Y < 500 {
			read = s
		}
	}
	at := inChat(t, tt, "reading", read).Y
	open("th-1")
	changeChat(st, tt, func() {
		early := answer("early", "Earlier")
		early.CreatedAt = st.ActiveMessages[toolsThread][0].CreatedAt.Add(-time.Minute)
		st.ActiveMessages[toolsThread] = append(append([]protocol.Message{early}, st.ActiveMessages[toolsThread]...), answer("new", "Something new"))
	})
	open(toolsThread)
	stays(t, tt, "opened again", read, at)
	inChat(t, tt, "opened further up", "Jump to latest")
	tapByLabel(t, tt, "Jump to latest")
	advanceFrames(tt, 300*time.Millisecond)
	inChat(t, tt, "at the end", "Something new")
	open("th-1")
	open(toolsThread)
	inChat(t, tt, "left at the end", "Something new")
}

// Only a chat that the user scrolled up in opens there again. Others open at
// their newest message, as does one whose messages are gone.
func TestPhoneChatOpensAtItsNewestUnlessScrolledUp(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester)
	}{
		{"a group opened at the end", func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
			st.Dispatch(func() {
				sh.holdChat()
				items := st.ActiveTurnItems[toolsThread]
				setClusterOpen(sh.ExpandedItems, items[len(items)-6:], true)
				sh.touch()
			})
			advanceFrames(tt, 300*time.Millisecond)
			changeChat(st, tt, func() {
				msgs := append([]protocol.Message(nil), st.ActiveMessages[toolsThread]...)
				msgs[len(msgs)-1].Text += strings.Repeat("\n\nA line.", 60) + "\n\nThe very end"
				st.ActiveMessages[toolsThread] = msgs
			})
			if y, ok := tt.Find("The very end"); ok && y.Y < 600 {
				t.Fatal("the end still shows")
			}
		}},
		{"near the end", func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
			sh.ChatScroll.ScrollTo(0, sh.ChatScroll.MaxY()-60)
		}},
		{"messages gone", func(t *testing.T, st *state.AppState, sh *Shell, tt *ui.Tester) {
			sh.ChatScroll.ScrollTo(0, 3000)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			st, sh, tt := toolsChat(t, 390, 60, false)
			c.do(t, st, sh, tt)
			advanceFrames(tt, 300*time.Millisecond)
			if kept := st.ChatPlaceOf(toolsThread) != nil; kept != (c.name == "messages gone") {
				t.Errorf("a place is kept: %v", kept)
			}
			st.Dispatch(func() { sh.openThread(st, "th-1") })
			advanceFrames(tt, 300*time.Millisecond)
			changeChat(st, tt, func() {
				if c.name == "messages gone" {
					st.ActiveMessages[toolsThread], st.ActiveTurnItems[toolsThread] = nil, nil
					for i := range 40 {
						st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], answer(fmt.Sprint("other-", i), fmt.Sprint("Other ", i)))
					}
				}
				st.ActiveMessages[toolsThread] = append(st.ActiveMessages[toolsThread], answer("new", "Something new"))
			})
			st.Dispatch(func() { sh.openThread(st, toolsThread) })
			advanceFrames(tt, 300*time.Millisecond)
			inChat(t, tt, "opened again", "Something new")
		})
	}
}
