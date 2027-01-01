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
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// offerRevert shows Revert on the changes of a file's diff that can be taken
// back in the file: uncommitted ones, whose lines are in the folder.
func (m *Manager) offerRevert(ds *diffsPaneState, st *state.AppState, cur *editor.DiffState, threadID string, f protocol.DiffFile) {
	cur.HunkActions = st != nil && ds.CanRevert(f, ds.ask.Peek().name != "")
	cur.RenderHunkActions = func(bar ui.Element, a *editor.DiffHunkActions) {
		n, gone, back := a.Index, a.Hunk.NewEnd-a.Hunk.NewStart, a.Hunk.OldEnd-a.Hunk.OldStart
		bar.Children(func() {
			theme.PopoverSurface(theme.SurfaceRow(theme.Roles.Popover), theme.Palette{}).Children(func() {
				theme.Button(fmt.Sprintf("diff-revert-%d", n), theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Revert"}).
					Label("Revert this change").
					OnClick(func() { ds.AskToRevert(st, m.runCall(nil, st), threadID, f, n, gone, back) })
			})
		})
	}
}

// CanRevert says that the changes of f can be taken back one by one. An
// AgentFile may be another one if an older hub doesn't say where the thread's
// folder is in the repository.
func (s *Changes) CanRevert(f protocol.DiffFile, byAgent bool) bool {
	return (!byAgent || s.top != "") && s.Scope == protocol.DiffScopeUncommitted && f.Patch != "" && !f.Binary && !f.Truncated
}

// AskToRevert says what would become of the file f, and reverts one of its
// changes if the user agrees. gone and back are how many lines go and come
// back.
func (s *Changes) AskToRevert(st *state.AppState, run state.RunCall, threadID string, f protocol.DiffFile, change, gone, back int) {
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
	if th, ok := st.KnownThread(threadID); ok && th != nil && th.AtWork() {
		body += "\n\nThe agent is still working and may be changing this file."
	}
	target := diffGitTargetFor(st, threadID)
	sum := sha256.Sum256([]byte(f.Patch))
	params := protocol.GitRevertParams{
		HostID: target.HostID, WorktreePath: target.WorktreePath, ThreadID: threadID,
		Path: f.Path, PatchSHA: hex.EncodeToString(sum[:]), Change: change,
	}
	hub, epoch := st.PinHub(), st.HubEpoch()
	st.Confirm("Revert this change in "+path.Base(f.Path)+"?", body, "Revert", func() { s.revertChange(st, run, hub, epoch, params) })
}

// revertChange has the hub do it, where the thread's folder is, or undo it.
// epoch is that of the hub: once the user has changed hubs, the question or
// Undo may still be on the screen, but does nothing.
func (s *Changes) revertChange(st *state.AppState, run state.RunCall, hub state.Backend, epoch uint64, p protocol.GitRevertParams) {
	name, undo := path.Base(p.Path), p.Undo != ""
	if st.HubEpoch() != epoch {
		title := "Revert failed"
		if undo {
			title = "Undo failed"
		}
		st.PushToast(state.ToastError, title, name+" is on the hub that you used before.")
		return
	}
	var res protocol.GitRevertResult
	run(time.Minute, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodGitRevert, p, &res)
	}, func(err error) {
		if st.HubEpoch() != epoch {
			s.Loaded.Set(false)
			return
		}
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
			st.PushToastAction(state.ToastSuccess, "Change reverted", body, "Undo", func() { s.revertChange(st, run, hub, epoch, back) })
		}
		s.Load(st, run, p.ThreadID)
	})
}
