package thread

import (
	"context"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
)

// orderedHub runs during while the hub is at work on a change of a thread.
type orderedHub struct {
	state.BaseBackend
	during func()
	calls  []string
}

func (b *orderedHub) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	b.during()
	b.calls = append(b.calls, "changed")
	return protocol.Thread{ID: p.ID}, nil
}

func (b *orderedHub) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	b.calls = append(b.calls, "started")
	return protocol.MessageSendResult{}, nil
}

func (b *orderedHub) Call(context.Context, string, any, any) error {
	b.calls = append(b.calls, "started")
	return nil
}

// What starts a turn waits for the user's change of the access before it.
func TestTurnsStartAfterAnAccessChange(t *testing.T) {
	for name, start := range map[string]func(st *state.AppState){
		"retry": func(st *state.AppState) { retryMessage(st, "t", "m") },
		"edit": func(st *state.AppState) {
			st.ActiveMessages["t"] = []protocol.Message{{ID: "m", ThreadID: "t", Role: protocol.RoleUser, Text: "hi"}}
			chat.EditMessage(st, threadRunCall(st), "t", "m", "new", nil)
		},
		"interrupt for a steer": func(st *state.AppState) { InterruptPendingSteer(st, "t", "m") },
		"visual":                func(st *state.AppState) { resolveVisualActions(st, nil).SendPrompt("t", "hi") },
	} {
		t.Run(name, func(t *testing.T) {
			hub := &orderedHub{}
			st := state.NewAppState(hub)
			st.UpsertThread(protocol.Thread{ID: "t", PermissionMode: protocol.PermissionFullAccess})
			st.ActiveMessages = map[string][]protocol.Message{}
			hub.during = func() { start(st) }
			plan := protocol.PermissionPlan
			st.ChangeThreadSettings(protocol.ThreadUpdateParams{ID: "t", PermissionMode: &plan}, func(func(*protocol.Thread)) {})
			if !slices.Equal(hub.calls, []string{"changed", "started"}) {
				t.Errorf("the hub was asked in the order %q", hub.calls)
			}
		})
	}
}

// A thread without an access of its own shows the default as it is now.
func TestComposerFollowsTheDefaultAccess(t *testing.T) {
	st := state.NewAppState(&orderedHub{})
	st.UpsertThread(protocol.Thread{ID: "t"})
	var shown composerDefaultsSnapshot
	for _, mode := range []protocol.PermissionMode{protocol.PermissionFullAccess, protocol.PermissionPlan} {
		st.Preferences.DefaultPermissions = mode
		if shown = computeComposerDefaults(shown, st, "t"); shown.PermissionMode != mode {
			t.Errorf("default %q: it shows %q", mode, shown.PermissionMode)
		}
	}
}
