package server_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The user sees what a rollback takes, gets it back, and an agent can do neither.
func TestThreadRollbackAndUndo(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	e := newAgentAccessEnv(t)
	th := e.thread(t, protocol.PermissionFullAccess)
	file := filepath.Join(e.repo, "note.txt")
	write := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string { raw, _ := os.ReadFile(file); return string(raw) }
	checkpoints := func() []protocol.Checkpoint {
		res, err := e.user.GitCheckpoints(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		return res.Checkpoints
	}
	turns := func() (out protocol.GitTurnsResult) {
		if err := e.user.Call(ctx, protocol.MethodGitTurns, protocol.IDParams{ID: th.ID}, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for i, text := range []string{"first turn\n", "second turn\n"} {
		write(text)
		if err := e.user.Call(ctx, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}, nil); err != nil {
			t.Fatal(err)
		}
		for len(checkpoints()) != i+1 || len(turns().Turns) != i+1 {
			if time.Sleep(20 * time.Millisecond); ctx.Err() != nil {
				t.Fatalf("turn %d left no checkpoint", i+1)
			}
		}
	}
	cps, diffs := checkpoints(), turns()
	write("mine\n")

	ask := protocol.ThreadRollbackParams{ThreadID: th.ID, CheckpointID: cps[0].ID}
	var p protocol.ThreadRollbackPreview
	agent := newAgentClient(t, e.srv, th.ID)
	wantForbidden(t, "an agent looks", agent.Call(ctx, protocol.MethodThreadRollbackPreview, ask, &p))
	wantForbidden(t, "an agent undoes", agent.Call(ctx, protocol.MethodThreadRollbackUndo, protocol.ThreadRollbackUndoParams{ThreadID: th.ID, UndoID: "x"}, nil))
	if err := e.user.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: th.ID}, &p); err != nil || p.CheckpointID != cps[1].ID {
		t.Fatalf("the latest is %q: %v", p.CheckpointID, err)
	}
	var said protocol.MessageListResult
	if err := e.user.Call(ctx, protocol.MethodMessageList, protocol.MessageListParams{ThreadID: th.ID}, &said); err != nil {
		t.Fatal(err)
	}
	before := []string{"", cps[0].ID} // The first turn has nothing before it.
	for _, m := range said.Messages {
		if m.Role != protocol.RoleUser {
			continue
		}
		var p protocol.ThreadRollbackPreview
		if err := e.user.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: th.ID, BeforeMessageID: m.ID}, &p); err != nil || p.CheckpointID != before[0] || (p.CheckpointAt != nil) != (before[0] != "") {
			t.Fatalf("before %s is %+v, want %q: %v", m.ID, p, before[0], err)
		}
		before = before[1:]
	}
	if len(before) != 0 {
		t.Fatalf("%d messages are missing in %+v", len(before), said.Messages)
	}
	if err := e.user.Call(ctx, protocol.MethodThreadRollbackPreview, ask, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0] != (protocol.RollbackFile{Path: "note.txt", Action: protocol.RollbackChanges, Uncommitted: true}) {
		t.Fatalf("the preview has %+v", p.Files)
	}

	var rpcErr *protocol.RPCError
	for _, method := range []string{protocol.MethodThreadRollbackUnasked, protocol.MethodThreadRollback} {
		if err := e.user.Call(ctx, method, ask, nil); err == nil || read() != "mine\n" {
			t.Fatalf("%s without a preview: %v, %q", method, err, read())
		}
	}
	ask.State = "of other files"
	if _, err := e.user.ThreadRollback(ctx, ask); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeConflict || read() != "mine\n" {
		t.Fatalf("a rollback that the user didn't see: %v", err)
	}
	ask.State = p.State
	res, err := e.user.ThreadRollback(ctx, ask)
	if err != nil || res.Undo == nil || read() != "first turn\n" || len(checkpoints()) != 1 || len(turns().Turns) != 1 {
		t.Fatalf("%+v, %v, %q", res, err, read())
	}
	var state protocol.ThreadRollbackStateResult
	if err := e.user.Call(ctx, protocol.MethodThreadRollbackState, protocol.IDParams{ID: th.ID}, &state); err != nil || state.Undo == nil || state.Undo.ID != res.Undo.ID {
		t.Fatalf("offered is %+v: %v", state.Undo, err)
	}
	if err := e.user.Call(ctx, protocol.MethodThreadRollbackUndo, protocol.ThreadRollbackUndoParams{ThreadID: th.ID, UndoID: res.Undo.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if read() != "mine\n" || !reflect.DeepEqual(checkpoints(), cps) || !reflect.DeepEqual(turns(), diffs) {
		t.Errorf("after the undo: %q, %+v, %+v", read(), checkpoints(), turns())
	}
}

// Edits that are only in the copy of a rollback don't go with a thread unasked:
// neither with its own deletion nor with that of the thread above it.
func TestDeletingAThreadAsksForWhatARollbackTook(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	e := newAgentAccessEnv(t)
	file := filepath.Join(e.repo, "note.txt")
	if err := os.WriteFile(file, []byte("before the turn\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	parent := e.thread(t, protocol.PermissionFullAccess)
	d, err := e.user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Task", Prompt: "go"})
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: d.Thread.ID, Placement: protocol.SubagentPlacementShared})
	if err != nil {
		t.Fatal(err)
	}
	copies := func(id string) []string {
		dataDir := filepath.Dir(e.srv.Store().Journal().Dir())
		found, _ := filepath.Glob(filepath.Join(dataDir, "snapshots", id, "*", "files", "note.txt"))
		return found
	}
	rollBack := func(id, text string) {
		t.Helper()
		var p protocol.ThreadRollbackPreview
		for p.CheckpointID == "" || p.Running {
			p = protocol.ThreadRollbackPreview{} // Running is omitted when false.
			if err := e.user.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: id}, &p); err != nil {
				var rpc *protocol.RPCError
				if !errors.As(err, &rpc) || rpc.Code != protocol.ErrCodePrecondition || !rpc.Retryable {
					t.Fatal(err)
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := e.user.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: id}, &p); err != nil {
			t.Fatal(err)
		}
		if _, err := e.user.ThreadRollback(ctx, protocol.ThreadRollbackParams{ThreadID: id, CheckpointID: p.CheckpointID, State: p.State}); err != nil {
			t.Fatal(err)
		}
		if len(copies(id)) != 1 {
			t.Fatalf("kept %q", copies(id))
		}
	}
	wait := func(id string, n int) {
		t.Helper()
		for {
			if res, err := e.user.GitCheckpoints(ctx, id); err != nil {
				t.Fatal(err)
			} else if len(res.Checkpoints) == n {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// The subagent's result starts a turn of the parent. Without waiting for it,
	// that turn can start in the middle of the rollback, or while rollBack looks.
	wait(child.Thread.ID, 1)
	wait(parent.ID, 1)
	if err := e.user.Call(ctx, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: parent.ID, Text: "go"}, nil); err != nil {
		t.Fatal(err)
	}
	wait(parent.ID, 2)
	rollBack(parent.ID, "by the user\n")
	rollBack(child.Thread.ID, "in the subagent\n")

	var goes protocol.ThreadDeletePreviewResult
	if err := e.user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{parent.ID}}, &goes); err != nil || len(goes.Losses) != 2 {
		t.Fatalf("the question has %+v, %v", goes, err)
	}
	for _, l := range goes.Losses {
		if l.RolledBack == nil || !reflect.DeepEqual(l.Changed, []string{"note.txt"}) {
			t.Errorf("a loss is %+v", l)
		}
	}
	for _, agreed := range [][]string{nil, {goes.Losses[0].ID}, {"of another rollback"}} {
		_, err := e.user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: agreed})
		if len(protocol.WorkLossesToConfirm(err)) != 2 || len(copies(parent.ID)) != 1 || len(copies(child.Thread.ID)) != 1 {
			t.Fatalf("deletes with %q: %v", agreed, err)
		}
	}
	wantForbidden(t, "an agent deletes", newAgentClient(t, e.srv, child.Thread.ID).Call(ctx, protocol.MethodThreadDelete, protocol.ThreadDeleteParams{ID: parent.ID}, nil))
	// While deletion stops the child, the parent's thread lock is free. A
	// second window must still be unable to change the copies we agreed to.
	other := newConnectedClient(t, e.srv, e.srv.Tokens().Full, protocol.ScopeFull)
	undo, err := e.srv.Engine().RollbackState(ctx, parent.ID)
	if err != nil || undo == nil {
		t.Fatalf("nothing to undo after refused deletion: %v", err)
	}
	var preview protocol.ThreadRollbackPreview
	if err := other.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: parent.ID}, &preview); err != nil {
		t.Fatal(err)
	}
	var below protocol.ThreadRollbackPreview
	if err := other.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: child.Thread.ID}, &below); err != nil {
		t.Fatal(err)
	}
	var tried, triedBelow atomic.Bool
	e.srv.Engine().AddOnThreadStop(func(id string) string {
		if id == parent.ID && !triedBelow.Swap(true) { // The subagent's turn to go comes later.
			_, err := other.ThreadRollback(ctx, below.Agreed(child.Thread.ID))
			wantRefusal(t, "rollback in the subagent", err, protocol.ErrCodePrecondition, "being deleted")
		}
		if id == child.Thread.ID && !tried.Swap(true) {
			err := other.Call(ctx, protocol.MethodThreadRollbackUndo, protocol.ThreadRollbackUndoParams{ThreadID: parent.ID, UndoID: undo.ID}, nil)
			wantRefusal(t, "undo during deletion", err, protocol.ErrCodePrecondition, "being deleted")
			_, err = other.ThreadRollback(ctx, preview.Agreed(parent.ID))
			wantRefusal(t, "rollback during deletion", err, protocol.ErrCodePrecondition, "being deleted")
		}
		return ""
	})
	if _, err := e.user.ThreadDeleteWith(ctx, protocol.ThreadDeleteParams{ID: parent.ID, Agreed: []string{goes.Losses[0].ID, goes.Losses[1].ID}}); err != nil {
		t.Fatal(err)
	}
	if !tried.Load() || !triedBelow.Load() {
		t.Fatal("deletion never stopped the child, or the parent")
	}
	if len(copies(parent.ID))+len(copies(child.Thread.ID)) != 0 {
		t.Error("the copies are left")
	}
}

// A rollback that ends between the question and the deletion is asked about too.
func TestDeletionAsksAgainForALateRollbackBeforeCleanup(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	th := e.thread(t, protocol.PermissionFullAccess)
	child, err := e.user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: th.ID, Prompt: "keep me"})
	if err != nil {
		t.Fatal(err)
	}
	vault := e.srv.Engine().Vault()
	if err := vault.Put(th.ID, map[string]string{"EXAMPLE": "saved"}); err != nil {
		t.Fatal(err)
	}
	var goes protocol.ThreadDeletePreviewResult
	if err := e.user.Call(ctx, protocol.MethodThreadDeletePreview, protocol.ThreadDeletePreviewParams{IDs: []string{th.ID}}, &goes); err != nil || len(goes.Losses) != 0 {
		t.Fatalf("initial preview: %+v, %v", goes, err)
	}
	late := filepath.Join(e.srv.Store().DataDir(), "snapshots", th.ID, "undo_late")
	if err := os.MkdirAll(late, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = e.user.ThreadDelete(ctx, th.ID)
	if asked := protocol.WorkLossesToConfirm(err); len(asked) != 1 || asked[0].Unchecked == "" {
		t.Fatalf("asked for %+v: %v", asked, err)
	}
	for _, id := range []string{th.ID, child.Thread.ID} {
		if _, err := e.srv.Store().GetThread(ctx, id); err != nil {
			t.Errorf("thread %s is gone: %v", id, err)
		}
	}
	if vault.Values(th.ID)["EXAMPLE"] != "saved" {
		t.Error("the thread lost its secret")
	}
	if _, err := os.Stat(late); err != nil {
		t.Errorf("the copy is gone: %v", err)
	}
}

// An edit that takes files back does both or nothing, and once.
func TestEditingAMessageTakesFilesBack(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	e := newAgentAccessEnv(t)
	th := e.thread(t, protocol.PermissionFullAccess)
	file := filepath.Join(e.repo, "note.txt")
	write := func(text string) {
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string { raw, _ := os.ReadFile(file); return string(raw) }
	wait := func(n int) {
		t.Helper()
		for {
			if res, err := e.user.GitCheckpoints(ctx, th.ID); err != nil {
				t.Fatal(err)
			} else if len(res.Checkpoints) == n {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	var last protocol.MessageSendResult
	for i, text := range []string{"first turn\n", "second turn\n"} {
		write(text)
		if err := e.user.Call(ctx, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}, &last); err != nil {
			t.Fatal(err)
		}
		wait(i + 1)
	}
	var p protocol.ThreadRollbackPreview
	if err := e.user.Call(ctx, protocol.MethodThreadRollbackPreview, protocol.ThreadRollbackParams{ThreadID: th.ID, BeforeMessageID: last.Message.ID}, &p); err != nil || len(p.Files) != 1 {
		t.Fatalf("%+v: %v", p, err)
	}
	back := p.Agreed(th.ID)
	edit := protocol.MessageEditParams{CommandID: "edit-1", ThreadID: th.ID, MessageID: last.Message.ID, Text: "go on", Rollback: &back}
	messages := func() (n int) {
		var said protocol.MessageListResult
		if err := e.user.Call(ctx, protocol.MethodMessageList, protocol.MessageListParams{ThreadID: th.ID}, &said); err != nil {
			t.Fatal(err)
		}
		for _, m := range said.Messages {
			if m.Text == "go on" {
				n = m.VersionCount
			}
		}
		return n
	}
	wantForbidden(t, "an agent edits", newAgentClient(t, e.srv, th.ID).Call(ctx, protocol.MethodMessageEdit, edit, nil))

	write("mine\n")
	var rpcErr *protocol.RPCError
	if err := e.user.Call(ctx, protocol.MethodMessageEdit, edit, nil); !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeConflict || read() != "mine\n" || messages() != 0 {
		t.Fatalf("with other files: %v, %q, %d versions", err, read(), messages())
	}
	write("second turn\n")
	if err := e.user.Call(ctx, protocol.MethodMessageEdit, edit, nil); err != nil || read() != "first turn\n" || messages() != 2 {
		t.Fatalf("the edit: %v, %q, %d versions", err, read(), messages())
	}
	wait(2)
	write("third turn\n")
	if err := e.user.Call(ctx, protocol.MethodMessageEdit, edit, nil); err != nil || read() != "third turn\n" || messages() != 2 {
		t.Fatalf("its repeat: %v, %q, %d versions", err, read(), messages())
	}
}
