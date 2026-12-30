package panes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/changes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// offerRevert shows Revert on the changes of a file's diff that can be taken
// back in the file: uncommitted ones, whose lines are in the folder.
func (m *Manager) offerRevert(ds *diffsPaneState, st *state.AppState, cur *editor.DiffState, threadID string, f protocol.DiffFile) {
	cur.HunkActions = st != nil && ds.Scope == protocol.DiffScopeUncommitted && f.Patch != "" && !f.Binary && !f.Truncated
	cur.RenderHunkActions = func(bar ui.Element, a *editor.DiffHunkActions) {
		theme.PopoverSurface(bar, theme.Current())
		n, gone, back := a.Index, a.Hunk.NewEnd-a.Hunk.NewStart, a.Hunk.OldEnd-a.Hunk.OldStart
		bar.Children(func() {
			theme.Button(fmt.Sprintf("diff-revert-%d", n), theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Revert"}).
				Label("Revert this change").
				OnClick(func() { m.askToRevert(ds, st, threadID, f, n, gone, back) })
		})
	}
}

// askToRevert says what would become of the file, and does it if the user agrees.
func (m *Manager) askToRevert(ds *diffsPaneState, st *state.AppState, threadID string, f protocol.DiffFile, change, gone, back int) {
	lines := func(n int, one, more string) string {
		if n == 1 {
			return "1 line " + one
		}
		return fmt.Sprintf("%d lines %s", n, more)
	}
	var body string
	switch f.Status {
	case "added":
		body = f.Path + " is new. The file is deleted."
	case "deleted":
		body = f.Path + " comes back."
	default:
		var does []string
		if gone > 0 {
			does = append(does, lines(gone, "goes", "go"))
		}
		if back > 0 {
			does = append(does, lines(back, "comes back", "come back"))
		}
		body = "In " + f.Path + ", " + strings.Join(does, " and ") + ". The rest of the file stays as it is."
	}
	if th, ok := st.FindThread(threadID); ok && th != nil && th.AtWork() {
		body += "\n\nThe agent is still working and may be changing this file."
	}
	target := changes.TargetOf(st, threadID)
	sum := sha256.Sum256([]byte(f.Patch))
	params := protocol.GitRevertParams{
		HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: threadID,
		Path: f.Path, PatchSHA: hex.EncodeToString(sum[:]), Change: change,
	}
	backend := st.Backend
	st.Confirm("Revert this change in "+path.Base(f.Path)+"?", body, "Revert", func() { m.revertChange(ds, st, backend, params) })
}

// revertChange has the hub do it, where the thread's folder is, or undo it.
func (m *Manager) revertChange(ds *diffsPaneState, st *state.AppState, backend state.Backend, p protocol.GitRevertParams) {
	name, undo := path.Base(p.Path), p.Undo != ""
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		var res protocol.GitRevertResult
		err := backend.Call(ctx, protocol.MethodGitRevert, p, &res)
		m.postUICtx(nil, st, func() {
			var rpc *protocol.RPCError
			why := ""
			if errors.As(err, &rpc) {
				why = rpc.Message
			} else if err != nil {
				why = err.Error()
			}
			switch {
			case rpc != nil && rpc.Code == protocol.ErrCodeConflict:
				st.PushToast(state.ToastError, "File has changed", name+" isn't as the diff showed it any more. Nothing was changed.")
			case err != nil && undo:
				st.PushToast(state.ToastError, "Undo failed", why)
			case err != nil:
				st.PushToast(state.ToastError, "Revert failed", why)
			case undo:
				st.PushToast(state.ToastSuccess, "Change is back", name)
			default:
				body := name
				if res.StillStaged {
					body += " is reverted, but git still has the change staged."
				}
				back := protocol.GitRevertParams{HostID: p.HostID, WorktreePath: p.WorktreePath, ThreadID: p.ThreadID, Path: p.Path, Undo: res.Undo}
				st.PushToastAction(state.ToastSuccess, "Change reverted", body, "Undo", func() { m.revertChange(ds, st, backend, back) })
			}
			ds.Load(st, m.runCall(nil, st), p.ThreadID)
		})
	}()
}
