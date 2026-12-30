package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

// Nothing new runs on a machine that the user disabled. What is there still
// names it.
func TestDisabledMachineIsNotOffered(t *testing.T) {
	s := NewAppState(nil)
	s.Hosts = []protocol.Host{
		{ID: "local", Kind: protocol.HostKindLocal, IsLocal: true},
		{ID: "on", Name: "Studio", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline},
		{ID: "off", Name: "Attic", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
		{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline},
		{ID: "boxoff", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline},
	}
	s.Projects = []protocol.Project{{ID: "p", HostID: "off", RootPath: "/p"}}
	ids := func(hosts []protocol.Host) (out []string) {
		for _, h := range hosts {
			out = append(out, h.ID)
		}
		return out
	}
	if got := ids(s.LaunchMachines()); !slices.Equal(got, []string{"on"}) {
		t.Errorf("a new chat is offered %q", got)
	}
	if got := ids(s.MoveTargetHosts(protocol.Thread{ID: "th"})); !slices.Equal(got, []string{"on", "box"}) {
		t.Errorf("a thread can move to %q", got)
	}
	if got := s.NormalizeLaunchHostID("off"); got != "" {
		t.Errorf("a new chat runs on %q", got)
	}
	if _, ok := s.LaunchHostOf("p", "off"); ok {
		t.Error("work for a project there can start")
	}
	if got := s.HostDisplayName("off"); got != "Attic" {
		t.Errorf("its threads name it %q", got)
	}
}
