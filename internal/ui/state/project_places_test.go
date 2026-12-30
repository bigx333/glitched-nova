package state

import (
	"fmt"
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestAProjectOnOtherMachines(t *testing.T) {
	st := NewAppState(BaseBackend{})
	st.Hosts = []protocol.Host{{ID: "local", IsLocal: true, Enabled: true}, {ID: "off", Enabled: false}, {ID: "empty", Enabled: true}}
	pr := protocol.Project{ID: "p", HostID: "local", Name: "app", RootPath: "/hub/app", RepoIdentity: "acme/app", Places: []protocol.ProjectPlace{{HostID: "off", RootPath: "/off/app"}}}
	for i := range 12 {
		id := fmt.Sprint("vm-", i)
		st.Hosts = append(st.Hosts, protocol.Host{ID: id, Enabled: true})
		pr.Places = append(pr.Places, protocol.ProjectPlace{HostID: id, RootPath: "/" + id + "/app"})
	}
	st.ShowProjects(st.StartProjectRead(), protocol.ProjectListResult{Projects: []protocol.Project{pr}, Answered: []string{"vm-3"}})
	if len(st.Projects) != 1 {
		t.Fatalf("the projects are %+v", st.Projects)
	}
	for host, want := range map[string]string{"": "/hub/app", "local": "/hub/app", "vm-3": "/vm-3/app", "off": "", "empty": ""} {
		got := ""
		for _, p := range st.ProjectsForHost(host) {
			got += p.RootPath
		}
		if got != want {
			t.Errorf("on %q it is in %q, want %q", host, got, want)
		}
		if _, ok := st.FindExistingProject(host, "", "acme/app"); host != "off" && ok != (want != "") {
			t.Errorf("on %q it is there already: %v", host, ok)
		}
	}
	for host, want := range map[string]string{"": "/hub/app", "vm-3": "/vm-3/app"} {
		if got, ok := st.ProjectOfThread(&protocol.Thread{ProjectID: "p", HostID: host}); !ok || got.RootPath != want {
			t.Errorf("a thread on %q works in %q, want %q", host, got.RootPath, want)
		}
	}
	if _, ok := st.ProjectOfThread(&protocol.Thread{}); ok {
		t.Error("a thread without a project has one")
	}
	if host, ok := st.LaunchHostOf("p", "vm-3"); host != "vm-3" || !ok {
		t.Errorf("a new thread runs on %q, %v", host, ok)
	}
	if host, ok := st.LaunchHostOf("p", "empty"); st.IsRemoteHost(host) || !ok {
		t.Errorf("without a copy it runs on %q, %v", host, ok)
	}

	// A machine that sleeps has its own projects beside the copies.
	i := slices.IndexFunc(st.Hosts, func(h protocol.Host) bool { return h.ID == "vm-3" })
	st.Hosts[i].Sandbox = &protocol.HostSandboxMeta{CachedProjects: []protocol.Project{{ID: "p", HostID: "vm-3", RootPath: "/kept"}, {ID: "own", HostID: "vm-3", RootPath: "/own"}}}
	if got := st.ProjectsForHost("vm-3"); len(got) != 2 || got[0].RootPath != "/vm-3/app" || got[1].ID != "own" {
		t.Errorf("a machine that sleeps has %+v", got)
	}

	st.Worktrees = []protocol.Worktree{{ID: "hub", ProjectID: "p", HostID: "local"}, {ID: "vm", ProjectID: "p", HostID: "vm-3"}}
	for host, want := range map[string]string{"": "hub", "vm-3": "vm", "cloud:boat": "hub"} {
		if got := st.WorktreesOn("p", host); len(got) != 1 || got[0].ID != want {
			t.Errorf("on %q the worktrees are %+v, want %s", host, got, want)
		}
	}
}
