package state

import (
	"context"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

type sleepingRollbackHub struct {
	rollbackHub
	host      protocol.Host
	onConnect func()
}

func (h *sleepingRollbackHub) Call(ctx context.Context, method string, params, result any) error {
	if method == protocol.MethodThreadRollbackPreview && h.host.Status == protocol.HostStatusStopped {
		h.calls = append(h.calls, method)
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine is asleep or changing state.", true)
	}
	if method == protocol.MethodHostConnect {
		if h.onConnect != nil {
			h.onConnect()
		}
		h.host.Status = protocol.HostStatusOnline
		h.host.Sandbox.SandboxState = "running"
		*result.(*protocol.Host) = h.host
	}
	return h.rollbackHub.Call(ctx, method, params, result)
}

func TestSleepingRollbackPreview(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider protocol.SandboxProviderID
		stale    bool
	}{
		{"Docker", protocol.SandboxProviderDocker, false},
		{"Docker stopped since the last update", protocol.SandboxProviderDocker, true},
		{"Boat", protocol.SandboxProviderBoat, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &sleepingRollbackHub{host: protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped,
				Sandbox: &protocol.HostSandboxMeta{ProviderID: tc.provider, SandboxState: "stopped"}}}
			h.previews = []protocol.ThreadRollbackPreview{{CheckpointID: "cp", Files: []protocol.RollbackFile{{Path: "a.go"}}}}
			st := NewAppState(h)
			st.UpsertThread(protocol.Thread{ID: "chat", HostID: h.host.ID})
			if !tc.stale {
				st.UpsertHost(h.host)
			}
			st.RollbackThread("chat", "cp", nil)
			var want []string
			if tc.stale {
				want = append(want, protocol.MethodThreadRollbackPreview)
			}
			if tc.provider == protocol.SandboxProviderDocker {
				if !slices.Equal(h.calls, want) || st.Modal == nil || st.Modal.ConfirmLabel != "Wake" || st.RollingBack("chat") || len(st.Toasts) != 0 {
					t.Fatalf("before Wake: calls %q, modal %+v, toasts %+v", h.calls, st.Modal, st.Toasts)
				}
				if !tc.stale {
					st.Modal = nil // Cancel without waking, then ask again.
					st.RollbackThread("chat", "cp", nil)
					if len(h.calls) != 0 || st.Modal == nil || st.Modal.ConfirmLabel != "Wake" {
						t.Fatalf("after cancel: calls %q, modal %+v", h.calls, st.Modal)
					}
				}
				st.Modal.OnConfirm()
			}
			want = append(want, protocol.MethodHostConnect, protocol.MethodThreadRollbackPreview)
			if !slices.Equal(h.calls, want) || st.Modal == nil || st.Modal.ConfirmLabel != "Roll back" {
				t.Fatalf("after wake: calls %q, modal %+v", h.calls, st.Modal)
			}
		})
	}
}

func TestRollbackJoinsMachineWake(t *testing.T) {
	h := &sleepingRollbackHub{host: protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "stopped"}}}
	h.previews = []protocol.ThreadRollbackPreview{{CheckpointID: "cp", Files: []protocol.RollbackFile{{Path: "a.go"}}}}
	st := NewAppState(h)
	st.UpsertHost(h.host)
	st.UpsertThread(protocol.Thread{ID: "chat", HostID: h.host.ID})
	st.RollbackThread("chat", "cp", nil)
	if st.Modal == nil || st.Modal.ConfirmLabel != "Wake" {
		t.Fatalf("expected Wake, got %+v", st.Modal)
	}

	// Confirm the dialog while a wake requested by another view is in flight.
	h.onConnect = st.Modal.OnConfirm
	st.Modal = nil
	st.WakeMachine(h.host.ID)
	want := []string{protocol.MethodHostConnect, protocol.MethodThreadRollbackPreview}
	if !slices.Equal(h.calls, want) || st.Modal == nil || st.Modal.ConfirmLabel != "Roll back" {
		t.Fatalf("after shared wake: calls %q, modal %+v", h.calls, st.Modal)
	}
}

func TestFailedMachineWakeDropsWaitingActions(t *testing.T) {
	h := &sleepingRollbackHub{host: protocol.Host{ID: "box", Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker}}}
	st := NewAppState(h)
	st.SetBoatWaking(h.host.ID, true)
	st.wakeMachine(h.host.ID, func() { t.Error("action ran after a failed wake") })
	st.FinishMachineWake(h.host.ID, context.Canceled)
	st.WakeMachine(h.host.ID)
	if !slices.Equal(h.calls, []string{protocol.MethodHostConnect}) || st.IsBoatWaking(h.host.ID) {
		t.Fatalf("retry: calls %q, waking %v", h.calls, st.IsBoatWaking(h.host.ID))
	}
}
