package thread

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type launchHub struct {
	state.BaseBackend
	launched chan protocol.LaunchStartParams
}

func (h *launchHub) Call(_ context.Context, method string, params, _ any) error {
	if p, ok := params.(protocol.LaunchStartParams); ok && method == protocol.MethodLaunchStart {
		h.launched <- p
	}
	return errRefused
}

// A chat that starts in plan mode tells the hub what was picked before it.
func TestAChatStartedInPlanModeNamesTheAccessBefore(t *testing.T) {
	hub := &launchHub{launched: make(chan protocol.LaunchStartParams, 1)}
	st := state.NewAppState(hub)
	st.Preferences.DefaultPermissions = protocol.PermissionAutoEdit
	cs := newComposerStateFor(st, "")
	cs.togglePlan(st, "")
	launchNewThread(st, cs, "Plan it")
	select {
	case p := <-hub.launched:
		if p.Thread.PermissionMode != protocol.PermissionPlan || p.Thread.AccessBeforePlan != protocol.PermissionAutoEdit {
			t.Errorf("it starts with %q, before %q", p.Thread.PermissionMode, p.Thread.AccessBeforePlan)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("nothing was started")
	}
}
