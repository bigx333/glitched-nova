package state

import (
	"context"
	"time"

	"glitched-nova/internal/protocol"
)

// maxMachineAsks limits how often one load asks when the lists keep changing.
// Whatever changes them on the hub also brings a new load of its own.
const maxMachineAsks = 3

// MachineAsk is a request for the lists of hosts and sandboxes. Show is the only
// way for an answer of the hub to get into the state.
type MachineAsk struct {
	s                *AppState
	hub, changes, nr uint64
	try              int
}

// AskMachines notes what the lists are based on. Call it before the request,
// from any goroutine.
func (s *AppState) AskMachines() MachineAsk {
	if s == nil {
		return MachineAsk{}
	}
	return MachineAsk{s: s, hub: s.HubEpoch(), changes: s.machineChanges.Load(), nr: s.machineAsks.Add(1), try: 1}
}

// Show puts the answers, nil for one that is missing, into the state. It drops
// an answer that is out of date and asks again: the window shows another hub or
// a newer answer by now, or something was removed or added. Call it on the UI
// thread.
func (a MachineAsk) Show(hosts *protocol.HostListResult, sandboxes *protocol.SandboxListResult) {
	s, again := a.s, false
	current := func(shown *uint64) bool {
		if a.hub != s.HubEpoch() || a.changes != s.machineChanges.Load() || a.nr < *shown {
			again = true
			return false
		}
		*shown = a.nr
		return true
	}
	if hosts != nil && current(&s.hostsShown) {
		s.SetHosts(*hosts)
	}
	if sandboxes != nil && current(&s.sandboxesShown) {
		s.Sandboxes = sandboxes.Sandboxes
	}
	s.Touch(DomainData, DomainThreads)
	if again && a.try < maxMachineAsks {
		next := s.AskMachines()
		next.try = a.try + 1
		next.load(false, nil)
	}
}

// LoadMachines asks the hub for the hosts and the sandboxes, and shows them.
// With refresh, the hub asks the providers of the sandboxes first. done runs
// after the first answer.
func (s *AppState) LoadMachines(refresh bool, done func()) { s.AskMachines().load(refresh, done) }

func (a MachineAsk) load(refresh bool, done func()) {
	call := PinCall(a.s.Backend)
	var hosts *protocol.HostListResult
	var sandboxes *protocol.SandboxListResult
	a.s.RunBackend(15*time.Second, func(ctx context.Context) error {
		var sb protocol.SandboxListResult
		if call(ctx, protocol.MethodSandboxList, protocol.SandboxListParams{Refresh: refresh}, &sb) == nil {
			sandboxes = &sb
		}
		var h protocol.HostListResult
		if call(ctx, protocol.MethodHostList, protocol.HostListParams{IncludeDisabled: true}, &h) == nil && (refresh || len(h.Hosts) > 0) {
			hosts = &h
		}
		return nil
	}, func(error) {
		a.Show(hosts, sandboxes)
		if done != nil {
			done()
		}
	})
}
