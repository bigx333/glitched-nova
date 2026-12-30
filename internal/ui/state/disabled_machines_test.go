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
	// What is there still names its project, also after the hub left it out.
	s.ShowProjects(s.StartProjectRead(), protocol.ProjectListResult{Projects: []protocol.Project{{ID: "own"}}})
	if _, ok := s.KnownProject("p"); !ok || !s.ProjectGone("p") {
		t.Errorf("known %v, gone %v", ok, s.ProjectGone("p"))
	}
	s.OpenAddProjectModal("b", "", nil)
	if s.AddProjectModal.Open {
		t.Error("a project can be added there")
	}
	// The projects may be read before the hosts say that it is enabled again.
	s.ShowProjects(s.StartProjectRead(), read)
	list(true)
	if len(s.Projects) != 2 || s.Projects[1].ID != "p" {
		t.Errorf("enabled again, but the projects are %+v", s.Projects)
	}
	// One that was archived there meanwhile doesn't come back.
	list(false)
	s.ShowProjects(s.StartProjectRead(), protocol.ProjectListResult{Projects: []protocol.Project{{ID: "own"}}, Answered: []string{"b"}})
	list(true)
	if len(s.Projects) != 1 {
		t.Errorf("shows %+v, but the machine has none left", s.Projects)
	}
	s.ShowProjects(s.StartProjectRead(), read)
	// Those of a machine that was removed stay away.
	list(false)
	s.SetHosts(protocol.HostListResult{})
	if len(s.Projects) != 1 {
		t.Errorf("shows %+v of a machine that is gone", s.Projects)
	}
}

// Nor does a write of one project bring one back, as a failed removal does.
func TestProjectOfADisabledMachineStaysAway(t *testing.T) {
	s := NewAppState(nil)
	s.SetHosts(protocol.HostListResult{Hosts: []protocol.Host{{ID: "b", Name: "Attic", Kind: protocol.HostKindMachine}}})
	s.RestoreProjectAt(protocol.Project{ID: "p", HostID: "b"}, 0)
	s.UpsertProject(protocol.Project{ID: "q", HostID: "b"})
	if len(s.Projects) != 0 {
		t.Errorf("shows %+v", s.Projects)
	}
}

func TestNewAutomationNeedsAListedProject(t *testing.T) {
	s, as, _ := slowAutomations(newSlowHub())
	s.ShowProjects(s.StartProjectRead(), protocol.ProjectListResult{Projects: []protocol.Project{{ID: "p"}}})
	as.EditingID.Set("new")
	as.DraftName.Set("Nightly")
	as.DraftProjID.Set("gone")
	var failed error
	as.Save(s, func(_ string, err error) { failed = err })
	if failed == nil || as.Sending.Has("create")() {
		t.Fatalf("saved for a project that is gone: %v", failed)
	}
}
