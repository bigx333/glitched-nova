package state

import (
	"context"
	"slices"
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
	Hub              Backend // The one that is asked. It saves what shows for the next start.
}

// AskMachines starts a request. Call it before asking the hub, on any goroutine.
func (s *AppState) AskMachines() MachineAsk {
	return MachineAsk{s: s, hub: s.HubEpoch(), changes: s.machineChanges.Load(), nr: s.machineAsks.Add(1), try: 1}
}

// Show puts the answers (nil: none) into the state, on the UI thread. It drops
// an outdated one and asks again: the window shows another hub or a newer answer
// by now, or something was removed or added.
func (a MachineAsk) Show(hosts *protocol.HostListResult, sandboxes *protocol.SandboxListResult) {
	s, again := a.s, false
	current := func(shown *uint64) bool {
		ok := a.hub == s.HubEpoch() && a.changes == s.machineChanges.Load() && a.nr >= *shown
		*shown, again = max(*shown, a.nr), again || !ok
		return ok
	}
	if hosts != nil && current(&s.hostsShown) {
		s.SetHosts(*hosts)
		a.save(protocol.HostListResult{Hosts: slices.Clone(hosts.Hosts), Deleted: slices.Clone(hosts.Deleted)})
	}
	if sandboxes != nil && current(&s.sandboxesShown) {
		s.Sandboxes = sandboxes.Sandboxes
		a.save(protocol.SandboxListResult{Sandboxes: slices.Clone(sandboxes.Sandboxes)})
	}
	s.Touch(DomainData, DomainThreads)
	if again && a.try < maxMachineAsks {
		next := s.AskMachines()
		next.try = a.try + 1
		next.load(false, nil)
	}
}

// save keeps list off the UI thread, after those that showed before it.
func (a MachineAsk) save(list any) {
	hub, ok := a.Hub.(interface{ SaveMachines(list any) })
	if !ok {
		return
	}
	before, done := a.s.machinesSaved, make(chan struct{})
	a.s.machinesSaved = done
	a.s.RunBackend(0, func(context.Context) error {
		defer close(done)
		if before != nil {
			<-before
		}
		hub.SaveMachines(list)
		return nil
	}, nil)
}

// LoadMachines asks the hub, which with refresh asks the sandbox providers first,
// for both lists and shows them. done runs after the first answer.
func (s *AppState) LoadMachines(refresh bool, done func()) { s.AskMachines().load(refresh, done) }

func (a MachineAsk) load(refresh bool, done func()) {
	a.Hub = a.s.PinHub()
	hosts, sandboxes := &protocol.HostListResult{}, &protocol.SandboxListResult{}
	a.s.RunBackend(15*time.Second, func(ctx context.Context) error {
		if a.Hub.Call(ctx, protocol.MethodSandboxList, protocol.SandboxListParams{Refresh: refresh}, sandboxes) != nil {
			sandboxes = nil
		}
		if a.Hub.Call(ctx, protocol.MethodHostList, protocol.HostListParams{IncludeDisabled: true}, hosts) != nil || (!refresh && len(hosts.Hosts) == 0) {
			hosts = nil
		}
		return nil
	}, func(error) {
		a.Show(hosts, sandboxes)
		if done != nil {
			done()
		}
	})
}
