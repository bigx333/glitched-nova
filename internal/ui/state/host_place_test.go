package state_test

import (
	"testing"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func placeHosts() []protocol.Host {
	docker := &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: "running"}
	return []protocol.Host{
		{ID: "hub-id", Name: "Nelson's Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline},
		{ID: "h-vps", Name: "build-box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
		{ID: "h-off", Name: "studio", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOffline},
		{ID: "h-boat", Name: "boat-api", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "stopped"}},
		{ID: "h-docker", Name: "nova-e2e", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Sandbox: docker},
		{ID: "h-bare", Name: "mystery", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline},
	}
}

func TestHostPlace(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.Hosts = placeHosts()
	st.DeletedMachines = []protocol.DeletedMachine{
		{HostID: "h-deleted", Name: "blue-box", ProviderID: protocol.SandboxProviderBoat},
		{HostID: "h-deleted-docker", ProviderID: protocol.SandboxProviderDocker},
	}
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb-1", HostID: "h-gone-docker", ProviderID: protocol.SandboxProviderDocker, Name: "nova-old"}}

	for _, tc := range []struct {
		host        string
		kind        state.HostPlaceKind
		icon, label string
		description string
	}{
		{"", state.HostPlaceLocal, "laptopcomputer", "Nelson's Mac", "This computer · Nelson's Mac"},
		{"local", state.HostPlaceLocal, "laptopcomputer", "Nelson's Mac", "This computer · Nelson's Mac"},
		{"hub-id", state.HostPlaceLocal, "laptopcomputer", "Nelson's Mac", "This computer · Nelson's Mac"},
		{"h-vps", state.HostPlaceMachine, "laptopcomputer", "build-box", "Paired machine · build-box"},
		{"h-off", state.HostPlaceMachine, "laptopcomputer", "studio", "Paired machine · studio · Offline"},
		{"h-boat", state.HostPlaceCloud, "cloud", "Cloud", "Cloud sandbox · boat-api · Sleeping"},
		{"cloud:boat", state.HostPlaceCloud, "cloud", "Cloud", "Cloud sandbox"},
		{"h-docker", state.HostPlaceDocker, "shippingbox", "Docker", "Local Docker sandbox · nova-e2e"},
		{"cloud:docker", state.HostPlaceDocker, "shippingbox", "Docker", "Local Docker sandbox"},
		// The host is gone, but the sandbox list still knows what it was.
		{"h-gone-docker", state.HostPlaceDocker, "shippingbox", "Docker", "Local Docker sandbox · nova-old"},
		// A sandbox of an unknown provider is not claimed to be in the cloud.
		{"h-bare", state.HostPlaceUnknown, "questionmark.circle", "Sandbox", "Sandbox · mystery"},
		{"h-removed", state.HostPlaceUnknown, "questionmark.circle", "Unknown host", "Unknown host · No longer in Nova"},
		{"h-deleted", state.HostPlaceDeleted, "cloud", "Machine deleted", "Machine deleted · blue-box"},
		{"h-deleted-docker", state.HostPlaceDeleted, "shippingbox", "Machine deleted", "Machine deleted"},
	} {
		got := st.HostPlace(tc.host)
		if got.Kind != tc.kind || got.Icon != tc.icon || got.Label != tc.label || got.Description() != tc.description {
			t.Errorf("HostPlace(%q) = %+v (%q), want kind %d icon %q label %q description %q", tc.host, got, got.Description(), tc.kind, tc.icon, tc.label, tc.description)
		}
	}

	st.Hosts, st.Sandboxes = nil, nil
	if got := st.HostPlace("h-boat"); got.Kind != state.HostPlaceUnknown || got.Description() != "Unknown host · Not loaded yet" {
		t.Errorf("before hosts load: %+v", got)
	}
}

// On a remote hub, "local" is the hub's machine and this computer is a peer.
func TestHostPlaceOnRemoteHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.ApplyHubProfiles([]state.HubProfileView{
		{ID: "local", Kind: "local", Name: "This Mac", HostID: "h-mac"},
		{ID: "vps", Kind: "remote", Name: "prod-vps"},
	}, "vps")
	st.Hosts = []protocol.Host{
		// What the hub's daemon says of itself: local, seen from there.
		{ID: "local", Name: "This Machine", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline},
		{ID: "h-mac", Name: "Nelson's Mac", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline},
	}

	for _, id := range []string{"", "local"} {
		if got := st.HostPlace(id); got.Kind != state.HostPlaceMachine || !got.Hub || got.Description() != "Remote hub · prod-vps" {
			t.Errorf("HostPlace(%q) on the hub: %+v", id, got)
		}
	}
	if got := st.HostDisplayName("local"); got != "prod-vps" {
		t.Errorf("the hub's own machine is called %q", got)
	}
	if got := st.HostPlace("h-mac"); got.Kind != state.HostPlaceLocal {
		t.Errorf("this computer as a peer of the hub: %+v", got)
	}
	// Docker sandboxes are the hub's, not this computer's.
	if got := st.HostPlace("cloud:docker"); got.Label != "Docker on prod-vps" || got.Description() != "Docker sandbox on prod-vps" {
		t.Errorf("a Docker sandbox on the hub: %+v", got)
	}

	if _, marked := st.ThreadPlace(protocol.Thread{ID: "t"}); marked {
		t.Error("an ordinary thread on the hub should not be marked")
	}
	for _, crew := range []protocol.Thread{{CaptainID: "cap"}, {ParentThreadID: "p"}, {Kind: protocol.ThreadKindSubagent}} {
		if _, marked := st.ThreadPlace(crew); !marked {
			t.Errorf("crew on the hub should be marked: %+v", crew)
		}
	}
}

// A hub added by its address can still be this computer's own daemon.
func TestHostPlaceOnOwnHubByAddress(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.ApplyHubProfiles([]state.HubProfileView{
		{ID: "local", Kind: "local", Name: "This Mac", HostID: "h-mac"},
		{ID: "self", Kind: "remote", Name: "mac.tailnet", HostID: "h-mac"},
	}, "self")
	if got := st.HostPlace(""); got.Kind != state.HostPlaceLocal {
		t.Errorf("own hub by address: %+v", got)
	}
}

// A phone has no hub until one is paired. Nothing runs on "this computer" then.
func TestHostPlaceWithoutHub(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.ActiveHub = state.HubProfileView{}
	if got := st.HostPlace(""); got.Description() != "Unknown host · Not connected" {
		t.Errorf("without a hub: %+v", got)
	}
}

func TestMachineAsleep(t *testing.T) {
	st := state.NewAppState(state.BaseBackend{})
	st.Hosts = placeHosts()
	docker := func(id string, status protocol.HostStatus, vm string) {
		st.Hosts = append(st.Hosts, protocol.Host{ID: id, Kind: protocol.HostKindSandbox, Status: status, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxState: vm}})
	}
	docker("d-stopped", protocol.HostStatusOnline, "stopped")
	docker("d-stopping", protocol.HostStatusOnline, "stopping")
	docker("d-status", protocol.HostStatusStopped, "")
	for id, want := range map[string]bool{
		"": false, "hub-id": false, "h-vps": false, "h-off": false, "unknown": false, "h-docker": false, "h-bare": false,
		"h-boat": true, "d-stopped": true, "d-stopping": true, "d-status": true,
	} {
		if got := st.MachineAsleep(id); got != want {
			t.Errorf("%q asleep: %v, want %v", id, got, want)
		}
	}

	// The list of sandboxes can say it before the hosts do.
	for _, sb := range []protocol.SandboxInstance{{ID: "sb", HostID: "h-docker"}, {ID: "h-docker"}} {
		for vm, want := range map[string]bool{"stopped": true, "stopping": true, "running": false} {
			sb.ProviderID, sb.State = protocol.SandboxProviderDocker, vm
			st.Sandboxes = []protocol.SandboxInstance{{ID: "other", State: "stopped"}, sb}
			if got := st.MachineAsleep("h-docker"); got != want {
				t.Errorf("sandbox %+v: asleep %v, want %v", sb, got, want)
			}
		}
	}
	st.Sandboxes = []protocol.SandboxInstance{{ID: "sb", HostID: "d-stopped", State: "running"}}
	if !st.MachineAsleep("d-stopped") {
		t.Error("a stopped host counts as awake")
	}
}
