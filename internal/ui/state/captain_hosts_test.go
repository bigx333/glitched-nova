package state

import (
	"slices"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestCaptainHosts(t *testing.T) {
	provider := func(id protocol.SandboxProviderID, ready bool) protocol.SandboxProviderInfo {
		return protocol.SandboxProviderInfo{ID: id, Credentials: protocol.SandboxCredentialStatus{Configured: ready}}
	}
	st := NewAppState(nil)
	if st.CaptainHost("local") != "" || st.NeedsSandboxSetup() {
		t.Error("before the providers are known, there is no host and nothing to set up")
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{provider(protocol.SandboxProviderDocker, false), provider(protocol.SandboxProviderBoat, false)}
	if !st.NeedsSandboxSetup() {
		t.Error("no provider is set up")
	}

	st.Hosts = []protocol.Host{{ID: "local", Kind: protocol.HostKindLocal, IsLocal: true, Enabled: true}, {ID: "vps", Kind: protocol.HostKindMachine, Enabled: true}}
	st.Projects = []protocol.Project{{ID: "p", RootPath: "/p"}, {ID: "p-vps", HostID: "vps", RootPath: "/p"}}
	add := func(id, state string, project bool) {
		st.Hosts = append(st.Hosts, protocol.Host{ID: id, Kind: protocol.HostKindSandbox, Enabled: true})
		if state != "" {
			st.Sandboxes = append(st.Sandboxes, protocol.SandboxInstance{ID: "sb-" + id, HostID: id, State: state})
		}
		if project {
			st.Projects = append(st.Projects, protocol.Project{ID: "p-" + id, HostID: id, RootPath: "/p"})
		}
	}
	add("running", "running", true)
	add("asleep", "stopped", true)
	add("empty", "running", false)
	add("starting", "starting", true)
	add("deleted", "running", true)
	add("crewed", "running", true)
	add("off", "running", true)
	st.Hosts[len(st.Hosts)-1].Enabled = false
	add("added by hand", "", true)
	st.DeletedMachines = []protocol.DeletedMachine{{HostID: "deleted"}}
	st.Threads = []protocol.Thread{{ID: "crew", HostID: "crewed", CaptainID: "cap"}}

	existing := []string{"running", "asleep"}
	if got := st.CaptainHosts(); !slices.Equal(got, existing) {
		t.Errorf("without a provider = %q, want %q", got, existing)
	}
	if st.NeedsSandboxSetup() {
		t.Error("the existing sandboxes do")
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{provider(protocol.SandboxProviderDocker, true), provider(protocol.SandboxProviderBoat, true)}
	want := append([]string{"cloud:boat", "cloud:docker"}, existing...)
	if got := st.CaptainHosts(); !slices.Equal(got, want) {
		t.Errorf("hosts = %q, want %q", got, want)
	}
	for id, want := range map[string]string{"": "cloud:boat", "local": "cloud:boat", "vps": "cloud:boat", "crewed": "cloud:boat", "asleep": "asleep", "cloud:docker": "cloud:docker"} {
		if got := st.CaptainHost(id); got != want {
			t.Errorf("CaptainHost(%q) = %q, want %q", id, got, want)
		}
	}
	for id, want := range map[string]bool{"empty": true, "running": true, "local": false, "vps": false, "crewed": false} {
		if got := st.CaptainCanMoveTo(id); got != want {
			t.Errorf("CaptainCanMoveTo(%q) = %v", id, got)
		}
	}
}

func TestCanMakeCaptain(t *testing.T) {
	st := NewAppState(nil)
	for _, id := range []string{"box", "crewed"} {
		st.Hosts = append(st.Hosts, protocol.Host{ID: id, Kind: protocol.HostKindSandbox, Enabled: true})
		st.Sandboxes = append(st.Sandboxes, protocol.SandboxInstance{ID: "sb-" + id, HostID: id, State: "running"})
	}
	st.Hosts = append(st.Hosts, protocol.Host{ID: "vps", Kind: protocol.HostKindMachine, Enabled: true})
	st.Threads = []protocol.Thread{{ID: "crew", HostID: "crewed", CaptainID: "cap", ProjectID: "p", Kind: protocol.ThreadKindSubagent}}
	st.UnrecordedCaptains = []string{"unrecorded"}
	for name, tc := range map[string]struct {
		th   protocol.Thread
		want bool
	}{
		"in a sandbox":            {protocol.Thread{ID: "a", HostID: "box", ProjectID: "p"}, true},
		"on the hub":              {protocol.Thread{ID: "a", ProjectID: "p"}, false},
		"on a machine":            {protocol.Thread{ID: "a", HostID: "vps", ProjectID: "p"}, false},
		"beside crew":             {protocol.Thread{ID: "a", HostID: "crewed", ProjectID: "p"}, false},
		"the only crew":           {st.Threads[0], true},
		"beside its own crew":     {protocol.Thread{ID: "cap", HostID: "crewed", ProjectID: "p"}, true},
		"without a project":       {protocol.Thread{ID: "a", HostID: "box"}, false},
		"archived":                {protocol.Thread{ID: "a", HostID: "box", ProjectID: "p", Archived: true}, false},
		"a subagent":              {protocol.Thread{ID: "a", HostID: "box", ProjectID: "p", Kind: protocol.ThreadKindSubagent, Subagent: &protocol.SubagentSummary{}}, false},
		"a Captain on record":     {protocol.Thread{ID: "a", HostID: "box", ProjectID: "p", Kind: protocol.ThreadKindCaptain}, false},
		"a Captain not on record": {protocol.Thread{ID: "unrecorded", HostID: "box", ProjectID: "p", Kind: protocol.ThreadKindCaptain}, true},
	} {
		if got := st.CanMakeCaptain(tc.th); got != tc.want {
			t.Errorf("%s = %v", name, got)
		}
	}
	st.UnrecordedCaptains = nil
	if st.CanMakeCaptain(protocol.Thread{ID: "a", HostID: "box", ProjectID: "p"}) {
		t.Error("an older hub would not put it on record")
	}
}

// Right after the app starts, the project list has none of a sleeping sandbox.
func TestSleepingSandboxHasItsProjects(t *testing.T) {
	st := NewAppState(nil)
	st.Hosts = []protocol.Host{{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Sandbox: &protocol.HostSandboxMeta{CachedProjects: []protocol.Project{{ID: "old", HostID: "box", RootPath: "/p"}}}}}
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "box", State: "stopped"}}
	if got := st.CaptainHosts(); !slices.Equal(got, []string{"box"}) {
		t.Errorf("hosts = %q", got)
	}
	st.Projects = []protocol.Project{{ID: "new", HostID: "box", RootPath: "/p"}}
	if got := st.ProjectsForHost("box"); len(got) != 1 || got[0].ID != "new" {
		t.Errorf("projects = %+v", got)
	}
}
