package state

import (
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// HostPlaceKind is the kind of place a thread runs.
type HostPlaceKind uint8

const (
	// HostPlaceUnknown is a host Nova cannot tell the kind of, as a machine
	// that was removed or one that has not loaded yet.
	HostPlaceUnknown HostPlaceKind = iota
	// HostPlaceLocal is the computer the app runs on. The hub, which calls its
	// own machine local, can be another one.
	HostPlaceLocal
	// HostPlaceMachine is another machine: a paired one, or the remote hub.
	HostPlaceMachine
	// HostPlaceCloud is a cloud sandbox.
	HostPlaceCloud
	// HostPlaceDocker is a Docker sandbox on the hub's machine.
	HostPlaceDocker
	// HostPlaceDeleted is a sandbox that no longer exists. Its chats are kept.
	HostPlaceDeleted
	// HostPlaceRemoved is a sandbox that was taken out of Nova but still exists.
	// Its chats are kept until it is added again.
	HostPlaceRemoved
)

// HostPlace says where a host is, for the surfaces that mark where a thread
// runs. It is comparable, so that a view can be keyed on it.
type HostPlace struct {
	Kind HostPlaceKind
	// Icon is the SF Symbol of the kind.
	Icon string
	// Label is the short visible text: the kind of a sandbox, whose name is
	// usually generated, and the name of a machine. A Docker sandbox on a
	// remote hub has both.
	Label string
	// Title is the kind in words, as "Cloud sandbox".
	Title string
	// Name is the host's own name, or "" when it is not known.
	Name string
	// Status is what keeps the host from being plainly online, as "Offline",
	// or the lifecycle state of a sandbox.
	Status string
	// Hub is set on the remote hub Nova is connected to.
	Hub bool
}

// Elsewhere reports whether the place is anywhere but this computer. An
// unknown place counts, since an unmarked thread reads as a local one.
func (p HostPlace) Elsewhere() bool { return p.Kind != HostPlaceLocal }

// Description is the place in full on one line, for accessibility labels:
// "Cloud sandbox · boat-api · Sleeping".
func (p HostPlace) Description() string {
	return strings.Join(slices.DeleteFunc([]string{p.Title, p.Name, p.Status}, func(s string) bool { return s == "" }), " · ")
}

// LongLabel reports whether Label can be long: it holds the name of a machine,
// or says that the machine was deleted or removed.
func (p HostPlace) LongLabel() bool {
	return p.OnlyChats() || p.Kind == HostPlaceMachine || p.Kind == HostPlaceDocker && p.Label != "Docker"
}

// OnlyChats reports whether only the chats of the machine are left in Nova.
func (p HostPlace) OnlyChats() bool { return p.Kind == HostPlaceDeleted || p.Kind == HostPlaceRemoved }

// NamedLabel is Label with the name of a sandbox, for surfaces without
// tooltips: "Cloud · boat-api".
func (p HostPlace) NamedLabel() string {
	if p.Name == "" || p.Name == p.Label {
		return p.Label
	}
	return p.Label + " · " + p.Name
}

// HostPlace returns where hostID is. It never guesses: a host that is neither
// in Hosts nor in Sandboxes is HostPlaceUnknown.
func (s *AppState) HostPlace(hostID string) HostPlace {
	id := strings.TrimSpace(hostID)
	if pid, ok := ParseCloudProviderHostID(id); ok {
		return s.sandboxPlace(pid, "")
	}
	if s == nil {
		return unknownPlace("Unknown host")
	}
	if !s.IsRemoteHost(id) {
		if strings.TrimSpace(s.ActiveHub.Kind) == "" { // a phone without a hub
			place := unknownPlace("Unknown host")
			place.Status = "Not connected"
			return place
		}
		if s.hubIsHere() {
			return localPlace(s.HostDisplayName(id))
		}
		// The app's own name for the hub: the hub's record of itself can say
		// "This Machine", which is not true from here.
		name := s.ActiveHubLabel()
		return HostPlace{Kind: HostPlaceMachine, Icon: "server.rack", Label: name, Title: "Remote hub", Name: name, Hub: true}
	}
	if m, known := s.DeletedMachine(id); known {
		kind, label := HostPlaceDeleted, machineDeletedLabel
		if m.Removed {
			kind, label = HostPlaceRemoved, machineRemovedLabel
		}
		return HostPlace{Kind: kind, Icon: SandboxProviderIcon(m.ProviderID), Label: label, Title: label, Name: strings.TrimSpace(m.Name)}
	}
	if hub, ok := s.thisComputerOnHub(id); ok {
		if h, ok := s.HostByID(id); ok && strings.TrimSpace(h.Name) != "" {
			return localPlace(strings.TrimSpace(h.Name))
		}
		return localPlace(strings.TrimSpace(hub.Name))
	}

	h, _ := s.HostByID(id)
	provider, sandbox := s.hostSandboxProvider(id, h)
	var place HostPlace
	switch {
	case provider != "":
		place = s.sandboxPlace(provider, s.HostDisplayName(id))
	case sandbox:
		place = unknownPlace("Sandbox")
		place.Name = s.HostDisplayName(id)
	case h == nil && len(s.Hosts) == 0:
		place = unknownPlace("Unknown host")
		place.Status = "Not loaded yet"
		return place
	case h == nil:
		place = unknownPlace("Unknown host")
		place.Status = "No longer in Nova"
		return place
	default:
		name := s.HostDisplayName(id)
		place = HostPlace{Kind: HostPlaceMachine, Icon: "laptopcomputer", Label: name, Title: "Paired machine", Name: name}
	}
	place.Status = s.SandboxStatus(id).Label
	if place.Status == "" && h != nil {
		place.Status = hostStatusWord(h.Status)
	}
	return place
}

// ThreadPlace returns where th runs, and whether a list that mixes crew with
// other threads marks it. On a remote hub every thread without a host of its
// own runs on the hub, so there only crew and subagents are marked with it.
func (s *AppState) ThreadPlace(th protocol.Thread) (place HostPlace, marked bool) {
	place = s.HostPlace(th.HostID)
	crew := th.Kind == protocol.ThreadKindSubagent || th.ParentThreadID != "" ||
		(th.CaptainID != "" && th.Kind != protocol.ThreadKindCaptain)
	return place, place.Elsewhere() && (crew || !place.Hub)
}

// CrewThread returns the thread with id from the cache or the crew rosters,
// which hold crew that never reach the cache.
func (s *AppState) CrewThread(id string) (protocol.Thread, bool) {
	if s == nil || id == "" {
		return protocol.Thread{}, false
	}
	if th, ok := s.FindThread(id); ok {
		return *th, true
	}
	for _, roster := range s.CaptainRosters {
		for _, th := range roster {
			if th.ID == id {
				return th, true
			}
		}
	}
	return protocol.Thread{}, false
}

// hostSandboxProvider returns the provider of the sandbox behind host id, and
// whether there is a sandbox at all. h may be nil: Sandboxes can know a
// sandbox whose host is gone.
func (s *AppState) hostSandboxProvider(id string, h *protocol.Host) (provider protocol.SandboxProviderID, sandbox bool) {
	if h != nil && h.Sandbox != nil && h.Sandbox.ProviderID != "" {
		return h.Sandbox.ProviderID, true
	}
	for _, sb := range s.Sandboxes {
		if (sb.HostID == id || sb.ID == id) && sb.ProviderID != "" {
			return sb.ProviderID, true
		}
	}
	return "", h != nil && (h.Kind == protocol.HostKindSandbox || h.Sandbox != nil)
}

// hubIsHere reports whether the hub runs on this computer: it is the app's own
// daemon, or that daemon reached by its address.
func (s *AppState) hubIsHere() bool {
	if !s.IsRemoteHub() {
		return true
	}
	_, here := s.thisComputerOnHub(s.ActiveHub.HostID)
	return here
}

// thisComputerOnHub returns this computer's own hub profile when id is how the
// remote hub in use knows this computer: as a machine paired with it.
func (s *AppState) thisComputerOnHub(id string) (HubProfileView, bool) {
	if id != "" && s.IsRemoteHub() {
		for _, hub := range s.SavedHubs {
			if hub.HostID == id && (hub.ID == "local" || strings.EqualFold(hub.Kind, "local")) {
				return hub, true
			}
		}
	}
	return HubProfileView{}, false
}

func localPlace(name string) HostPlace {
	return HostPlace{Kind: HostPlaceLocal, Icon: "laptopcomputer", Label: name, Title: "This computer", Name: name}
}

// sandboxPlace is a sandbox of provider. Docker ones run on the hub's machine.
func (s *AppState) sandboxPlace(provider protocol.SandboxProviderID, name string) HostPlace {
	p := HostPlace{Kind: HostPlaceCloud, Icon: SandboxProviderIcon(provider), Label: "Cloud", Title: "Cloud sandbox", Name: name}
	if SandboxProviderIsLocal(provider) {
		p.Kind, p.Label, p.Title = HostPlaceDocker, "Docker", "Local Docker sandbox"
		if s != nil && !s.hubIsHere() {
			p.Label, p.Title = "Docker on "+s.ActiveHubLabel(), "Docker sandbox on "+s.ActiveHubLabel()
		}
	}
	return p
}

func unknownPlace(label string) HostPlace {
	return HostPlace{Kind: HostPlaceUnknown, Icon: "questionmark.circle", Label: label, Title: label}
}

func hostStatusWord(status protocol.HostStatus) string {
	switch status {
	case protocol.HostStatusOffline:
		return "Offline"
	case protocol.HostStatusStopped:
		return "Stopped"
	case protocol.HostStatusConnecting:
		return "Connecting"
	case protocol.HostStatusProvisioning:
		return "Setting up"
	case protocol.HostStatusError:
		return "Connection failed"
	}
	return ""
}
