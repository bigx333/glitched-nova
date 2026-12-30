package state

import (
	"context"
	"testing"

	"glitched-nova/internal/protocol"
)

// machineBackend is a hub whose lists a test changes while they are on their way.
type machineBackend struct {
	BaseBackend
	hosts     protocol.HostListResult
	sandboxes []protocol.SandboxInstance
	meanwhile func() // runs once the answer has been read
	asked     int
}

func (b *machineBackend) Call(_ context.Context, method string, _, result any) error {
	switch method {
	case protocol.MethodSandboxList:
		b.asked++
		*result.(*protocol.SandboxListResult) = protocol.SandboxListResult{Sandboxes: b.sandboxes}
		return nil
	case protocol.MethodHostList:
		*result.(*protocol.HostListResult) = b.hosts
		if b.meanwhile != nil {
			b.meanwhile()
		}
		return nil
	}
	return ErrBackendUnavailable
}

func newMachineState() (*AppState, *machineBackend) {
	be := &machineBackend{}
	be.with()
	return NewAppState(be), be
}

func (b *machineBackend) with() {
	b.hosts = protocol.HostListResult{Hosts: []protocol.Host{{ID: "local"}, {ID: "h"}}}
	b.sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "h"}}
}

func (b *machineBackend) without(kept bool) {
	b.hosts, b.sandboxes = protocol.HostListResult{Hosts: []protocol.Host{{ID: "local"}}}, nil
	if kept {
		b.hosts.Deleted = []protocol.DeletedMachine{{HostID: "h"}}
	}
}

func wantMachines(t *testing.T, st *AppState, hosts, sandboxes, deleted int) {
	t.Helper()
	if len(st.Hosts) != hosts || len(st.Sandboxes) != sandboxes || len(st.DeletedMachines) != deleted {
		t.Errorf("hosts %+v, sandboxes %+v, deleted %+v; want %d, %d and %d", st.Hosts, st.Sandboxes, st.DeletedMachines, hosts, sandboxes, deleted)
	}
}

func TestMachineListsThatChangeWhileTheyLoad(t *testing.T) {
	t.Run("deleted", func(t *testing.T) {
		st, be := newMachineState()
		be.meanwhile = func() {
			be.meanwhile = nil
			be.without(true)
			st.MachineDeleted("h", "blue-box")
			st.RemoveSandbox("sb")
		}
		st.LoadMachines(false, nil)
		wantMachines(t, st, 1, 0, 1)
		if be.asked != 2 {
			t.Errorf("asked %d times, want 2", be.asked)
		}
	})
	t.Run("forgotten", func(t *testing.T) {
		st, be := newMachineState()
		be.without(true)
		st.LoadMachines(false, nil)
		be.meanwhile = func() {
			be.meanwhile = nil
			be.without(false)
			st.ForgetDeletedMachine("h")
		}
		st.LoadMachines(false, nil)
		wantMachines(t, st, 1, 0, 0)
	})
	t.Run("another hub", func(t *testing.T) {
		st, be := newMachineState()
		be.meanwhile = func() {
			be.meanwhile = nil
			be.without(false)
			st.ResetForHubSwitch()
		}
		st.LoadMachines(false, nil)
		wantMachines(t, st, 1, 0, 0)
	})
	t.Run("newer answer", func(t *testing.T) {
		st, be := newMachineState()
		older, hosts := st.AskMachines(), protocol.HostListResult{Hosts: []protocol.Host{{ID: "local"}}}
		st.LoadMachines(true, nil)
		older.Show(&hosts, &protocol.SandboxListResult{})
		wantMachines(t, st, 2, 1, 0)
		if be.asked != 2 {
			t.Errorf("asked %d times, want 2", be.asked)
		}
	})
	t.Run("each list has its own order", func(t *testing.T) {
		st, be := newMachineState()
		first, second := st.AskMachines(), st.AskMachines()
		second.Show(&be.hosts, nil)
		first.Show(nil, &protocol.SandboxListResult{Sandboxes: be.sandboxes})
		wantMachines(t, st, 2, 1, 0)
		if be.asked != 0 {
			t.Error("dropped the only list of sandboxes")
		}
	})
	t.Run("always", func(t *testing.T) {
		st, be := newMachineState()
		be.meanwhile = func() { st.RemoveSandbox("another") }
		done := 0
		st.LoadMachines(false, func() { done++ })
		if be.asked != maxMachineAsks || done != 1 {
			t.Errorf("asked %d times, done %d times", be.asked, done)
		}
		be.meanwhile = nil
		st.LoadMachines(false, nil)
		wantMachines(t, st, 2, 1, 0)
	})
}
