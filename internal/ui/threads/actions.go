package threads

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// bulk is one change of the threads ids. It shows at once; undo
// takes it back on those the hub refused, as far as it still stands.
type bulk struct {
	change func(*protocol.Thread)
	undo   func(cur *protocol.Thread, tried, was protocol.Thread)
	call   func(ctx context.Context, hub state.Backend, id string) error
	done   func(n int) // told once, of how many the hub took
	failed string      // e.g. "Not archived"
	gone   bool        // what the hub took is deleted
	// ask, if set, gets the threads the hub refused to delete because their
	// sandboxes or the work of subagents would go too. They don't count as failed.
	ask func(ids []string, sandboxes []protocol.SandboxDeletePreview, losses []protocol.WorkLoss)
}

func (tc bulk) run(st *state.AppState, ids []string) {
	hub, async := st.OnHub(st.RunAsync)
	ok, left := 0, len(ids)
	var lastErr error
	var refused []string
	var sandboxes []protocol.SandboxDeletePreview
	var losses []protocol.WorkLoss
	for _, id := range ids {
		var was, tried protocol.Thread
		if th, found := st.FindThread(id); found {
			was = *th
			was.Tags = slices.Clone(th.Tags)
		}
		if tc.change != nil {
			st.UpdateThreadCopies(id, tc.change)
		}
		if th, found := st.FindThread(id); found {
			tried = *th
			tried.Tags = slices.Clone(th.Tags)
		}
		timeout := 15 * time.Second
		if tc.gone {
			timeout = state.SandboxDeleteTimeout
		}
		async(timeout, func(ctx context.Context) error { return tc.call(ctx, hub, id) }, func(err error) {
			left--
			if err == nil {
				ok++
				if tc.gone {
					st.ForgetThread(id)
					st.Touch(state.DomainThreads)
				}
			} else if ask := protocol.SandboxDeletesToConfirm(err); tc.ask != nil && len(ask) > 0 {
				refused = append(refused, id)
				for _, p := range ask {
					if !slices.ContainsFunc(sandboxes, func(have protocol.SandboxDeletePreview) bool { return have.HostID == p.HostID }) {
						sandboxes = append(sandboxes, p)
					}
				}
			} else if work := protocol.WorkLossesToConfirm(err); tc.ask != nil && len(work) > 0 {
				refused = append(refused, id)
				losses = append(losses, work...)
			} else {
				lastErr = err
				if tc.undo != nil {
					st.UpdateThreadCopies(id, func(th *protocol.Thread) { tc.undo(th, tried, was) })
					st.Touch(state.DomainThreads)
				}
			}
			if left > 0 {
				return
			}
			if ok > 0 && tc.done != nil {
				tc.done(ok)
			}
			if lastErr != nil {
				st.PushToast(state.ToastError, fmt.Sprintf("%s: %d of %d threads", tc.failed, len(ids)-ok-len(refused), len(ids)), lastErr.Error())
			}
			if len(refused) > 0 {
				tc.ask(refused, sandboxes, losses)
			}
		})
	}
	st.Touch(state.DomainThreads)
}

func undoUnread(cur *protocol.Thread, tried, was protocol.Thread) {
	state.Back(&cur.UnreadCount, tried.UnreadCount, was.UnreadCount)
}

func undoFolder(cur *protocol.Thread, tried, was protocol.Thread) {
	state.Back(&cur.FolderID, tried.FolderID, was.FolderID)
}

// MarkRead marks threads as read.
func MarkRead(st *state.AppState, ids []string) {
	bulk{
		change: func(th *protocol.Thread) { th.UnreadCount = 0 },
		undo:   undoUnread,
		call: func(ctx context.Context, hub state.Backend, id string) error {
			return hub.MarkThreadRead(ctx, id, false)
		},
		done: func(n int) {
			st.PushToast(state.ToastInfo, "Marked read", fmt.Sprintf("Updated %d threads", n))
		},
		failed: "Not marked read",
	}.run(st, ids)
}

// MarkUnread marks threads as unread.
func MarkUnread(st *state.AppState, ids []string) {
	bulk{
		change: func(th *protocol.Thread) { th.UnreadCount = max(1, th.UnreadCount) },
		undo:   undoUnread,
		call: func(ctx context.Context, hub state.Backend, id string) error {
			return hub.MarkThreadRead(ctx, id, true)
		},
		failed: "Not marked unread",
	}.run(st, ids)
}

// Settle settles threads.
func Settle(st *state.AppState, ids []string) {
	bulk{
		change: func(th *protocol.Thread) { th.Settled = true },
		undo: func(cur *protocol.Thread, tried, was protocol.Thread) {
			state.Back(&cur.Settled, tried.Settled, was.Settled)
		},
		call:   func(ctx context.Context, hub state.Backend, id string) error { return hub.SettleThread(ctx, id, true) },
		failed: "Not settled",
	}.run(st, ids)
}

// Archive archives threads, or brings archived ones back.
func Archive(st *state.AppState, ids []string, archived bool) {
	failed, title, what := "Not archived", "Archived threads", "Archived"
	if !archived {
		failed, title, what = "Not unarchived", "Unarchived threads", "Brought back"
	}
	bulk{
		change: func(th *protocol.Thread) { th.Archived = archived },
		undo: func(cur *protocol.Thread, tried, was protocol.Thread) {
			state.Back(&cur.Archived, tried.Archived, was.Archived)
		},
		call: func(ctx context.Context, hub state.Backend, id string) error {
			return hub.ArchiveThread(ctx, id, archived)
		},
		done: func(n int) {
			st.PushToast(state.ToastInfo, title, fmt.Sprintf("%s %d threads", what, n))
		},
		failed: failed,
	}.run(st, ids)
}

// AddTag gives threads a tag.
func AddTag(st *state.AppState, ids []string, tag protocol.Tag) {
	bulk{
		change: func(th *protocol.Thread) {
			if !slices.Contains(th.Tags, tag.ID) {
				th.Tags = append(slices.Clone(th.Tags), tag.ID)
			}
		},
		undo: func(cur *protocol.Thread, _, was protocol.Thread) {
			if !slices.Contains(was.Tags, tag.ID) {
				cur.Tags = slices.DeleteFunc(slices.Clone(cur.Tags), func(id string) bool { return id == tag.ID })
			}
		},
		call: func(ctx context.Context, hub state.Backend, id string) error {
			return hub.Call(ctx, protocol.MethodTagAssign, protocol.TagThreadParams{TagID: tag.ID, ThreadID: id}, nil)
		},
		done: func(n int) {
			st.PushToast(state.ToastSuccess, "Tag added", fmt.Sprintf("Tagged %d threads with %s", n, tag.Name))
		},
		failed: "Not tagged",
	}.run(st, ids)
}

// Unfile takes threads out of their folders.
func Unfile(st *state.AppState, ids []string) {
	folderOf := make(map[string]string, len(ids))
	for _, id := range ids {
		if th, ok := st.FindThread(id); ok {
			folderOf[id] = th.FolderID
		}
	}
	bulk{
		change: func(th *protocol.Thread) { th.FolderID = "" },
		undo:   undoFolder,
		call: func(ctx context.Context, hub state.Backend, id string) error {
			var err error
			if folder := folderOf[id]; folder != "" {
				err = hub.Call(ctx, protocol.MethodFolderUnassign, protocol.FolderThreadParams{FolderID: folder, ThreadID: id}, nil)
				if err == nil {
					return nil
				}
			}
			empty := ""
			if _, uerr := hub.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: id, FolderID: &empty}); uerr != nil {
				return cmp.Or(err, uerr)
			}
			return nil
		},
		done: func(n int) {
			st.PushToast(state.ToastSuccess, "Removed from folder", fmt.Sprintf("Moved %d threads to Unfiled", n))
		},
		failed: "Not moved",
	}.run(st, ids)
}

// MoveToFolder puts threads in a folder.
func MoveToFolder(st *state.AppState, ids []string, f protocol.Folder) {
	bulk{
		change: func(th *protocol.Thread) { th.FolderID = f.ID },
		undo:   undoFolder,
		call: func(ctx context.Context, hub state.Backend, id string) error {
			return hub.Call(ctx, protocol.MethodFolderAssign, protocol.FolderThreadParams{FolderID: f.ID, ThreadID: id}, nil)
		},
		done: func(n int) {
			st.PushToast(state.ToastSuccess, "Moved to folder", fmt.Sprintf("Moved %d threads to %s", n, f.Name))
		},
		failed: "Not moved",
	}.run(st, ids)
}

// ConfirmDelete asks whether to delete threads, and deletes them. onConfirm
// runs once the user has said yes.
func ConfirmDelete(st *state.AppState, ids []string, onConfirm func()) {
	toDelete := slices.Clone(ids)
	st.Modal = &state.ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("Delete %d thread(s)?", len(toDelete)),
		Body:         "This deletes the selected threads permanently.",
		ConfirmLabel: "Delete",
		Danger:       true,
		OnConfirm: func() {
			onConfirm()
			// They go once the hub has deleted them.
			deleteThreads(st, toDelete, protocol.ThreadDeleteParams{})
		},
	}
	st.Touch(state.DomainModal)
}

// deleteThreads deletes threads, asking about the sandboxes and the work that
// would go too.
func deleteThreads(st *state.AppState, ids []string, how protocol.ThreadDeleteParams) {
	bulk{
		call: func(ctx context.Context, hub state.Backend, id string) error {
			p := how
			p.ID = id
			return hub.DeleteThread(ctx, p)
		},
		gone: true,
		done: func(n int) {
			st.PushToast(state.ToastInfo, "Deleted threads", fmt.Sprintf("Removed %d threads", n))
		},
		failed: "Not deleted",
		ask: func(refused []string, sandboxes []protocol.SandboxDeletePreview, losses []protocol.WorkLoss) {
			what := "this thread"
			if len(refused) > 1 {
				what = "these threads"
			}
			again := func(how protocol.ThreadDeleteParams) { deleteThreads(st, refused, how) }
			if len(sandboxes) == 0 {
				st.ConfirmWorkLoss(what, losses, how, again)
				return
			}
			// The hub asks about the work after this.
			st.ConfirmSandboxDeletes(what, sandboxes, func(yes protocol.ThreadDeleteParams) {
				yes.LoseWork = how.LoseWork
				again(yes)
			})
		},
	}.run(st, ids)
}
