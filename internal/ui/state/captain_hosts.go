package state

import (
	"slices"

	"glitched-nova/internal/protocol"
)

// CaptainHosts lists where a new Captain can run, the default first: a new
// sandbox of each provider that is set up, cloud before Docker, and then the
// existing sandboxes that have a project. The hub refuses any other machine.
func (s *AppState) CaptainHosts() []string {
	var cloud, local []string
	for _, sp := range s.ConfiguredSandboxProviders() {
		if id := CloudProviderHostID(sp.ID); SandboxProviderIsLocal(sp.ID) {
			local = append(local, id)
		} else {
			cloud = append(cloud, id)
		}
	}
	return append(append(cloud, local...), s.CaptainSandboxes()...)
}

// CaptainSandboxes lists the existing sandboxes that a new Captain can be
// started in.
func (s *AppState) CaptainSandboxes() (ids []string) {
	if s == nil {
		return nil
	}
	for _, h := range s.Hosts {
		if len(s.ProjectsForHost(h.ID)) > 0 && s.CaptainCanMoveTo(h.ID) {
			ids = append(ids, h.ID)
		}
	}
	return ids
}

// CaptainCanMoveTo reports whether hostID is a sandbox of the hub that no crew
// runs in.
func (s *AppState) CaptainCanMoveTo(hostID string) bool { return s.captainCanRunOn(hostID, "") }

// CanMakeCaptain reports whether the user can make th a Captain, or put one on
// the hub's record: in a sandbox of the hub that no other crew runs in.
func (s *AppState) CanMakeCaptain(th protocol.Thread) bool {
	switch {
	case s == nil, th.ID == "", th.Archived, th.ProjectID == "", th.Subagent != nil, IsPendingLaunchID(th.ID):
		return false
	case th.Kind == protocol.ThreadKindSubagent, th.Kind == protocol.ThreadKindCaptain && !slices.Contains(s.UnrecordedCaptains, th.ID):
		return false
	}
	return s.captainCanRunOn(th.HostID, th.ID)
}

// captainCanRunOn ignores the thread except and its crew.
func (s *AppState) captainCanRunOn(hostID, except string) bool {
	h, ok := s.HostByID(hostID)
	if !ok || h.Kind != protocol.HostKindSandbox || !h.Enabled {
		return false
	}
	if _, gone := s.DeletedMachine(h.ID); gone {
		return false
	}
	if !slices.ContainsFunc(s.Sandboxes, func(sb protocol.SandboxInstance) bool {
		return sb.HostID == h.ID && (sb.State == "running" || sb.State == "stopped")
	}) {
		return false
	}
	return !slices.ContainsFunc(s.AllCrew(), func(t protocol.Thread) bool {
		return t.HostID == h.ID && (except == "" || t.ID != except && t.CaptainID != except)
	})
}

// CaptainHost returns hostID if a new Captain can run there, otherwise the
// default, or "" when there is nowhere.
func (s *AppState) CaptainHost(hostID string) string {
	hosts := s.CaptainHosts()
	if slices.Contains(hosts, hostID) {
		return hostID
	}
	if len(hosts) > 0 {
		return hosts[0]
	}
	return ""
}

// NeedsSandboxSetup reports whether no Captain can start until a sandbox
// provider is set up. It is false while the providers are not known yet.
func (s *AppState) NeedsSandboxSetup() bool {
	return s != nil && len(s.SandboxProviders) > 0 && len(s.CaptainHosts()) == 0
}
