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

// Its projects aren't offered anywhere either, also not by a read that began
// before, and none can be added there.
func TestDisabledMachineLeavesTheWindow(t *testing.T) {
	s := NewAppState(nil)
	list := func(enabled bool) {
		s.SetHosts(protocol.HostListResult{Hosts: []protocol.Host{{ID: "b", Name: "Attic", Kind: protocol.HostKindMachine, Enabled: enabled}}})
	}
	read := protocol.ProjectListResult{Projects: []protocol.Project{{ID: "p", HostID: "b"}, {ID: "own"}}, Answered: []string{"b"}}
	kept := &read.Projects[0]
	list(true)
	s.ShowProjects(s.StartProjectRead(), read)
	s.OpenAddProjectModal("b", "", nil)
	if len(s.Projects) != 2 || !s.AddProjectModal.Open {
		t.Fatalf("projects %+v, dialog %+v", s.Projects, s.AddProjectModal)
	}
	list(false)
	if len(s.Projects) != 1 || s.Projects[0].ID != "own" || s.AddProjectModal.Open {
		t.Errorf("projects %+v, dialog %+v", s.Projects, s.AddProjectModal)
	}
	if kept.ID != "p" {
		t.Error("changed the list that the cache may be saving")
	}
	s.ShowProjects(s.StartProjectRead(), read)
	if len(s.Projects) != 1 {
		t.Errorf("a late read shows %+v", s.Projects)
	}
	s.OpenAddProjectModal("b", "", nil)
	if s.AddProjectModal.Open {
		t.Error("a project can be added there")
	}
}
