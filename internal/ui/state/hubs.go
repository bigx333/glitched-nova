package state

import (
	"context"
	"strings"
	"time"

	"glitched-nova/internal/protocol"
)

// HubProfileView is a pure UI value describing a saved Nova hub (either the
// local Mac daemon or a remote always-on VPS novad control server).
type HubProfileView struct {
	ID          string
	Name        string
	Kind        string // "local" | "remote"
	Address     string
	TokenHeader string
	HostID      string
	Hostname    string
	Platform    string
	Arch        string
	Version     string
	Active      bool
}

// HubConnectParams carries user-supplied parameters to test or add and connect
// to a remote VPS Nova hub via a one-time pairing code or bearer token.
type HubConnectParams struct {
	Name        string
	Address     string
	PairingCode string
	Token       string
	TokenHeader string
	Activate    bool
}

// HubController abstracts multi-hub management (listing, hot-switching, pairing,
// testing, removing remote hubs, and optionally joining the current VPS hub as
// a peer). Implemented by cmd/nova and mocked in UI tests.
type HubController interface {
	ListHubs(ctx context.Context) ([]HubProfileView, string, error)
	SwitchHub(ctx context.Context, hubID string) error
	AddAndConnectHub(ctx context.Context, params HubConnectParams) (HubProfileView, error)
	TestHub(ctx context.Context, params HubConnectParams) (HubProfileView, error)
	RemoveHub(ctx context.Context, hubID string) error
	JoinCurrentHubAsPeer(ctx context.Context, listenAddr string) (protocol.Host, error)
}

// DefaultLocalHubProfile returns the default local-daemon hub profile.
func DefaultLocalHubProfile() HubProfileView {
	return HubProfileView{
		ID:     "local",
		Name:   "Local machine",
		Kind:   "local",
		Active: true,
	}
}

// IsRemoteHub reports whether the active control server is a remote VPS hub.
func (s *AppState) IsRemoteHub() bool {
	return s != nil && strings.EqualFold(strings.TrimSpace(s.ActiveHub.Kind), "remote")
}

// IsLocalMacHost reports whether hostID targets the local MacBook daemon itself.
// It is true ONLY when connected to the local hub AND targeting the local host.
func (s *AppState) IsLocalMacHost(hostID string) bool {
	return s != nil && !s.IsRemoteHub() && !s.IsRemoteHost(hostID)
}

// ActiveHubLabel returns a concise label for the active hub ("Local" for the
// local machine daemon, or the remote hub's Name / Hostname / "Remote VPS").
func (s *AppState) ActiveHubLabel() string {
	if !s.IsRemoteHub() {
		return "Local"
	}
	if name := strings.TrimSpace(s.ActiveHub.Name); name != "" {
		return name
	}
	if host := strings.TrimSpace(s.ActiveHub.Hostname); host != "" {
		return host
	}
	return "Remote VPS"
}

// ApplyHubProfiles updates SavedHubs and ActiveHub from a ListHubs result.
func (s *AppState) ApplyHubProfiles(list []HubProfileView, activeID string) {
	if s == nil {
		return
	}
	cloned := make([]HubProfileView, len(list))
	copy(cloned, list)

	foundActive := false
	for i := range cloned {
		if activeID != "" {
			cloned[i].Active = cloned[i].ID == activeID
		}
		if cloned[i].Active && !foundActive {
			s.ActiveHub = cloned[i]
			foundActive = true
		}
	}
	s.SavedHubs = cloned
	if !foundActive && len(cloned) > 0 {
		cloned[0].Active = true
		s.SavedHubs = cloned
		s.ActiveHub = cloned[0]
	} else if !foundActive && s.ActiveHub.ID == "" {
		s.ActiveHub = DefaultLocalHubProfile()
	}
	s.Touch(DomainData, DomainConnection)
}

// ResetForHubSwitch clears all hub-scoped domain caches and open tabs before
// re-hydrating from a newly switched hub, resetting the active route to
// RouteNew so no stale thread IDs from the previous hub remain open.
func (s *AppState) ResetForHubSwitch() {
	if s == nil {
		return
	}
	s.Projects = nil
	s.Worktrees = nil
	s.Threads = nil
	s.PendingLaunches = make(map[string]*PendingLaunch)
	s.ThreadErrors = make(map[string]string)
	s.ActiveMessages = make(map[string][]protocol.Message)
	s.turnEndedMessages = nil
	s.ActiveTurnItems = make(map[string][]protocol.TurnItem)
	s.ActiveRequests = make(map[string][]protocol.RuntimeRequest)
	s.QueuedMessages = make(map[string][]protocol.QueuedMessage)
	s.PromptSuggestions = make(map[string]protocol.PromptSuggestionDelta)
	s.DismissedPromptSuggestions = make(map[string]string)
	s.CommandOutputs = make(map[string]string)
	s.Folders = nil
	s.Tags = nil
	s.Captains = nil
	s.CaptainRosters = nil
	s.rosterApplied = nil
	s.rosterListed = nil
	s.rosterFloor = s.rosterGen.Load()
	s.hubEpoch.Add(1)
	s.rosterMaxGen = s.rosterFloor
	s.requestsChangedAt = nil
	s.lastSnapshotGen = s.requestSnapshotGen.Load()
	s.Issues = nil
	s.IssueStates = nil
	s.IssueLabels = nil
	s.Pulls = nil
	s.pullsGen++
	s.projectPulls = nil
	s.Automations = nil
	s.AutomationRuns = make(map[string][]protocol.AutomationRun)
	s.DriveVolumes = nil
	s.MemoryTopics = nil
	s.Skills = nil
	s.SkillRegistryResults = nil
	s.SkillRegistryQuery = ""
	s.SkillSearchLoading = false
	s.SkillInstallBusy = make(map[string]bool)
	s.SkillUpdates = nil
	s.SkillUpdateCheckLoading = false
	s.SkillUpdateBusy = make(map[string]bool)
	s.Pstack = PstackState{Gen: s.Pstack.Gen + 1}
	s.PoolStatus = nil
	s.MCPServers = nil
	s.Providers = nil
	s.Models = nil
	s.HostProviders = make(map[string][]protocol.ProviderInfo)
	s.resetRateLimits()
	s.resetRenames()
	s.pendingChatQuotes = nil
	s.ProvidersLoaded = false
	s.ProvidersLoading = false
	s.CLIUpdates = nil
	s.CLIUpdatesLoading = false
	s.ShowCLIUpdatePopup = false
	s.ShowNewCaptainModal = false
	s.CloseAddProjectModal()
	s.CLIUpdateDismissed = make(map[string]bool)
	s.CLIUpdateBusy = make(map[string]bool)
	s.CLIUpdateNeedsIdle = make(map[string]bool)
	s.CLIUpdateOutput = make(map[string]string)
	s.CLIUpdateError = make(map[string]string)
	s.Hosts = nil
	s.SandboxProviders = nil
	s.Sandboxes = nil
	s.Usage = nil
	s.Notifications = nil
	s.toastedNotifIDs = make(map[string]bool)
	s.DirtyTables = make(map[string]int64)
	s.LastEventSeq = 0
	s.Layouts = make(map[string]*ThreadLayout)
	if s.OnThreadGone != nil {
		s.OnThreadGone("")
	}

	s.ClosedTabs = nil
	s.Tabs = nil
	s.ActiveTabID = ""
	s.NewTab(Route{Kind: RouteNew})
	s.Notify()
}

// RefreshHubs queries s.Hubs.ListHubs and dispatches updates to SavedHubs and
// ActiveHub. Safe to call when s.Hubs is nil.
func (s *AppState) RefreshHubs() {
	if s == nil || s.Hubs == nil {
		return
	}
	ctrl := s.Hubs
	if s.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		list, activeID, err := ctrl.ListHubs(ctx)
		if err == nil {
			s.ApplyHubProfiles(list, activeID)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		list, activeID, err := ctrl.ListHubs(ctx)
		if err != nil {
			return
		}
		s.Dispatch(func() {
			s.ApplyHubProfiles(list, activeID)
		})
	}()
}

// HubEpoch counts hub switches, so work begun under one hub can tell the
// hub changed before it finished. Safe from any goroutine.
func (s *AppState) HubEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.hubEpoch.Load()
}
