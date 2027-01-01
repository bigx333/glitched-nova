package state

import (
	"context"
	"time"

	"glitched-nova/internal/protocol"
)

// SandboxAction keeps desktop and mobile in sync with the daemon. Boat's stop
// can return before archiving finishes, so read back the host after the action.
type SandboxAction struct {
	Sandbox protocol.SandboxInstance
	Start   bool
	host    protocol.Host
}

// ProvisionTimeoutFor is how long a new machine may take. An InstaBox one gets Nova's
// daemon as an upload through InstaBox's API, which can take minutes.
func ProvisionTimeoutFor(id protocol.SandboxProviderID) time.Duration {
	if id == protocol.SandboxProviderInstaBox {
		return 15 * time.Minute
	}
	return SandboxProvisionTimeout
}

func (a *SandboxAction) Timeout() time.Duration {
	if !a.Start {
		switch a.Sandbox.ProviderID {
		case protocol.SandboxProviderInstaBox:
			return 30 * time.Second // The hub waits for the pause.
		case protocol.SandboxProviderDocker:
			return protocol.DockerSandboxStopTimeout
		}
		return 15 * time.Second
	}
	if a.Sandbox.ProviderID.IsCloudVM() {
		return BoatWakeTimeout
	}
	return SandboxProvisionTimeout
}

func (a *SandboxAction) Run(ctx context.Context, backend Backend) error {
	return a.RunCall(ctx, PinCall(backend))
}

func (a *SandboxAction) RunCall(ctx context.Context, call func(context.Context, string, any, any) error) error {
	sb := a.Sandbox
	p := protocol.SandboxActionParams{ProviderID: sb.ProviderID, SandboxID: sb.ID, HostID: sb.HostID}
	if a.Start {
		var updated protocol.SandboxInstance
		if err := call(ctx, protocol.MethodSandboxStart, p, &updated); err != nil {
			return err
		}
		if updated.ID != "" {
			a.Sandbox = updated
		} else {
			a.Sandbox.State = "running"
		}
	} else {
		if err := call(ctx, protocol.MethodSandboxStop, p, nil); err != nil {
			return err
		}
		a.Sandbox.State = "stopped"
	}
	if sb.ProviderID.IsCloudVM() && sb.HostID != "" {
		var h protocol.Host
		if err := call(ctx, protocol.MethodHostGet, protocol.HostGetParams{ID: sb.HostID}, &h); err == nil && h.ID == sb.HostID && h.Sandbox != nil {
			a.host = h
			if h.Sandbox.SandboxState != "" {
				a.Sandbox.State = h.Sandbox.SandboxState
			}
		}
	}
	return nil
}

func (a *SandboxAction) Apply(st *AppState) {
	st.UpsertSandbox(a.Sandbox)
	if a.host.ID != "" {
		st.UpsertHost(a.host)
	} else if h, ok := st.HostByID(a.Sandbox.HostID); a.Sandbox.HostID != "" && ok {
		host := *h
		if a.Start {
			host.Status = protocol.HostStatusOnline
		} else {
			host.Status = protocol.HostStatusStopped
		}
		if h.Sandbox != nil {
			box := *h.Sandbox // Others may read the old one.
			box.SandboxState, host.Sandbox = a.Sandbox.State, &box
		}
		st.UpsertHost(host)
	}
}
