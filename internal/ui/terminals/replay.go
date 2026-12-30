package terminals

import (
	"bytes"
	"crypto/rand"
	"regexp"
	"sync"
)

// replayFilter drops what the terminal answers to output that is replayed. The
// program got its answer when that was new; now the shell would take another as
// typed, and Enter would run it.
type replayFilter struct {
	mark  string // begins a mark; nobody else knows it
	shown bool   // for the reader alone
	drop  bool   // for the writer alone

	once sync.Once
	set  chan struct{}      // closed once send is
	send func(typed []byte) // to the terminal, or nil if there is none
}

func newReplayFilter() *replayFilter {
	return &replayFilter{mark: "\x00" + rand.Text(), set: make(chan struct{})}
}

// use tells where marks go. Reading waits for it.
func (f *replayFilter) use(send func(typed []byte)) {
	f.once.Do(func() { f.send = send; close(f.set) })
}

// reads hears whether what the terminal draws from now on is a replay. It has
// put its answers in its queue of typed input before it reads on, so a mark in
// that queue tells which are to a replay.
func (f *replayFilter) reads(shown bool) {
	if f.shown == shown {
		return
	}
	f.shown = shown
	if <-f.set; f.send != nil {
		f.send(append([]byte(f.mark), map[bool]byte{true: '1', false: '0'}[shown]))
	}
}

// answer matches the terminal's answers, but not that it has the focus or lost
// it, nor the mouse.
var answer = regexp.MustCompile(`(?s)^\x1b([\]P_].+|\[[?>=0-9;$]*[Rcnty]|\[\?[0-9]*u)$`)

// drops says whether p, one item of typed input, isn't for the shell.
func (f *replayFilter) drops(p []byte) bool {
	if on, ok := bytes.CutPrefix(p, []byte(f.mark)); ok {
		f.drop = string(on) == "1"
		return true
	}
	return f.drop && answer.Match(p)
}
