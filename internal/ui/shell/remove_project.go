package shell

import (
	"context"
	"errors"
	"fmt"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// ConfirmRemoveProject opens a confirmation dialog and, once confirmed,
// removes the project from Glitched Nova. Removal is a soft archive on the
// owning hub: files on disk, worktrees, and threads are left untouched, and
// the success toast offers an Undo that restores the project.
func ConfirmRemoveProject(st *state.AppState, projectID string) {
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
			removeProject(st, projectID, name)
		},
	}
	st.Touch(state.DomainModal)
}

func removeProject(st *state.AppState, projectID, name string) {
	removed, idx, ok := st.RemoveProject(projectID)
	hub, run := onShellHub(st)
	run(0, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodProjectDelete, protocol.IDParams{ID: projectID}, nil)
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			if ok {
				st.RestoreProjectAt(removed, idx)
			}
			st.PushToast(state.ToastError, "Failed to remove project", err.Error())
			return
		}
		st.PushToastAction(state.ToastInfo, "Project removed", name, "Undo", restoreOnThisHub(st, func() {
			restoreProject(st, projectID, removed, idx, ok)
		}))
	})
}

// onShellHub is st.OnHub for the calls of this package.
func onShellHub(st *state.AppState) (state.Backend, state.RunCall) {
	return st.OnHub(func(timeout time.Duration, work func(context.Context) error, done func(error)) {
		runShellBackendResultWithTimeout(st, timeout, work, done)
	})
}

// restoreOnThisHub is restore for a toast, which outlives a switch to another
// hub: there it only says so.
func restoreOnThisHub(st *state.AppState, restore func()) func() {
	epoch := st.HubEpoch()
	return func() {
		if st.HubEpoch() != epoch {
			st.PushToast(state.ToastWarning, "Project not restored", "It belongs to the hub you switched from.")
			return
		}
		restore()
	}
}

func restoreProject(st *state.AppState, projectID string, prev protocol.Project, idx int, havePrev bool) {
	var restored protocol.Project
	hub, run := onShellHub(st)
	run(0, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodProjectRestore, protocol.IDParams{ID: projectID}, &restored)
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			// The Undo toast is gone and archived projects aren't listed, so
			// keep a way back: a Retry that doesn't expire until the restore succeeds.
			st.PushStickyToastAction(state.ToastError, "Failed to restore project", err.Error(), "Retry", restoreOnThisHub(st, func() {
				restoreProject(st, projectID, prev, idx, havePrev)
			}))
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
