package chat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// editHub answers what sending an edited message asks for.
type editHub struct {
	state.BaseBackend
	calls             []string
	preview           protocol.ThreadRollbackPreview
	noPreview, noEdit error
	during            func() // while it takes the edit
}

func (h *editHub) Call(_ context.Context, method string, params, result any) error {
	h.calls = append(h.calls, method)
	switch method {
	case protocol.MethodThreadRollbackPreview:
		if p := params.(protocol.ThreadRollbackParams); p.BeforeMessageID != "m" {
			return errors.New("which message?")
		}
		*result.(*protocol.ThreadRollbackPreview) = h.preview
		return h.noPreview
	case protocol.MethodMessageEdit:
		if h.during != nil {
			h.during()
		}
		return h.noEdit
	}
	return nil
}

func now(_ time.Duration, work func(context.Context) error, done func(error)) {
	done(work(context.Background()))
}

func editing(h *editHub) *state.AppState {
	st := state.NewAppState(h)
	st.ActiveHub.ID = "a"
	m := protocol.Message{ID: "m", ThreadID: tid, Role: protocol.RoleUser, Text: "A"}
	st.ActiveMessages[tid] = []protocol.Message{m}
	st.SetDraft("", tid, state.ComposerDraft{Text: "my own"})
	st.EditSent(tid, m)
	return st
}

func box(st *state.AppState) string { return st.Draft(st.DraftChat(tid)).Text }

func write(st *state.AppState, text string) {
	st.SetDraft("", st.DraftChat(tid), state.ComposerDraft{Text: text})
}

const (
	asked      = protocol.MethodThreadRollbackPreview
	rolledBack = protocol.MethodThreadRollback
	edited     = protocol.MethodMessageEdit
)

// The files go back only if the user says so, and before the agent gets the text.
func TestSendingAnEditAsksAboutTheFiles(t *testing.T) {
	at := time.Now()
	files := protocol.ThreadRollbackPreview{CheckpointID: "cp", CheckpointAt: &at, State: "1", CopyLimit: 9,
		Files: []protocol.RollbackFile{{Path: "a.go", Action: protocol.RollbackChanges}}}
	none, old := files, files
	none.Files, old.CheckpointAt = nil, nil
	for name, c := range map[string]struct {
		hub  editHub
		do   func(m *state.ModalState) // nil if nothing is asked
		want []string
	}{
		"restore":           {editHub{preview: files}, func(m *state.ModalState) { m.OnConfirm() }, []string{asked, rolledBack, edited}},
		"keep":              {editHub{preview: files}, func(m *state.ModalState) { m.OnAlt() }, []string{asked, edited}},
		"cancel":            {editHub{preview: files}, func(*state.ModalState) {}, []string{asked}},
		"nothing changed":   {editHub{preview: none}, nil, []string{asked, edited}},
		"no checkpoint":     {editHub{}, nil, []string{asked, edited}},
		"older Nova":        {editHub{preview: old}, nil, []string{asked, edited}},
		"much older Nova":   {editHub{noPreview: protocol.NewRPCError(protocol.ErrCodeNotFound, "unknown RPC method: "+asked, false)}, nil, []string{asked, edited}},
		"can't tell":        {editHub{noPreview: errors.New("disk")}, func(m *state.ModalState) { m.OnConfirm() }, []string{asked, edited}},
		"can't tell, no":    {editHub{noPreview: errors.New("disk")}, func(*state.ModalState) {}, []string{asked}},
		"refused, restored": {editHub{preview: files, noEdit: errors.New("no")}, func(m *state.ModalState) { m.OnConfirm() }, []string{asked, rolledBack, edited}},
	} {
		h := &c.hub
		st := editing(h)
		write(st, "B")
		SendEdit(st, now, tid, "B", "B")
		if (st.Modal != nil) != (c.do != nil) {
			t.Errorf("%s: it asks %+v", name, st.Modal)
			continue
		}
		if c.do != nil {
			if st.SavingEdit(tid) {
				t.Errorf("%s: the edit is held up by the question", name)
			}
			c.do(st.Modal)
		}
		calls := slices.DeleteFunc(h.calls, func(m string) bool { return m == protocol.MethodThreadRollbackState })
		if !slices.Equal(calls, c.want) {
			t.Errorf("%s: the hub was asked %q, want %q", name, calls, c.want)
		}
		sent := slices.Contains(c.want, edited) && h.noEdit == nil
		if text, shown := box(st), st.ActiveMessages[tid][0].Text; sent && (text != "my own" || shown != "B" || st.EditedMessage(tid) != "") || !sent && (text != "B" || shown != "A" || st.EditedMessage(tid) != "m") {
			t.Errorf("%s: the message box has %q, the message is %q", name, text, shown)
		}
		if st.SavingEdit(tid) {
			t.Errorf("%s: it is still being sent", name)
		}
	}
}

// Undo of the files doesn't send the message once more.
func TestUndoAfterAnEditOnlyTouchesTheFiles(t *testing.T) {
	at := time.Now()
	h := &editHub{preview: protocol.ThreadRollbackPreview{CheckpointID: "cp", CheckpointAt: &at, CopyLimit: 9, Files: []protocol.RollbackFile{{Path: "a.go"}}}}
	st := state.NewAppState(undoHub{h})
	m := protocol.Message{ID: "m", ThreadID: tid, Role: protocol.RoleUser, Text: "A"}
	st.ActiveMessages[tid] = []protocol.Message{m}
	st.EditSent(tid, m)
	SendEdit(st, now, tid, "A", "A")
	st.Modal.OnConfirm()
	i := slices.IndexFunc(st.Toasts, func(t state.Toast) bool { return t.ActionLabel == "Undo" })
	if i < 0 {
		t.Fatalf("no undo in %+v", st.Toasts)
	}
	st.Toasts[i].OnAction()
	n := 0
	for _, c := range h.calls {
		if c == edited {
			n++
		}
	}
	if n != 1 || !slices.Contains(h.calls, protocol.MethodThreadRollbackUndo) {
		t.Errorf("the hub was asked %q", h.calls)
	}
}

type undoHub struct{ *editHub }

func (h undoHub) Call(ctx context.Context, method string, params, result any) error {
	if out, ok := result.(*protocol.ThreadRollbackResult); ok {
		out.Undo = &protocol.RollbackUndo{ID: "u"}
	}
	return h.editHub.Call(ctx, method, params, result)
}

// One save is under way at a time. What the user types meanwhile is kept, and what
// the hub refuses stays in the message box.
func TestTypingWhileAnEditIsSent(t *testing.T) {
	for name, c := range map[string]struct {
		typed string
		no    error
		want  string
	}{
		"taken": {"B", nil, "my own"}, "refused": {"B", errors.New("no"), "B"},
		"typed on, taken": {"C", nil, "my own\n\nC"}, "typed on, refused": {"C", errors.New("no"), "C"},
	} {
		h := &editHub{noEdit: c.no}
		st := editing(h)
		h.during = func() {
			if !st.SavingEdit(tid) {
				t.Errorf("%s: another save is offered", name)
			}
			SendEdit(st, now, tid, "B", "B")
			st.CancelEdit(tid)
			write(st, c.typed)
		}
		write(st, "B")
		SendEdit(st, now, tid, "B", "B")
		if got := box(st); got != c.want || !slices.Equal(h.calls, []string{asked, edited}) {
			t.Errorf("%s: the message box has %q, want %q; the hub was asked %q", name, got, c.want, h.calls)
		}
	}
}

// Cancel brings the thread's own draft back. One message is edited at a time.
func TestCancellingAnEdit(t *testing.T) {
	h := &editHub{}
	st := editing(h)
	if got := st.EditingTitle(tid); box(st) != "A" || !strings.HasPrefix(got, "Editing a sent message") {
		t.Fatalf("the message box has %q under %q", box(st), got)
	}
	write(st, "B")
	st.EditSent(tid, protocol.Message{ID: "m", Text: "A"})
	st.EditSent(tid, protocol.Message{ID: "n", Text: "N"})
	if box(st) != "B" || len(st.Toasts) != 1 {
		t.Fatalf("the message box has %q, toasts %+v", box(st), st.Toasts)
	}
	st.CancelEdit(tid)
	if box(st) != "my own" || len(h.calls) != 0 {
		t.Fatalf("the message box has %q, the hub was asked %q", box(st), h.calls)
	}
	st.EditSent(tid, protocol.Message{ID: "m", Text: "A"})
	if box(st) != "A" {
		t.Errorf("after Cancel, Edit begins with %q", box(st))
	}
}

// After a restart, the message may be further up than what is loaded.
func TestSendingAnEditOfAMessageThatIsNotLoaded(t *testing.T) {
	h := &editHub{}
	st := editing(h)
	st.ActiveMessages[tid] = nil
	SendEdit(st, now, tid, "A", "A")
	if !slices.Equal(h.calls, []string{asked, edited}) || st.EditedMessage(tid) != "" {
		t.Errorf("the hub was asked %q, still edits %q", h.calls, st.EditedMessage(tid))
	}
}

// An edit stays with its hub, also if the answer to its save never comes, and
// ends with its thread.
func TestDraftsEndWithTheirHubOrThread(t *testing.T) {
	h := &editHub{}
	st := editing(h)
	write(st, "B")
	SendEdit(st, func(_ time.Duration, work func(context.Context) error, _ func(error)) { _ = work(t.Context()) }, tid, "B", "B")
	st.ApplyHubProfiles([]state.HubProfileView{{ID: "a"}, {ID: "b"}}, "b")
	if got := st.EditedMessage(tid); got != "" || box(st) != "" {
		t.Errorf("another hub edits %q with %q", got, box(st))
	}
	st.ApplyHubProfiles([]state.HubProfileView{{ID: "a"}, {ID: "b"}}, "a")
	if box(st) != "B" || st.SavingEdit(tid) {
		t.Errorf("back on the hub, the message box has %q, sending %v", box(st), st.SavingEdit(tid))
	}
	st.RemoveThread(tid)
	if st.EditedMessage(tid) != "" || box(st) != "" {
		t.Errorf("the edit outlives its thread with %q", box(st))
	}
}
