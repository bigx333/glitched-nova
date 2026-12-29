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
