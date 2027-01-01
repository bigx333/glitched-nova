package state

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

type rollbackHub struct {
	BaseBackend
	calls    []string
	previews []protocol.ThreadRollbackPreview
	refuse   error // by the first rollback
	old      bool
	params   protocol.ThreadRollbackParams
	undo     *protocol.RollbackUndo
	lost     error // by each call while it is set
	away     error // the same for reads
}

func (h *rollbackHub) Call(_ context.Context, method string, params, result any) error {
	h.calls = append(h.calls, method)
	if h.lost != nil {
		return h.lost
	}
	if h.old {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method: "+method, false)
	}
	switch out := result.(type) {
	case *protocol.ThreadRollbackPreview:
		*out = h.previews[0]
		if len(h.previews) > 1 {
			h.previews = h.previews[1:]
		}
	case *protocol.ThreadRollbackResult:
		h.params = params.(protocol.ThreadRollbackParams)
		if err := h.refuse; err != nil {
			h.refuse = nil
			return err
		}
		*out = protocol.ThreadRollbackResult{OK: true, Undo: h.undo}
	case *protocol.ThreadRollbackStateResult:
		if h.away != nil {
			return h.away
		}
		out.Undo = h.undo
	}
	return nil
}

func rollbackState(h *rollbackHub) *AppState {
	st := NewAppState(h)
	st.Threads = []protocol.Thread{{ID: "th-1", WorktreePath: "/w"}}
	return st
}

func TestRollbackAsksAgainIfTheFilesChanged(t *testing.T) {
	file := []protocol.RollbackFile{{Path: "a.go", Action: protocol.RollbackDeletes, Uncommitted: true}}
	h := &rollbackHub{
		previews: []protocol.ThreadRollbackPreview{{CheckpointID: "cp", State: "1", CopyLimit: 9, Files: file}, {CheckpointID: "cp", State: "2", CopyLimit: 9, Files: file}},
		refuse:   protocol.NewRPCError(protocol.ErrCodeConflict, "changed", false),
		undo:     &protocol.RollbackUndo{ID: "u"},
	}
	st := rollbackState(h)
	st.RollbackThread("th-1", "", nil)
	first := st.Modal
	first.OnConfirm()
	if st.Modal == first || !strings.Contains(st.Modal.Body, "nothing was rolled back yet") || len(st.Toasts) != 0 {
		t.Fatalf("it shows %+v, %+v", st.Modal, st.Toasts)
	}
	st.Modal.OnConfirm()
	if h.params.State != "2" || h.params.WithoutUndo || st.RollbackUndo("th-1") == nil || st.Toasts[0].ActionLabel != "Undo" {
		t.Fatalf("it asks for %+v and shows %+v", h.params, st.Toasts)
	}

	// Later work changed one of the files.
	h.undo = nil
	st.applyDelta(&protocol.DeltaEvent{Kind: protocol.DeltaGitChange, GitChange: &protocol.GitChangeDelta{WorktreePath: "/w", Cause: "turn"}})
	if st.RollbackUndo("th-1") != nil {
		t.Error("the undo is still offered")
	}
}

func TestRollbackNeedsAMachineThatShowsItFirst(t *testing.T) {
	h := &rollbackHub{old: true}
	st := rollbackState(h)
	st.RollbackThread("th-1", "cp", nil)
	if st.Modal != nil || len(h.calls) != 1 || len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, "Update it there") {
		t.Fatalf("%q, %+v", h.calls, st.Toasts)
	}
}

func TestRollbackQuestion(t *testing.T) {
	p := protocol.ThreadRollbackPreview{Commits: 1, Running: true, CopyBytes: 3 << 29, CopyLimit: 1 << 30}
	for i := range 12 {
		p.Files = append(p.Files, protocol.RollbackFile{Path: fmt.Sprintf("f%02d", i), Action: protocol.RollbackChanges, Uncommitted: i < 2})
	}
	m := RollbackQuestion(p, "the latest checkpoint")
	for _, want := range []string{"f00: changes, has uncommitted edits", "f07: changes\n", "and 4 more", "in 2 files go too", "keeps the 1 commit made", "run that is going stops", "can't undo this", "1.5 GB", "up to 1 GB"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("no %q in\n%s", want, m.Body)
		}
	}
	if m.Title != "Roll back 12 files?" || m.ConfirmLabel != "Roll back without undo" || !m.Danger || strings.Contains(m.Body, "f08") {
		t.Errorf("%+v", m)
	}
}

// Both apps ask with this question. It says why the files stay, and the message can
// still be sent.
func TestEditSaysThatFilesAreOfAnotherFolder(t *testing.T) {
	const why = "These files belong to /old, where this thread worked then. Move the thread back there to roll them back."
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"another folder": {protocol.NewRPCError(protocol.ErrCodePrecondition, why, false), why + "\n\nIf you send it, the files stay as they are now."},
		"unknown":        {fmt.Errorf("git broke"), "Nova can't tell which files changed since this message: git broke\n\nIf you send it, the files stay as they are now."},
	} {
		st, sent := rollbackState(&rollbackHub{}), false
		st.askBeforeEdit(rollbackAsk{threadID: "th-1", messageID: "m", send: func(back *protocol.ThreadRollbackParams) { sent = back == nil }}, protocol.ThreadRollbackPreview{}, tc.err)
		if m := st.Modal; m == nil || m.Title != "Send without restoring files?" || m.Body != tc.want {
			t.Fatalf("%s: %+v", name, m)
		}
		if st.Modal.OnConfirm(); !sent {
			t.Errorf("%s: the message wasn't sent", name)
		}
	}
}

// The connection drops during a rollback: the app says so in plain words, and once it
// is back what became of the files. It never rolls back a second time.
func TestRollbackWhoseAnswerIsLost(t *testing.T) {
	file := []protocol.RollbackFile{{Path: "a.go", Action: protocol.RollbackChanges}}
	lost := fmt.Errorf("%w: failed to get reader: EOF", client.ErrConnectionLost)
	undo := &protocol.RollbackUndo{ID: "u"}
	for name, c := range map[string]struct {
		err         error
		after       protocol.ThreadRollbackPreview
		undo        *protocol.RollbackUndo
		lostAgain   bool
		title, body string
		done        bool
	}{
		"done":              {err: lost, undo: undo, title: "Rolled back", body: "1 file went back", done: true},
		"done, lost again":  {err: lost, undo: undo, lostAgain: true, title: "Rolled back", body: "1 file went back", done: true},
		"between machines":  {err: protocol.NewRPCError(protocol.ErrCodeOutcomeUnknown, "failed to get reader", false), undo: undo, title: "Rolled back", body: "1 file went back", done: true},
		"never begun":       {err: lost, after: protocol.ThreadRollbackPreview{State: "1", Files: file}, title: "Not rolled back", body: "still as they were"},
		"edited in between": {err: lost, after: protocol.ThreadRollbackPreview{State: "2", Files: file}, title: "Check the files", body: "can't tell"},
		"it was never sent": {err: client.NotSent(lost), title: "Rollback failed", body: "before the request was sent"},
	} {
		h := &rollbackHub{previews: []protocol.ThreadRollbackPreview{{CheckpointID: "cp", State: "1", CopyLimit: 9, Files: file}, c.after}, refuse: c.err, undo: c.undo}
		st, done := rollbackState(h), 0
		st.SetConnection(ConnConnected)
		st.RollbackThread("th-1", "", func() { done++ })
		st.Connection = ConnReconnecting
		st.Modal.OnConfirm()
		first := st.Toasts[0]
		if strings.Contains(first.Body, "reader") || !strings.Contains(first.Body, "connection was lost") {
			t.Errorf("%s: it says %+v", name, first)
		}
		if first.Title == "Connection lost" {
			if len(st.Toasts) != 1 || !strings.Contains(first.Body, "can't tell yet whether the files were rolled back") || done != 0 {
				t.Errorf("%s: before the connection is back: %+v", name, st.Toasts)
			}
			if c.lostAgain {
				h.lost = lost
				st.SetConnection(ConnConnected)
				if len(st.Toasts) != 1 {
					t.Errorf("%s: lost again: %+v", name, st.Toasts)
				}
				h.lost = nil
				st.SetConnection(ConnReconnecting)
			}
			st.SetConnection(ConnConnected)
		}
		last, writes := st.Toasts[len(st.Toasts)-1], 0
		for _, m := range h.calls {
			if m == protocol.MethodThreadRollback {
				writes++
			}
		}
		if last.Title != c.title || !strings.Contains(last.Body, c.body) || (done == 1) != c.done || writes != 1 || (st.RollbackUndo("th-1") != nil) != c.done {
			t.Errorf("%s: at the end %+v, told %d times, %d rollbacks", name, last, done, writes)
		}
	}
}

// A machine that the hub still can't reach is asked again once it is back.
func TestRollbackOfAMachineThatStaysAway(t *testing.T) {
	file := []protocol.RollbackFile{{Path: "a.go", Action: protocol.RollbackChanges}}
	for _, code := range []protocol.ErrorCode{protocol.ErrCodeInternal, protocol.ErrCodeTimeout, protocol.ErrCodeUnavailable} {
		h := &rollbackHub{previews: []protocol.ThreadRollbackPreview{{CheckpointID: "cp", State: "1", CopyLimit: 9, Files: file}, {}}, undo: &protocol.RollbackUndo{ID: "u"}}
		st := rollbackState(h)
		st.Hosts = []protocol.Host{{ID: "hub", IsLocal: true}, {ID: "vm", Status: protocol.HostStatusOnline}}
		st.Threads[0].HostID = "vm"
		st.SetConnection(ConnConnected)
		st.RollbackThread("th-1", "", nil)
		h.refuse, h.away = protocol.NewRPCError(protocol.ErrCodeOutcomeUnknown, "EOF", false), protocol.NewRPCError(code, "can't be reached", true)
		st.Modal.OnConfirm()
		if len(st.Toasts) != 1 || st.Toasts[0].Title != "Connection lost" {
			t.Fatalf("%s: while it is away: %+v", code, st.Toasts)
		}
		h.away = nil
		st.retryGitReads("vm")
		if last := st.Toasts[len(st.Toasts)-1]; last.Title != "Rolled back" {
			t.Errorf("%s: once it is back: %+v", code, last)
		}
	}
}

// So does the undo of a rollback.
func TestUndoWhoseAnswerIsLost(t *testing.T) {
	for title, left := range map[string]*protocol.RollbackUndo{"Nothing was undone": {ID: "u"}, "Check the files": nil} {
		h := &rollbackHub{lost: client.ErrConnectionLost}
		st := rollbackState(h)
		st.Connection = ConnReconnecting
		st.UndoRollback("th-1", "u", nil)
		if len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, "can't tell yet whether the rollback was undone") {
			t.Fatalf("%+v", st.Toasts)
		}
		h.lost, h.undo = nil, left
		st.SetConnection(ConnConnected)
		if last := st.Toasts[len(st.Toasts)-1]; last.Title != title || (st.RollbackUndo("th-1") != nil) != (left != nil) {
			t.Errorf("want %q: %+v", title, last)
		}
	}
}
