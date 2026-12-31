package state

import (
	"context"
	"fmt"
	"strings"
	"testing"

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
}

func (h *rollbackHub) Call(_ context.Context, method string, params, result any) error {
	h.calls = append(h.calls, method)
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
