package terminals

import (
	"bytes"
	"crypto/rand"
	"io"
	"regexp"
	"strconv"
	"sync"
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
	case s.keys != nil && s.keys.appCursor.Load():
		t.Send([]byte{0x1b, 'O', byte(k)})
	default:
		t.Send([]byte{0x1b, '[', byte(k)})
	}
}

// HoldCtrl holds Ctrl for the next key, whichever keyboard it comes from. The
// shell needs Target.ScreenKeys.
func (s *Session) HoldCtrl(on bool) {
	t := s.Term.Peek()
	if t == nil || s.keys == nil || s.holdsCtrl() == on {
		return
	}
	s.Ctrl.Set(on)
	n := 0
	if on {
		s.holds++
		n = s.holds
	}
	t.Send(strconv.AppendInt([]byte(s.keys.mark), int64(n), 10))
}

// ToggleCtrl holds Ctrl, or lets go of it.
func (s *Session) ToggleCtrl() { s.HoldCtrl(!s.holdsCtrl()) }

// holdsCtrl is Ctrl, which may not have heard yet that a key used it.
func (s *Session) holdsCtrl() bool {
	return s.Ctrl.Peek() && s.keys != nil && s.keys.spent.Load() != int64(s.holds)
}

// PasteText types text into the shell as a paste, which Ctrl doesn't change.
func (s *Session) PasteText(text string) {
	if t := s.Term.Peek(); t != nil && text != "" {
		s.HoldCtrl(false)
		t.Paste(text)
	}
}

// shellKeys is what the link to a shell does with typed keys, for an on-screen
// keyboard. The terminal hands them over one by one, in order, and among them
// the marks of HoldCtrl: so Ctrl never goes to a key typed before it.
type shellKeys struct {
	appCursor atomic.Bool    // the program wants the arrows as a full-screen one does
	used      func(hold int) // the held Ctrl went to a key
	spent     atomic.Int64   // the last hold that did
	mark      string         // begins a mark; nobody else knows it
	hold      int            // the number of the hold, or 0

	// A key takes a round trip to the shell. The next ones wait here, so that
	// what Ctrl does to them is known at once.
	mu    sync.Mutex
	more  *sync.Cond
	queue [][]byte
	err   error
}

func newShellKeys(used func(hold int)) *shellKeys {
	k := &shellKeys{used: used, mark: "\x00" + rand.Text()}
	k.more = sync.NewCond(&k.mu)
	return k
}

// Write takes one typed item, or a mark.
func (k *shellKeys) Write(p []byte) (int, error) {
	if mark, ok := bytes.CutPrefix(p, []byte(k.mark)); ok {
		k.hold, _ = strconv.Atoi(string(mark))
		return len(p), nil
	}
	typed := bytes.Clone(k.typed(p))
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return 0, k.err
	}
	k.queue = append(k.queue, typed)
	k.more.Signal()
	return len(p), nil
}

// run sends what was typed to the shell until that fails or stop. It closes the
// shell's link then: one that takes no keys is of no use, and the view of a
// closed one can attach again.
func (k *shellKeys) run(shell io.WriteCloser) {
	defer func() { _ = shell.Close() }()
	for {
		k.mu.Lock()
		for len(k.queue) == 0 && k.err == nil {
			k.more.Wait()
		}
		if k.err != nil {
			k.mu.Unlock()
			return
		}
		p := k.queue[0]
		k.queue[0] = nil
		if k.queue = k.queue[1:]; len(k.queue) == 0 {
			k.queue = nil
		}
		k.mu.Unlock()
		if _, err := shell.Write(p); err != nil {
			k.stop(err)
		}
	}
}

func (k *shellKeys) stop(err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err == nil {
		k.err, k.queue = err, nil
	}
	k.more.Signal()
}

// escapeKey matches the keys that begin with Esc. What else does is the
// terminal's answer to a program, or the mouse.
var escapeKey = regexp.MustCompile(`(?s)^\x1b(O.|\[[0-9;:]*[~A-FHPQSZu]|.)$`)

// typed returns what p is with Ctrl, if it is held and p is a key.
func (k *shellKeys) typed(p []byte) []byte {
	if k.hold == 0 || len(p) == 0 || p[0] == 0x1b && len(p) > 1 && !escapeKey.Match(p) {
		return p
	}
	k.spent.Store(int64(k.hold))
	k.used(k.hold)
	k.hold = 0
	switch c := p[0]; {
	case len(p) == 3 && c == 0x1b && (p[1] == '[' || p[1] == 'O') && p[2] >= 'A' && p[2] <= 'D':
		return []byte{0x1b, '[', '1', ';', '5', p[2]}
	case len(p) > 1: // another key, or a word at once
	case c >= '@' && c <= '_' || c >= 'a' && c <= 'z':
		return []byte{c & 0x1f}
	case c == ' ':
		return []byte{0}
	case c == '?':
		return []byte{0x7f}
	}
	return p
}
