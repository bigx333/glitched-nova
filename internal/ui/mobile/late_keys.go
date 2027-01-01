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
// to it. A tap on Send takes another way and can overtake the last letters. So with the
// focus in the box, Send waits until the keyboard is quiet, and the box keeps the focus
// for a while longer: without it, letters that come even later would be dropped.
const (
	keysQuiet  = 400 * time.Millisecond  // without a letter, all have come
	keysLatest = 1200 * time.Millisecond // after which it is sent anyway
)

// lateKeys is what the composer knows of the keyboard.
type lateKeys struct {
	possible bool               // on this system
	sending  *ui.Signal[string] // the draft's chat (DraftChat) whose message waits for letters, or ""
	wait     *sendWait          // that message
	word     string             // that the keyboard composes
	sent     string             // the word that it composed at the last send, for a moment
	again    string             // the same once the keyboard goes on with it in the empty box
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
	c := ui.Current()
	ui.OnCleanup(func() { k.word, k.sent, k.again = "", "", "" })
	ui.Watch(s.draftTextSig.Get, func(string, string) { s.dropSentWord() })
	field.ObserveInput(func(ev ui.InputEvent) {
		if ev.Kind != ui.InputText && ev.Kind != ui.InputCompose && ev.Kind != ui.InputKeyDown {
			return
		}
		k.letters++
		// The keyboard hands over the whole word with each letter. Until it hears that
		// the box is empty, that is still the one that was sent.
		if ev.Kind != ui.InputKeyDown && ev.Text != "" {
			if k.sent != "" && len(ev.Text) > len(k.sent) {
				k.again = k.sent
			}
			k.sent = ""
			if !strings.HasPrefix(ev.Text, k.again) {
				k.again = "" // That word is gone, or never came.
			}
		} else if ev.Kind == ui.InputCompose { // It is committed, or was deleted.
			c.After(keysQuiet, func() {
				if k.word == "" && s.draftTextSig.Peek() == "" {
					k.again = ""
				}
			})
		}
		k.word = ""
		if ev.Kind == ui.InputCompose {
			k.word = ev.Text
		}
		if k.noted != nil {
			k.noted()
		}
	})
}

// sendAfterKeys calls send once the letters that were typed before are there.
func (s *Shell) sendAfterKeys(c *ui.Context, threadID, delivery string, send func(delivery string)) {
	k := &s.keys
	if !k.possible || !s.ComposerEl.Focused() {
		// Blur commits any marked text to draftTextSig before send reads it.
		// Without the focus, a keyboard's Enter can't press it again.
		c.Blur()
		s.dropSentWord()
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
		word := k.word
		s.commitMarked()
		send(delivery)
		if s.draftTextSig.Peek() == "" { // It took the text.
			k.sent = word
			c.After(keysLatest, func() { k.sent = "" })
		}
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
	s.dropSentWord()
}

// dropSentWord leaves of a word that the keyboard went on with after the send only
// what was typed since.
func (s *Shell) dropSentWord() {
	k := &s.keys
	if rest, ok := strings.CutPrefix(s.draftTextSig.Peek(), k.again); ok && k.again != "" {
		k.again = ""
		s.draftTextSig.Set(rest)
	}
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
