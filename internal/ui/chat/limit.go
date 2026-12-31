package chat

import (
	"context"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	CancelAtReset   = "Cancel"
	ContinueAtReset = "Continue at reset"
)

// LimitNotice is what a thread says whose last run ended at a usage limit.
type LimitNotice struct {
	Text   string
	Button string // What Press does, or empty if there is nothing to do.
	Press  func(run state.RunCall)
	Reset  bool // The limit has reset.
}

// LimitOf returns the notice of a thread that rests after a run which ended at a usage
// limit. provider is the name of whose limit it is, and clock writes a time for the
// user. An older hub doesn't tell of such a run.
func LimitOf(st *state.AppState, threadID, provider string, now time.Time, clock func(at, now time.Time) string) (LimitNotice, bool) {
	th, ok := st.KnownThread(threadID)
	if !ok || th.LastRunLimit == nil || th.LastRunStatus != protocol.RunStatusFailed || th.AtWork() || th.Archived || !st.CanRetry(threadID) || st.PendingLaunch(threadID) != nil {
		return LimitNotice{}, false
	}
	limit := *th.LastRunLimit
	n := LimitNotice{Text: provider + ": usage limit reached", Button: Continue, Press: func(run state.RunCall) {
		goOn(st, run, threadID, limit.RunID, protocol.LimitContinuePrompt, func(th *protocol.Thread, last string) {
			if th.LastRunLimit != nil && th.LastRunLimit.RunID == last {
				th.LastRunLimit = nil
			}
		})
	}}
	if limit.ResetsAt == nil {
		return n, true
	}
	choose := func(goOn bool) func(state.RunCall) {
		return func(run state.RunCall) { chooseAtReset(st, run, threadID, limit.RunID, goOn) }
	}
	if limit.ResetsAt.After(now) {
		at := clock(*limit.ResetsAt, now)
		switch limit.Then {
		case protocol.LimitContinues:
			n.Text, n.Button, n.Press = n.Text+" · continues at "+at, CancelAtReset, choose(false)
		case protocol.LimitWaits:
			n.Text, n.Button, n.Press = n.Text+" · resets "+at, ContinueAtReset, choose(true)
		case protocol.LimitAsleep:
			n.Text, n.Button, n.Press = n.Text+" · resets "+at+", then continues once its machine is awake", CancelAtReset, choose(false) // This wakes it, as all that the user does there.
		default:
			n.Text += " · resets " + at
		}
		return n, true
	}
	n.Reset, n.Text = true, "The "+provider+" usage limit has reset."
	switch limit.Then {
	case protocol.LimitContinues:
		n.Text += " This chat continues soon."
	case protocol.LimitAsleep:
		n.Text += " This chat continues once its machine is awake."
	case protocol.LimitOtherLogin:
		n.Text += " The account may be another one now, so this chat waits for you."
	}
	return n, true
}

func chooseAtReset(st *state.AppState, run state.RunCall, threadID, runID string, goOn bool) {
	hub, run := st.OnHub(run)
	run(0, func(ctx context.Context) error {
		return hub.Call(ctx, protocol.MethodThreadAtLimitReset, protocol.ThreadAtLimitResetParams{ThreadID: threadID, RunID: runID, Continue: goOn}, nil)
	}, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "That wasn't saved", err.Error())
			return
		}
		st.UpdateThreadCopies(threadID, func(th *protocol.Thread) {
			if th.LastRunLimit == nil || th.LastRunLimit.RunID != runID {
				return
			}
			limit := *th.LastRunLimit
			limit.Then = protocol.LimitWaits
			if goOn {
				limit.Then = protocol.LimitContinues
			}
			th.LastRunLimit = &limit
		})
	})
}
