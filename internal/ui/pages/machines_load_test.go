package pages

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// machineBackend lists its sandboxes. During each list of sandboxes, it
// does what else happens at that moment.
type machineBackend struct {
	state.BaseBackend
	sandboxes []protocol.SandboxInstance
	meanwhile func()
}

func (b *machineBackend) Call(_ context.Context, method string, _, result any) error {
	switch method {
	case protocol.MethodHostList:
		*result.(*protocol.HostListResult) = protocol.HostListResult{Hosts: []protocol.Host{{ID: "local"}}}
	case protocol.MethodSandboxList:
		*result.(*protocol.SandboxListResult) = protocol.SandboxListResult{Sandboxes: b.sandboxes}
		b.meanwhile()
	default:
		return state.ErrBackendUnavailable
	}
	return nil
}

func TestMachinesPageShowsNoDeletedSandboxes(t *testing.T) {
	sb := protocol.SandboxInstance{ID: "sb"}
	for name, load := range map[string]func(*state.AppState){
		"open":    func(st *state.AppState) { ss := newSettingsPageState(); fetchMachinesAndSandboxes(st, &ss, false) },
		"refresh": func(st *state.AppState) { ss := newSettingsPageState(); fetchMachinesAndSandboxes(st, &ss, true) },
	} {
		be := &machineBackend{meanwhile: func() {}}
		st := state.NewAppState(be)
		st.Sandboxes = []protocol.SandboxInstance{sb}
		load(st)
		if len(st.Hosts) != 1 || len(st.Sandboxes) != 0 {
			t.Errorf("%s: an empty list left %+v", name, st.Sandboxes)
		}

		be.sandboxes = []protocol.SandboxInstance{sb}
		load(st)
		if len(st.Sandboxes) != 1 {
			t.Errorf("%s: the sandbox doesn't show", name)
		}
		be.meanwhile = func() { // The answer has it still.
			be.sandboxes, be.meanwhile = nil, func() {}
			st.RemoveSandbox("sb")
		}
		load(st)
		if len(st.Sandboxes) != 0 {
			t.Errorf("%s: an older list brought back %+v", name, st.Sandboxes)
		}
	}
}
