package state

import (
	"context"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// sandboxGitHub is the hub's GitHub login as sandboxes can use it.
type sandboxGitHub struct {
	access    protocol.SandboxGitHubAccess // State is empty until the hub answered.
	loading   bool
	again     bool // Changed while loading.
	dismissed string
}

// SandboxGitHub returns what the hub last said about GitHub access for
// sandboxes. ok is false before it answered, and with a hub that can't.
func (s *AppState) SandboxGitHub() (access protocol.SandboxGitHubAccess, ok bool) {
	if s == nil {
		return protocol.SandboxGitHubAccess{}, false
	}
	return s.sandboxGitHub.access, s.sandboxGitHub.access.State != ""
}

// SandboxGitHubLoading reports whether the hub is being asked.
func (s *AppState) SandboxGitHubLoading() bool { return s != nil && s.sandboxGitHub.loading }

// FetchSandboxGitHub asks the hub about GitHub access for sandboxes. With
// refresh, the hub asks gh again.
func (s *AppState) FetchSandboxGitHub(refresh bool) {
	if s == nil || s.Backend == nil || (s.Connection != "" && s.Connection != ConnConnected) {
		return
	}
	if s.sandboxGitHub.loading {
		s.sandboxGitHub.again = true
		return
	}
	s.sandboxGitHub.loading = true
	s.Touch(DomainData)
	epoch := s.HubEpoch()
	var res protocol.SandboxGitHubAccess
	s.runAsync(30*time.Second, func(ctx context.Context) error {
		return s.Backend.Call(ctx, protocol.MethodSandboxGitHubAccess, protocol.SandboxGitHubAccessParams{Refresh: refresh}, &res)
	}, func(err error) {
		if s.HubEpoch() != epoch {
			return
		}
		again := s.sandboxGitHub.again
		s.sandboxGitHub.loading, s.sandboxGitHub.again = false, false
		if err == nil {
			s.sandboxGitHub.access = res
		}
		s.Touch(DomainData)
		if again && err == nil {
			s.FetchSandboxGitHub(false)
		}
	})
}

// OutdatedGitHubSandboxes names the connected sandboxes whose Nova daemon is
// too old to ask the hub for its GitHub login.
func (s *AppState) OutdatedGitHubSandboxes() []string {
	if s == nil {
		return nil
	}
	var names []string
	for i := range s.Hosts {
		if h := &s.Hosts[i]; outdatedForGitHub(h) {
			names = append(names, h.Name)
		}
	}
	slices.Sort(names)
	return names
}

func outdatedForGitHub(h *protocol.Host) bool {
	return h.Kind == protocol.HostKindSandbox && h.Sandbox != nil && h.Status == protocol.HostStatusOnline &&
		len(h.Capabilities) > 0 && !slices.Contains(h.Capabilities, protocol.CapabilitySandboxGitHub)
}

// SandboxGitHubProblem says why agents on hostID can't use GitHub and what to
// do about it. ok is false when they can, when the user turned the access off
// or dismissed the notice, and for a host that is no sandbox.
func (s *AppState) SandboxGitHubProblem(hostID string) (message, fix string, ok bool) {
	h, found := s.HostByID(hostID)
	if !found || h == nil || h.Kind != protocol.HostKindSandbox || !s.Preferences.SandboxGitCredentialsEnabled() {
		return "", "", false
	}
	access, known := s.SandboxGitHub()
	switch {
	case known && access.State != protocol.GitHubAccessReady && access.State != protocol.GitHubAccessOff:
		message, fix = access.Message, access.Fix
	case known && outdatedForGitHub(h):
		message = "This sandbox runs an older Nova daemon that can't follow your GitHub login."
		fix = "Stop and start the sandbox to update it."
	default:
		return "", "", false
	}
	if s.sandboxGitHub.dismissed == message {
		return "", "", false
	}
	return message, fix, true
}

// DismissSandboxGitHubProblem hides message until the problem is another one.
func (s *AppState) DismissSandboxGitHubProblem(message string) {
	s.sandboxGitHub.dismissed = strings.TrimSpace(message)
	s.Touch(DomainData)
}

// sandboxGitHubHint follows a change that the hub reports.
func (s *AppState) sandboxGitHubHint() {
	if s.sandboxGitHub.loading || s.sandboxGitHub.access.State != "" {
		s.FetchSandboxGitHub(false)
	}
}
