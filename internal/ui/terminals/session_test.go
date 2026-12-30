package terminals

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestShellSaysHowItEnded(t *testing.T) {
	for end, want := range map[Exit]string{
		{Known: true}:           "Exited (0)",
		{Known: true, Code: 3}:  "Exited (3)",
		{Known: true, Code: -1}: "Exited (signal)",
		{}:                      "Disconnected",
	} {
		if got := end.Label(); got != want {
			t.Errorf("%+v: %q, want %q", end, got, want)
		}
	}
}

// A new shell that can't be shown is still there: the next try is for it.
func TestNewShellThatFailsKeepsItsID(t *testing.T) {
	posted := make(chan func())
	s := New()
	target := Target{Post: func(fn func()) { posted <- fn }}
	target.Open = func(context.Context, string, string) (io.ReadWriteCloser, string, error) {
		return nil, "term_new", errors.New("no link")
	}
	s.Attach(target)
	(<-posted)()
	if s.ID.Peek() != "term_new" || s.Err.Peek() != "no link" {
		t.Errorf("the shell is %q, with %q", s.ID.Peek(), s.Err.Peek())
	}
}

// Leaving doesn't stop a shell from being made, but does stop an attach to one.
func TestDetachWhileAttaching(t *testing.T) {
	posted := make(chan func())
	answer := make(chan struct{})
	s := New()
	var dropped []string
	target := Target{
		Post:    func(fn func()) { posted <- fn },
		Dropped: func(id string) { dropped = append(dropped, id) },
		Open: func(ctx context.Context, _, id string) (io.ReadWriteCloser, string, error) {
			select {
			case <-ctx.Done():
				return nil, "", ctx.Err()
			case <-answer:
				a, _ := io.Pipe()
				return struct {
					io.ReadCloser
					io.Writer
				}{a, io.Discard}, "term_new", nil
			}
		},
	}
	s.Attach(target)
	s.Detach()
	answer <- struct{}{}
	(<-posted)()
	if !slices.Equal(dropped, []string{"term_new"}) || s.ID.Peek() != "" {
		t.Errorf("dropped %q, and the shell is %q", dropped, s.ID.Peek())
	}

	target.SessionID = "term_old"
	s.Attach(target)
	s.Detach()
	(<-posted)() // without an answer
	if len(dropped) != 1 || s.Err.Peek() != "" {
		t.Errorf("dropped %q, with %q", dropped, s.Err.Peek())
	}
}

type endHub struct {
	state.BaseBackend
	list  []protocol.TerminalSession
	fail  error
	gone  bool // it doesn't find the shell to end
	ended chan string
}

func (h *endHub) Call(_ context.Context, method string, params, result any) error {
	if method == protocol.MethodTerminalClose {
		h.ended <- params.(protocol.IDParams).ID
		if h.gone {
			return protocol.NewRPCError(protocol.ErrCodeNotFound, "not found", false)
		}
		return nil
	}
	result.(*protocol.TerminalListResult).Sessions = h.list
	return h.fail
}

func TestAskAndEnd(t *testing.T) {
	idle := []protocol.TerminalSession{{ID: "term_a", Running: true}}
	vim := []protocol.TerminalSession{{ID: "term_a", Running: true, Foreground: "vim"}}
	for name, c := range map[string]struct {
		list   []protocol.TerminalSession
		fail   error
		unsure bool
		want   string // the question
	}{
		"idle":              {list: idle, unsure: true},
		"a program runs":    {list: vim, want: "End vim?"},
		"no answer":         {fail: errors.New("timeout")},
		"no answer, unsure": {fail: errors.New("timeout"), unsure: true, want: "End this shell?"},
		"not a word on it":  {unsure: true, want: "End this shell?"},
	} {
		hub := &endHub{list: c.list, fail: c.fail, ended: make(chan string, 1)}
		st := state.NewAppState(hub)
		posted := make(chan func(), 2)
		began := false
		AskAndEnd(st, "term_a", "", c.unsure, func(fn func()) { posted <- fn }, func() { began = true }, nil)
		(<-posted)()
		if c.want == "" {
			if !began || st.Modal != nil || <-hub.ended != "term_a" {
				t.Errorf("%s: it doesn't end", name)
			}
			continue
		}
		if began || st.Modal == nil || st.Modal.Title != c.want {
			t.Errorf("%s: began %v, asks %+v", name, began, st.Modal)
			continue
		}
		end := st.Modal.OnConfirm
		st.ResetForHubSwitch()
		end()
		if began || len(posted) != 0 {
			t.Errorf("%s: a shell of another hub ends", name)
		}
	}
}

// A hub that doesn't find a shell may have lost the way to its machine since the
// machine was asked. Only the machine knows.
func TestEndingAShellThatTheHubDoesNotFind(t *testing.T) {
	running := []protocol.TerminalSession{{ID: "term_a", Running: true}}
	for name, c := range map[string]struct {
		before, after []protocol.TerminalSession
		machine       string
		fail          error
		unsure, want  bool
	}{
		"it still runs":       {before: running, after: running, machine: "gpu", unsure: true},
		"no answer":           {before: running, machine: "gpu", fail: errors.New("away"), unsure: true},
		"no machine":          {before: running, unsure: true},
		"it is gone":          {before: running, machine: "gpu", unsure: true, want: true},
		"nobody wants to ask": {before: running, after: running, want: true},
	} {
		hub := &endHub{list: c.before, gone: true, ended: make(chan string, 1)}
		posted, done := make(chan func()), make(chan bool, 1)
		AskAndEnd(state.NewAppState(hub), "term_a", c.machine, c.unsure, func(fn func()) { posted <- fn },
			func() { hub.list, hub.fail = c.after, c.fail }, func(ok bool) { done <- ok })
		(<-posted)()
		(<-posted)()
		if got := <-done; got != c.want {
			t.Errorf("%s: ended %v", name, got)
		}
	}
}
