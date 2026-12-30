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
	saved     []any
}

func (b *machineBackend) SaveMachines(list any) { b.saved = append(b.saved, list) }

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
	for name, change := range map[string]func(*AppState){
		"added or connected": func(st *AppState) { st.UpsertHost(protocol.Host{ID: "new", Name: "new"}) },
		"started": func(st *AppState) {
			a := SandboxAction{Sandbox: protocol.SandboxInstance{ID: "sb", HostID: "h"}, Start: true}
			a.Apply(st)
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, be := newMachineState()
			st.LoadMachines(false, nil)
			be.meanwhile = func() {
				be.meanwhile = nil
				change(st)
			}
			st.LoadMachines(false, nil)
			if be.asked != 3 {
				t.Errorf("asked %d times, want 3", be.asked)
			}
		})
	}
	t.Run("only what shows is saved", func(t *testing.T) {
		st, be := newMachineState()
		be.meanwhile = func() {
			be.meanwhile = nil
			be.without(true)
			st.MachineDeleted("h", "blue-box")
		}
		st.LoadMachines(false, nil)
		if len(be.saved) != 2 {
			t.Fatalf("saved %+v", be.saved)
		}
		hosts, _ := be.saved[0].(protocol.HostListResult)
		boxes, ok := be.saved[1].(protocol.SandboxListResult)
		if len(hosts.Hosts) != 1 || len(hosts.Deleted) != 1 || !ok || len(boxes.Sandboxes) != 0 {
			t.Errorf("saved %+v", be.saved)
		}
	})
}

func TestStartedSandboxLeavesTheOldHostAlone(t *testing.T) {
	st, be := newMachineState()
	old := &protocol.HostSandboxMeta{SandboxState: "stopped"}
	be.hosts.Hosts[1].Sandbox = old
	st.LoadMachines(false, nil)
	a := SandboxAction{Sandbox: protocol.SandboxInstance{ID: "sb", HostID: "h", State: "running"}, Start: true}
	a.Apply(st)
	h, _ := st.HostByID("h")
	if h.Sandbox.SandboxState != "running" || h.Status != protocol.HostStatusOnline || old.SandboxState != "stopped" {
		t.Errorf("host %+v with %+v, and before %+v", h, h.Sandbox, old)
	}
}
