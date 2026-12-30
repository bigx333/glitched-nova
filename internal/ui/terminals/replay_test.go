package terminals

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
)

// asked is output, and whether a viewer was sent it before.
type asked struct {
	out   string
	shown bool
}

// replayConn plays outputs one by one, as the test sends them.
type replayConn struct {
	in    chan asked
	typed chan string
	shown bool
}

func (c *replayConn) Read(p []byte) (int, error) {
	a, ok := <-c.in
	if !ok {
		return 0, io.EOF
	}
	c.shown = a.shown
	return copy(p, a.out), nil
}
func (c *replayConn) Write(p []byte) (int, error) { c.typed <- string(p); return len(p), nil }
func (c *replayConn) Close() error                { return nil }
func (c *replayConn) Shown() bool                 { return c.shown }

// A program's questions are answered once, however often its output is shown.
func TestReplayedQuestionsAreNotAnsweredAgain(t *testing.T) {
	conn := &replayConn{in: make(chan asked, 8), typed: make(chan string, 64)}
	w := &shellReadinessConn{conn: conn, replay: newReplayFilter()}
	term, err := terminal.New(terminal.Options{Conn: w})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = term.Close() }()
	w.replay.use(term.Send)

	// Where the cursor is, what the terminal is, its colours, a mode, Kitty keys.
	const questions = "\x1b[6n\x1b[c\x1b[>c\x1b]10;?\x1b\\\x1b]11;?\x1b\\\x1b[?2026$p\x1b[?u"
	next := func(what string) string {
		t.Helper()
		select {
		case p := <-conn.typed:
			return p
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s", what)
			return ""
		}
	}
	conn.in <- asked{questions, true}
	conn.in <- asked{questions, true}
	conn.in <- asked{"new\x1b[6n", false}
	if got := next("answer to the new question"); !strings.HasSuffix(got, "R") {
		t.Errorf("the shell got %q first", got)
	}

	conn.in <- asked{"again\x1b[c", true}
	for end := time.Now().Add(5 * time.Second); !strings.Contains(term.Text(), "again"); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the replay isn't shown")
		}
	}
	for _, key := range []string{"l", "\x1b[A", "\x1b[97;5u", "\x1b[15~", "\x1b[I", "\x1b"} {
		term.Send([]byte(key))
		if got := next("key"); got != key {
			t.Errorf("after a replay the shell got %q for %q", got, key)
		}
	}
	close(conn.in)
}
