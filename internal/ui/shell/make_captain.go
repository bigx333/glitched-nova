package shell

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// makeCaptainItem adds Make Captain to the menu of a thread that can become one,
// or of a Captain that the hub has no record of.
func makeCaptainItem(m *ui.Menu, st *state.AppState, threadID string) {
	if th, ok := st.FindThread(threadID); ok && st.CanMakeCaptain(*th) {
		m.Item("Make Captain").OnClick(func() { confirmMakeCaptain(st, threadID) })
	}
}

func confirmMakeCaptain(st *state.AppState, threadID string) {
	cur, ok := st.FindThread(threadID)
	if !ok {
		return
	}
	th := *cur // What the dialog shows, whatever changes meanwhile.
	title := th.Title
	if title == "" {
		title = "Untitled"
	}
	// The hub refuses if the thread is on another machine than the one named here.
	body := fmt.Sprintf("It stays on %s and can start crew on other machines. It gets full access: it runs commands and changes files without asking. You can change that later in its menu.", st.HostDisplayName(th.HostID))
	if th.CaptainID != "" {
		body += " It stops being crew of its current Captain."
	}
	st.Modal = &state.ModalState{
		Kind:         "confirm",
		Title:        fmt.Sprintf("Make %q a Captain?", title),
		Body:         body,
		ConfirmLabel: "Make Captain",
		TargetID:     threadID,
		OnConfirm:    func() { makeCaptain(st, threadID, th.HostID, title) },
	}
	st.Touch(state.DomainModal)
}

func makeCaptain(st *state.AppState, threadID, hostID, title string) {
	epoch := st.HubEpoch()
	var made protocol.Thread
	runShellBackendResultWithTimeout(st, time.Minute, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodCaptainPromoteThread, protocol.CaptainPromoteThreadParams{ThreadID: threadID, HostID: hostID}, &made)
	}, func(err error) {
		if st.HubEpoch() != epoch {
			return
		}
		if err != nil {
			st.PushToast(state.ToastError, fmt.Sprintf("%q is not a Captain on the hub", title), err.Error())
			return
		}
		st.UnrecordedCaptains = slices.DeleteFunc(slices.Clone(st.UnrecordedCaptains), func(id string) bool { return id == threadID })
		if made.ID == threadID {
			st.UpsertThread(made)
		}
		st.PushToast(state.ToastSuccess, "Captain ready", fmt.Sprintf("%q can now start crew on other machines.", title))
	})
}
