package shell

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// The menu that moves a thread names a remote hub, which calls itself local.
func TestMoveTargetNamesRemoteHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This Machine", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "h-box", Name: "build-box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
	}
	label := func() string {
		name, subtitle := st.MoveTargetLabel(st.MoveTargetHosts(protocol.Thread{HostID: "h-box"})[0])
		return name + ", " + subtitle
	}
	if got := label(); got != "This Machine, This computer" {
		t.Errorf("own hub: %q", got)
	}
	st.ActiveHub = state.HubProfileView{ID: "vps", Kind: "remote", Name: "prod-vps"}
	if got := label(); got != "prod-vps, Remote hub" {
		t.Errorf("remote hub: %q", got)
	}
}
