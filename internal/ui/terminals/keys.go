package terminals

import (
	"bytes"
	"strconv"
	"sync/atomic"
)

// Key is one that an on-screen keyboard doesn't have.
type Key byte

const (
	KeyEsc   Key = 0x1b
	KeyTab   Key = '\t'
	KeyUp    Key = 'A' // the arrows by the letter that ends their sequence
	KeyDown  Key = 'B'
	KeyRight Key = 'C'
	KeyLeft  Key = 'D'
)

// Press types k into the shell.
func (s *Session) Press(k Key) {
	t := s.Term.Peek()
	switch {
	case t == nil:
	case k == KeyEsc || k == KeyTab:
		t.Send([]byte{byte(k)})
	case s.keys.appCursor.Load():
		t.Send([]byte{0x1b, 'O', byte(k)})
	default:
		t.Send([]byte{0x1b, '[', byte(k)})
	}
}

// HoldCtrl holds Ctrl for the next key, whichever keyboard it comes from.
func (s *Session) HoldCtrl(on bool) {
	if s.Ctrl.Peek() == on {
		return
	}
	s.Ctrl.Set(on)
	n := 0
	if on {
		s.holds++
		n = s.holds
	}
	if t := s.Term.Peek(); t != nil {
		t.Send(strconv.AppendInt([]byte(ctrlMark), int64(n), 10))
	}
}

// PasteText types text into the shell as a paste, which Ctrl doesn't change.
func (s *Session) PasteText(text string) {
	if t := s.Term.Peek(); t != nil && text != "" {
		s.HoldCtrl(false)
		t.Paste(text)
	}
}

// ctrlMark goes to the link among what is typed, with the number of the hold,
// or 0 to let go: what was typed before it may still wait for a slow link, and
// must not become a control character. It never leaves the link.
const ctrlMark = "\x00nova-ctrl:"

// shellKeys is what the link knows of the keys.
type shellKeys struct {
	appCursor atomic.Bool    // the program wants the arrows as a full-screen one does
	used      func(hold int) // the held Ctrl went to a key
	hold      int            // of Ctrl; only Write uses it
}

// typed returns what p, one item that was typed, is with Ctrl if it is held.
func (k *shellKeys) typed(p []byte) []byte {
	if mark, ok := bytes.CutPrefix(p, []byte(ctrlMark)); ok {
		k.hold, _ = strconv.Atoi(string(mark))
		return nil
	}
	if k.hold == 0 || len(p) == 0 {
		return p
	}
	arrow := len(p) == 3 && p[0] == 0x1b && (p[1] == '[' || p[1] == 'O') && p[2] >= 'A' && p[2] <= 'D'
	if p[0] == 0x1b && len(p) > 1 && !arrow && !bytes.HasPrefix(p, []byte("\x1b[200~")) {
		return p // what the terminal answers to a program, not a key
	}
	k.used(k.hold)
	k.hold = 0
	switch c := p[0]; {
	case arrow:
		return []byte{0x1b, '[', '1', ';', '5', p[2]}
	case len(p) > 1: // a paste, or a word at once
	case c >= '@' && c <= '_' || c >= 'a' && c <= 'z':
		return []byte{c & 0x1f}
	case c == ' ':
		return []byte{0}
	case c == '?':
		return []byte{0x7f}
	}
	return p
}
