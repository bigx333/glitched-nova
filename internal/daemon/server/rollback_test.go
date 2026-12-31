package server_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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
