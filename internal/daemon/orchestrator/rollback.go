package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// rollbackFolder returns the folder that a rollback of the thread changes.
func (e *Engine) rollbackFolder(ctx context.Context, thread protocol.Thread) string {
	if thread.WorktreePath == "" && thread.ProjectID != "" {
		if proj, err := e.store.GetProject(ctx, thread.ProjectID); err == nil {
			return proj.RootPath
		}
	}
	return thread.WorktreePath
}

// rollbackTarget returns the checkpoint with that ID and what it restores. Its
// Dir is "" if there are no files to restore. It refuses if the thread worked in
// another checkout then: every rollback of files gets its folder here.
func (e *Engine) rollbackTarget(ctx context.Context, thread protocol.Thread, checkpointID string) (git.RollbackTarget, error) {
	t := git.RollbackTarget{ThreadID: thread.ID}
	cp, err := e.store.GetCheckpoint(ctx, checkpointID)
	if err != nil {
		return t, err
	}
	if t.Checkpoint = cp; cp.ThreadID != thread.ID {
		return t, fmt.Errorf("%w: checkpoint does not belong to thread", store.ErrInvalidInput)
	}
	if dir := e.rollbackFolder(ctx, thread); e.git != nil && e.snapshots != nil && dir != "" && cp.TreeSHA != "" {
		if !e.git.SnapshotUsable(ctx, dir, cp.StorePath, cp.TreeSHA) {
			return t, fmt.Errorf("%w: this older snapshot may have files of it, so no file was changed", git.ErrDataDir)
		}
		made, err := e.store.CheckpointFolder(ctx, cp)
		if err != nil {
			return t, err
		}
		if made != "" && !e.git.SameCheckout(ctx, made, dir) {
			msg := "These files belong to " + made + ", where this thread worked then. Move the thread back there to roll them back."
			if _, err := os.Stat(made); errors.Is(err, os.ErrNotExist) {
				msg = "These files were saved for " + made + ", which isn't there any more. Newer turns can be rolled back."
			}
			return t, protocol.NewRPCError(protocol.ErrCodePrecondition, msg, false)
		}
		t.Dir = dir
	}
	return t, nil
}

// turnStored refuses while the end of the last turn isn't stored: it is yet to make
// its checkpoint of the files. That isn't a conflict, which would say that the files
// aren't those that the user agreed to.
func (e *Engine) turnStored(threadID string) error {
	if e.endUnstored(threadID) {
		return protocol.NewRPCError(protocol.ErrCodePrecondition, "the last reply of this thread isn't saved yet", false)
	}
	return nil
}

// PreviewRollback says what RollbackThread would do, without a checkpoint for
// the latest one.
func (e *Engine) PreviewRollback(ctx context.Context, p protocol.ThreadRollbackParams) (protocol.ThreadRollbackPreview, error) {
	var none protocol.ThreadRollbackPreview
	defer e.UseFolders()()
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return none, err
	}
	if strings.TrimSpace(p.CheckpointID) == "" {
		if p.BeforeMessageID == "" {
			// Looking up an older turn by message doesn't need the latest
			// capture. Never offer that older turn as the latest one.
			status, err := e.store.EventSink().LatestCheckpointStatus(ctx, thread.ID)
			if err != nil {
				return none, err
			}
			if status == store.OutboxStatusRetired {
				return none, protocol.NewRPCError(protocol.ErrCodePrecondition, "the latest turn has no checkpoint", false)
			}
			if status == store.OutboxStatusFailed {
				return none, protocol.NewRPCError(protocol.ErrCodePrecondition, "the latest checkpoint could not be saved", false)
			}
			if status == store.OutboxStatusPending || status == store.OutboxStatusClaimed || e.turnEnding(thread.ID) || e.retryingEnd(thread.ID) {
				return none, protocol.NewRPCError(protocol.ErrCodePrecondition, "the latest checkpoint isn't saved yet", true)
			}
		}
		cps, err := e.store.ListCheckpoints(ctx, thread.ID)
		if err == nil && p.BeforeMessageID != "" {
			cps, err = e.checkpointsBefore(ctx, cps, p)
		}
		if err != nil || len(cps) == 0 {
			return none, err
		}
		p.CheckpointID = cps[len(cps)-1].ID
	}
	target, err := e.rollbackTarget(ctx, thread, p.CheckpointID)
	if err != nil {
		return none, err
	}
	preview := protocol.ThreadRollbackPreview{CheckpointID: p.CheckpointID}
	if target.Dir != "" {
		if preview, err = e.snapshots.PreviewRollback(ctx, target); err != nil {
			return none, err
		}
	}
	if p.BeforeMessageID != "" {
		preview.CheckpointAt = &target.Checkpoint.CreatedAt
	}
	preview.Running = thread.ActiveRunID != ""
	return preview, nil
}

// checkpointsBefore returns those of cps from before the turn of a message.
func (e *Engine) checkpointsBefore(ctx context.Context, cps []protocol.Checkpoint, p protocol.ThreadRollbackParams) ([]protocol.Checkpoint, error) {
	msg, err := e.store.GetMessage(ctx, p.BeforeMessageID)
	if err != nil {
		return nil, err
	}
	if msg.ThreadID != p.ThreadID {
		return nil, fmt.Errorf("%w: message does not belong to thread", store.ErrInvalidInput)
	}
	if msg.RunID == "" {
		return nil, nil
	}
	run, err := e.store.GetRun(ctx, msg.RunID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(cps, func(c protocol.Checkpoint) bool { return c.TurnIndex >= run.Ordinal }), nil
}

// RollbackThread restores a thread's folder to a captured checkpoint, and
// deletes the records of later checkpoints and turns. It returns what undoes
// that.
func (e *Engine) RollbackThread(ctx context.Context, commandID string, p protocol.ThreadRollbackParams) (*protocol.RollbackUndo, error) {
	if strings.TrimSpace(p.ThreadID) == "" || strings.TrimSpace(p.CheckpointID) == "" {
		return nil, fmt.Errorf("%w: threadId and checkpointId are required", store.ErrInvalidInput)
	}
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer unlock()
	return e.rollbackLocked(ctx, commandID, p)
}

func (e *Engine) rollbackLocked(ctx context.Context, commandID string, p protocol.ThreadRollbackParams) (*protocol.RollbackUndo, error) {
	if err := e.checkDeleting(p.ThreadID); err != nil {
		return nil, err
	}
	defer e.UseFolders()()
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return nil, err
	}
	if rec, err := e.receiptOf(ctx, commandID, p.ThreadID, "thread.rollback"); err != nil {
		return nil, err
	} else if rec != nil { // taken back before; what was written since stays
		return e.rollbackUndo(ctx, thread), nil
	}
	target, err := e.rollbackTarget(ctx, thread, p.CheckpointID)
	if err != nil {
		return nil, err
	}
	if err := e.turnStored(p.ThreadID); err != nil {
		return nil, err
	}
	if target.Dir != "" && p.State != "" { // Before a run is stopped for nothing.
		if now, err := e.snapshots.PreviewRollback(ctx, target); err != nil {
			return nil, err
		} else if now.State != p.State {
			return nil, git.ErrRollbackChanged
		}
	}

	// Preempt any in-flight silent idle compaction before handling a user message.
	e.preemptIdleCompaction(p.ThreadID)
	e.NotifyThreadChanged(p.ThreadID)
	// Not earlier: if the rollback is refused, the session goes on and may suggest.
	e.outdatePromptSuggestions(p.ThreadID)
	// Stop any active run before touching the filesystem.
	e.stopActiveSessionLocked(ctx, thread.ID, true)

	var undo *protocol.RollbackUndo
	if target.Dir != "" {
		cps, err := e.store.ListCheckpoints(ctx, thread.ID)
		if err != nil {
			return nil, err
		}
		turns, err := e.store.ListTurnDiffs(ctx, thread.ID)
		if err != nil {
			return nil, err
		}
		after := target.Checkpoint.TurnIndex
		undo, err = e.snapshots.Rollback(ctx, git.RollbackParams{
			RollbackTarget: target, State: p.State, WithoutUndo: p.WithoutUndo,
			Checkpoints: slices.DeleteFunc(cps, func(c protocol.Checkpoint) bool { return c.TurnIndex <= after }),
			TurnDiffs:   slices.DeleteFunc(turns, func(d protocol.TurnDiff) bool { return d.TurnIndex <= after }),
		})
		if err != nil {
			return nil, err
		}
	}
	if err := e.store.DeleteCheckpointsAfter(ctx, thread.ID, target.Checkpoint.TurnIndex); err != nil {
		return undo, err
	}
	e.toldOfRollback(thread, target, protocol.HintDelete, "rollback")
	return undo, e.RecordCommand(ctx, commandID, "thread.rollback", thread.ID)
}

// toldOfRollback has the apps read again what a rollback or its undo changed.
func (e *Engine) toldOfRollback(thread protocol.Thread, t git.RollbackTarget, op protocol.HintOp, cause string) {
	ctx := context.Background()
	scopes := protocol.HintScopes{ProjectID: thread.ProjectID, ThreadID: thread.ID}
	e.EmitHint(ctx, protocol.TableCheckpoints, op, t.Checkpoint.ID, scopes)
	e.EmitHint(ctx, protocol.TableTurnDiffs, op, t.Checkpoint.ID, scopes)
	e.EmitHint(ctx, protocol.TableThreads, protocol.HintUpdate, thread.ID, scopes)
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaGitChange,
		ThreadID:  thread.ID,
		Timestamp: e.nowFn(),
		GitChange: &protocol.GitChangeDelta{
			ProjectID:    thread.ProjectID,
			WorktreePath: e.rollbackFolder(ctx, thread),
			Branch:       thread.Branch,
			HeadSHA:      t.Checkpoint.BaseSHA,
			Cause:        cause,
		},
	})
}

// RollbackState returns the undo of the thread's last rollback, nil if that
// can't be undone, or not now.
func (e *Engine) RollbackState(ctx context.Context, threadID string) (*protocol.RollbackUndo, error) {
	defer e.UseFolders()()
	thread, err := e.store.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	return e.rollbackUndo(ctx, thread), nil
}

func (e *Engine) rollbackUndo(ctx context.Context, thread protocol.Thread) *protocol.RollbackUndo {
	dir := e.rollbackFolder(ctx, thread)
	if e.snapshots == nil || dir == "" || thread.ActiveRunID != "" || e.endUnstored(thread.ID) {
		return nil
	}
	return e.snapshots.RollbackUndo(ctx, thread.ID, dir)
}

func (e *Engine) checkDeleting(id string) error {
	if _, deleting := e.deleting.Load(id); deleting {
		return protocol.NewRPCError(protocol.ErrCodePrecondition, "this thread is being deleted", true)
	}
	return nil
}

// DeleteThread rules out rollbacks before checking their copies. StopThread
// and the session storing its end both need the thread lock, so keep the
// flag, not the lock, through teardown and cleanup.
func (e *Engine) DeleteThread(ctx context.Context, id string, mayGo func([]protocol.WorkLoss) error, cleanup func() error) error {
	unlock := e.threadLocks.Lock(id)
	if err := e.checkDeleting(id); err != nil {
		unlock()
		return err
	}
	e.deleting.Store(id, true)
	defer e.deleting.Delete(id)
	unlock()
	if e.snapshots != nil {
		if err := mayGo(e.snapshots.RollbackLosses(id)); err != nil {
			return err
		}
	}
	if err := e.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: id, Teardown: true}); err != nil {
		return err
	}
	if err := cleanup(); err != nil {
		return err
	}
	return e.DeleteThreadRecord(ctx, id, mayGo)
}

// DeleteThreadRecord deletes a thread with its snapshots, and with the copies of
// its rollbacks if mayGo doesn't refuse to lose what is only in them. No rollback
// can come in between, and none can start once the thread is gone.
func (e *Engine) DeleteThreadRecord(ctx context.Context, threadID string, mayGo func(copies []protocol.WorkLoss) error) error {
	defer e.threadLocks.Lock(threadID)()
	if e.snapshots != nil {
		if err := mayGo(e.snapshots.RollbackLosses(threadID)); err != nil {
			return err
		}
	}
	if err := e.store.DeleteThread(ctx, threadID); err != nil {
		return err
	}
	if e.snapshots != nil {
		_ = e.snapshots.GCThread(threadID)
	}
	return nil
}

// UndoRollback puts back what the thread's last rollback changed.
func (e *Engine) UndoRollback(ctx context.Context, commandID string, p protocol.ThreadRollbackUndoParams) error {
	unlock := e.threadLocks.Lock(p.ThreadID)
	defer unlock()
	if err := e.checkDeleting(p.ThreadID); err != nil {
		return err
	}
	if rec, err := e.receiptOf(ctx, commandID, p.ThreadID, "thread.rollbackUndo"); err != nil || rec != nil {
		return err
	}
	if err := e.turnStored(p.ThreadID); err != nil { // Stop can have ended the run already.
		return err
	}
	defer e.UseFolders()()
	thread, err := e.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return err
	}
	dir := e.rollbackFolder(ctx, thread)
	if e.snapshots == nil || dir == "" {
		return errors.New("this thread has no folder with a rollback to undo")
	}
	if thread.ActiveRunID != "" {
		return fmt.Errorf("%w while a run is going. Stop it first", git.ErrUndoChanged)
	}
	err = e.snapshots.UndoRollback(ctx, thread.ID, dir, p.UndoID, func(cps []protocol.Checkpoint, turns []protocol.TurnDiff) error {
		return e.store.RestoreCheckpoints(context.WithoutCancel(ctx), thread.ID, cps, turns)
	})
	if err != nil {
		return err
	}
	e.toldOfRollback(thread, git.RollbackTarget{}, protocol.HintInsert, "rollbackUndo")
	return e.RecordCommand(ctx, commandID, "thread.rollbackUndo", thread.ID)
}
