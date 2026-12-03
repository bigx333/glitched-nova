package shell

import (
	"context"
	"errors"
	"fmt"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// ConfirmRemoveProject opens a confirmation dialog and, once confirmed,
// removes the project from Glitched Nova. Removal is a soft archive on the
// owning hub: files on disk, worktrees, and threads are left untouched, and
// the success toast offers an Undo that restores the project.
// onFailed, when set, runs if the hub rejects the removal (after the project
// is back in the list), so callers can restore UI state such as a selection.
func ConfirmRemoveProject(st *state.AppState, projectID string, onFailed func()) {
	if st == nil || projectID == "" {
		return
	}
	name := sidebarProjectName(st, projectID)
	if name == "" {
		name = projectID
	}
	threadCount := 0
	for _, th := range st.Threads {
		if th.ProjectID == projectID && !th.Archived {
			threadCount++
		}
	}
	body := "The project will be removed from Glitched Nova. Files on disk and git worktrees are not touched."
	if threadCount > 0 {
		body += fmt.Sprintf(" Its %d thread(s) stay available under Scratch.", threadCount)
	}
	st.Modal = &state.ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("Remove project %q?", name),
		Body:         body,
		ConfirmLabel: "Remove",
		Danger:       true,
		TargetID:     projectID,
		OnConfirm: func() {
			removeProject(st, projectID, name, onFailed)
		},
	}
}

func removeProject(st *state.AppState, projectID, name string, onFailed func()) {
	removed, idx, ok := st.RemoveProject(projectID)
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectDelete, protocol.IDParams{ID: projectID}, nil)
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			if ok {
				st.RestoreProjectAt(removed, idx)
			}
			if onFailed != nil {
				onFailed()
			}
			st.PushToast(state.ToastError, "Failed to remove project", err.Error())
			return
		}
		st.PushToastAction(state.ToastInfo, "Project removed", name, "Undo", func() {
			restoreProject(st, projectID, removed, idx, ok)
		})
	})
}

func restoreProject(st *state.AppState, projectID string, prev protocol.Project, idx int, havePrev bool) {
	var restored protocol.Project
	runShellBackendResult(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectRestore, protocol.IDParams{ID: projectID}, &restored)
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			// The Undo toast is gone and archived projects aren't listed, so
			// keep a way back: a Retry that doesn't expire until the restore succeeds.
			st.PushStickyToastAction(state.ToastError, "Failed to restore project", err.Error(), "Retry", func() {
				restoreProject(st, projectID, prev, idx, havePrev)
			})
			return
		}
		if restored.ID == "" {
			if !havePrev {
				return
			}
			restored = prev
		}
		if restored.HostID == "" {
			restored.HostID = prev.HostID
		}
		st.RestoreProjectAt(restored, idx)
		st.PushToast(state.ToastSuccess, "Project restored", restored.Name)
	})
}
