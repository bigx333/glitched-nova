package mobile

import (
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

// Android's keyboard is an app of its own, and hands over what is typed when it gets
// to it. A tap on Send takes another way and can overtake the last letters. So just
// after typing, Send waits until the keyboard is quiet, and the box keeps the focus
// for a while longer: without it, letters that come even later would be dropped.
const (
	keysQuiet    = 400 * time.Millisecond  // without a letter, all have come
	keysLatest   = 1200 * time.Millisecond // after which it is sent anyway
	typingRecent = 2 * time.Second         // after the last letter, no other is on its way
)

// lateKeys is what the composer knows of the keyboard.
type lateKeys struct {
	possible bool               // on this system
	sending  *ui.Signal[string] // the draft's chat (DraftChat) whose message waits for letters, or ""
	wait     *sendWait          // that message
	recent   bool               // something was typed not long ago
	letters  int                // counts what came
	noted    func()             // tells the wait of a letter
}

func (s *Shell) lateSend() *ui.Signal[string] {
	if s.keys.sending == nil {
		s.keys.sending = ui.NewSignal("")
	}
	return s.keys.sending
}

// watchKeys follows what the keyboard hands over to field.
func (s *Shell) watchKeys(field *ui.TextAreaElement) {
	k := &s.keys
	if !k.possible {
		return
	}
	c, cancel := ui.Current(), func() {}
	ui.OnCleanup(func() {
		cancel()
		k.recent = false
	})
	field.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind != ui.InputText && ev.Kind != ui.InputCompose && ev.Kind != ui.InputKeyDown {
			return
		}
		k.recent = true
		k.letters++
		cancel()
		cancel = c.After(typingRecent, func() { k.recent = false })
		if k.noted != nil {
			k.noted()
		}
	})
}

// sendAfterKeys calls send once the letters that were typed before are there.
func (s *Shell) sendAfterKeys(c *ui.Context, threadID, delivery string, send func(delivery string)) {
	k := &s.keys
	if !k.recent || !s.ComposerEl.Focused() {
		// Blur commits any marked text to draftTextSig before send reads it.
		// Without the focus, a keyboard's Enter can't press it again.
		c.Blur()
		send(delivery)
		return
	}
	w := &sendWait{threadID: threadID, delivery: delivery}
	k.wait = w
	s.lateSend().Set(s.DraftChat)
	done := func() {
		if k.wait != w {
			return // The chat was left, which took it over.
		}
		s.endLateSend()
		s.commitMarked()
		send(delivery)
		s.blurAfterKeys(c)
	}
	quiet := c.After(keysQuiet, done)
	k.noted = func() {
		quiet()
		quiet = c.After(keysQuiet, done)
	}
	c.After(keysLatest, done)
}

func (s *Shell) endLateSend() {
	s.keys.wait, s.keys.noted = nil, nil
	s.lateSend().Set("")
}

// commitMarked makes the word that the keyboard still marks part of the draft.
func (s *Shell) commitMarked() {
	s.composerText.SetTextSelection(math.MaxInt32, math.MaxInt32)
}

// blurAfterKeys lets the keyboard go once no more letters can come, unless the user
// writes on.
func (s *Shell) blurAfterKeys(c *ui.Context) {
	field, n := s.ComposerEl, s.keys.letters
	c.After(keysLatest, func() {
		if s.ComposerEl == field && s.keys.letters == n && field.Focused() {
			c.Blur()
		}
	})
}

// leaveLateSend has a message that waits for letters go without its chat, which the
// user leaves.
func (s *Shell) leaveLateSend(st *state.AppState) {
	w := s.keys.wait
	if w == nil {
		return
	}
	s.endLateSend()
	s.commitMarked()
	s.DraftText = s.draftTextSig.Peek()
	// A new chat would take the user to it, and what isn't a plain message needs its
	// chat. Those stay its draft.
	if w.text = s.DraftText; w.threadID == "" || st.EditedMessage(w.threadID) != "" || strings.HasPrefix(strings.TrimSpace(w.text), "/") || thread.PlanWaits(st, w.threadID, w.text) {
		return
	}
	s.waitToSend(w)
}
