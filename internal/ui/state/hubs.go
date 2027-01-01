package state

import (
	"cmp"
	"context"
	"slices"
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
	Transport   protocol.HostTransport
	Activate    bool
	// RegisterPeer, when Activate is false, also registers the machine as a
	// peer host on the active hub using the redeemed durable token.
	RegisterPeer bool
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

// DiscoveredHubView describes a live novad hub found via Tailscale or local mDNS.
type DiscoveredHubView struct {
	Name             string
	Address          string
	HostID           string
	Hostname         string
	Platform         string
	Arch             string
	Version          string
	Source           string // "tailscale-api" | "tailscale-dns" | "tailscale-hub" | "mdns" | "saved"
	TailscaleDNS     string
	TailscaleIP      string
	LatencyMs        int64
	PairingMode      bool
	PairingExpiresAt *time.Time
	SavedHubID       string
}

// HubDiscoverResult reports hubs discovered on Tailscale and the local network.
type HubDiscoverResult struct {
	Hubs            []DiscoveredHubView
	TailscaleActive bool
	TailnetName     string
	HasTailscaleKey bool
	Warning         string
}

// HubDiscoverer is an optional interface implemented by HubControllers that
// support automatic Tailscale and LAN discovery of novad hubs.
type HubDiscoverer interface {
	DiscoverHubs(ctx context.Context) (HubDiscoverResult, error)
	HasTailscaleAPIKey() bool
	SetTailscaleAPIKey(token string) error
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
// local machine daemon, or the remote hub's Name / Hostname / "Remote hub").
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
	return "Remote hub"
}

// SetActiveHub sets the hub in use, or what is known of it. Another ID begins
// another epoch in the same step, so that no answer of the last hub counts as
// one of the next. Use SwitchToHub to drop the last hub's data as well.
func (s *AppState) SetActiveHub(hub HubProfileView) {
	if was := s.ActiveHub.Key(); was != "" && was != hub.Key() { // "" until the hubs are loaded
		s.beginHubEpoch()
		s.hideUnsentLaunches()
	}
	s.ActiveHub = hub
	s.restoreUnsentLaunches()
}

// beginHubEpoch makes the calls under way obsolete, and forgets what reads were
// compared with, the retries, and the edits that saves would have ended.
func (s *AppState) beginHubEpoch() {
	s.hubEpoch.Add(1)
	s.gitReads = nil
	clear(s.read.refresh)
	s.Retries.forget()
	clear(s.sentEditCalls)
	for _, e := range s.messageEdits { // Views on screen keep theirs.
		e.drop()
	}
	s.messageSourcesMu.Lock()
	s.messageSources = nil
	s.messageSourcesMu.Unlock()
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
			s.SetActiveHub(cloned[i])
			foundActive = true
		}
	}
	s.SavedHubs = cloned
	if !foundActive && len(cloned) > 0 {
		cloned[0].Active = true
		s.SavedHubs = cloned
		s.SetActiveHub(cloned[0])
	} else if !foundActive && s.ActiveHub.ID == "" {
		s.ActiveHub = DefaultLocalHubProfile()
	}
	s.Touch(DomainData, DomainConnection)
}

// ResetForHubSwitch is SwitchToHub for the hub that is in use already.
func (s *AppState) ResetForHubSwitch() {
	if s != nil {
		s.SwitchToHub(s.ActiveHub)
	}
}

// SwitchToHub makes hub the one in use. It clears all hub-scoped domain caches
// and open tabs before re-hydrating from it, resetting the active route to
// RouteNew so no stale thread IDs from the previous hub remain open.
func (s *AppState) SwitchToHub(hub HubProfileView) {
	if s == nil {
		return
	}
	s.Projects, s.projectsOff = nil, nil
	s.Worktrees = nil
	s.Threads, s.ThreadsListed, s.still = nil, false, stillRows{}
	s.Archived = ArchivedThreads{}
	s.Subagents = nil
	s.ActiveReplyActions = make(map[string][]protocol.ReplyAction)
	s.PressingReplyActions = make(map[string]bool)
	s.PendingMessageJump = make(map[string]string)
	s.resetLaunches()
	s.ThreadErrors = make(map[string]string)
	for _, msgs := range s.UnsentMessages {
		for i := range msgs { // An older version kept them without their hub.
			msgs[i].HubID = cmp.Or(msgs[i].HubID, s.ActiveHub.Key())
		}
	}
	s.machineWaking = nil
	s.ActiveMessages = make(map[string][]protocol.Message)
	s.chatPlaces, s.promptsBefore = nil, nil
	s.turnEndedMessages = nil
	s.sendingMessages = nil
	s.earlierThan = nil
	s.afterCopy = nil
	s.ActiveTurnItems = make(map[string][]protocol.TurnItem)
	s.EarlierSteps, s.stepLoads = make(map[string][]protocol.EarlierItems), nil
	s.refreshingSteps = nil
	s.ActiveRequests = make(map[string][]protocol.RuntimeRequest)
	s.QueuedMessages = make(map[string][]protocol.QueuedMessage)
	s.PromptSuggestions = make(map[string]protocol.PromptSuggestionDelta)
	s.DismissedPromptSuggestions = make(map[string]string)
	s.CommandOutputs = make(map[ItemKey]CommandOutput)
	s.ToolInputs = nil
	s.commandOrder = nil
	s.heldText, s.textGaps, s.textPieces = nil, nil, nil
	s.PreviewURLs = make(map[string]string)
	s.VisualArtifacts = make(map[string]protocol.VisualArtifact)
	if rt := s.VisualRuntime; rt != nil && rt.Lightbox != nil {
		rt.Lightbox.Close()
	}
	s.VisualSidePaneIDs = make(map[string]string)
	s.VisualSidePaneExternalURLs = make(map[string]string)
	s.PendingFileLines = make(map[string]int)
	s.pendingDiffs = nil
	s.Folders = nil
	s.Tags = nil
	s.Captains = nil
	s.UnrecordedCaptains = nil
	s.CaptainRosters = nil
	s.archivedCrew, s.read = nil, readThreads{}
	s.branchSwitches = nil
	s.rosterApplied = nil
	s.rosterListed = nil
	s.rosterFloor = s.rosterGen.Load()
	s.beginHubEpoch() // also when it is the same hub
	s.ActiveHub = hub
	s.hubPrefs = nil
	s.orderSaves.forget()
	s.AwaitHubPreferences()
	s.CustomThemes = nil
	s.rosterMaxGen = s.rosterFloor
	s.requestsChangedAt = nil
	s.lastSnapshotGen = s.requestSnapshotGen.Load()
	s.Issues, s.issuesListed, s.issuesProblem = nil, false, ""
	s.IssueStates = nil
	s.IssueLabels = nil
	s.Pulls = nil
	s.pullsGen++
	s.projectPulls = nil
	s.prAutopilots = nil
	s.Automations = nil
	s.AutomationRuns = make(map[string][]protocol.AutomationRun)
	s.DriveVolumes = nil
	s.MemoryTopics = nil
	s.Skills = nil
	s.SkillRegistryResults = nil
	s.SkillRegistryQuery = ""
	s.skillSearchAgain = false
	s.SkillSearchLoading = false
	s.SkillInstallBusy = make(map[string]bool)
	s.SkillUpdates = nil
	s.SkillUpdateCheckLoading = false
	s.SkillUpdateBusy = make(map[string]bool)
	s.PoolStatus = nil
	s.MCPServers = nil
	s.Providers = nil
	s.Models = nil
	s.HostProviders = make(map[string][]protocol.ProviderInfo)
	s.resetRateLimits()
	s.resetRenames()
	s.settingPicks = nil
	s.keepUnansweredIssueEdits()
	s.pendingChatQuotes = nil
	s.addedProject, s.projectAdded = "", false
	s.ProvidersLoaded = false
	s.ProjectsListed, s.projectsAnswered, s.readingProjects = false, nil, 0
	s.ProvidersLoading = false
	s.CLIUpdates = nil
	s.CLIUpdatesLoading = false
	s.ShowCLIUpdatePopup = false
	s.ShowNewCaptainModal = false
	s.CloseAddProjectModal()
	if s.Modal != nil && s.Modal.Kind == "confirm" {
		s.Modal = nil // It asked about something on the other hub.
		s.Touch(DomainModal)
	}
	s.CLIUpdateDismissed = make(map[string]bool)
	s.CLIUpdateBusy = make(map[string]bool)
	s.CLIUpdateNeedsIdle = make(map[string]bool)
	s.CLIUpdateOutput = make(map[string]string)
	s.CLIUpdateError = make(map[string]string)
	s.Hosts, s.DeletedMachines = nil, nil
	s.DaemonInfo = nil
	s.SandboxProviders = nil
	s.Sandboxes = nil
	s.sandboxGitHub = sandboxGitHub{}
	s.Usage = nil
	s.Notifications = nil
	s.toastedNotifIDs = make(map[string]bool)
	s.DirtyTables = make(map[string]int64)
	s.LastEventSeq = 0
	s.Layouts = make(map[string]*ThreadLayout)
	if s.OnThreadGone != nil {
		s.OnThreadGone("")
	}
	if end := s.EndSignIn; end != nil {
		s.EndSignIn = nil
		end()
	}
	s.Sidebar.SettingsSearch = ""

	s.reopened = nil
	s.ClosedTabs = nil
	s.Tabs = nil
	s.ActiveTabID = ""
	s.NewTab(Route{Kind: RouteNew})
	s.restoreUnsentLaunches()
	s.Notify()
}

// AskForHubSwitch shows that a switch the user asked for is on its way. Its end
// goes to the function it returns, which says no if another was asked for since:
// what is on screen is then of that one.
func (s *AppState) AskForHubSwitch() (ended func() bool) {
	s.hubSwitchSeq++
	mine := s.hubSwitchSeq
	s.HubSwitching = true
	s.Touch(DomainConnection)
	return func() bool {
		if mine != s.hubSwitchSeq {
			return false
		}
		s.HubSwitching = false
		s.Touch(DomainConnection)
		return true
	}
}

// RefreshHubs queries s.Hubs.ListHubs and dispatches updates to SavedHubs and to
// what is known of ActiveHub. Safe to call when s.Hubs is nil.
func (s *AppState) RefreshHubs() {
	if s == nil || s.Hubs == nil {
		return
	}
	ctrl, epoch := s.Hubs, s.HubEpoch()
	if s.Window() == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if list, _, err := ctrl.ListHubs(ctx); err == nil {
			s.applyHubList(list, epoch)
		}
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		list, _, err := ctrl.ListHubs(ctx)
		if err != nil {
			return
		}
		s.Dispatch(func() { s.applyHubList(list, epoch) })
	}()
}

// applyHubList takes over a list that was asked for in epoch. It never chooses
// the hub in use: the hub controller does that when it switches, and until then
// what is on screen, and so a tap, is of the last hub.
func (s *AppState) applyHubList(list []HubProfileView, epoch uint64) {
	if epoch != s.HubEpoch() {
		return
	}
	s.SavedHubs = slices.Clone(list)
	for i := range s.SavedHubs {
		hub := &s.SavedHubs[i]
		if hub.Active = hub.ID != "" && hub.ID == s.ActiveHub.ID; hub.Active {
			s.ActiveHub = *hub
		}
	}
	s.Touch(DomainData, DomainConnection)
}

// HubEpoch counts hub switches, so work begun under one hub can tell the
// hub changed before it finished. Safe from any goroutine.
func (s *AppState) HubEpoch() uint64 {
	if s == nil {
		return 0
	}
	return s.hubEpoch.Load()
}

// MachineEntry is one computer running novad, merged from saved hub profiles
// and the active hub's peer host records.
type MachineEntry struct {
	Key         string
	Name        string
	IsLocal     bool
	IsActiveHub bool
	HubID       string
	Hub         *HubProfileView
	HostID      string
	Host        *protocol.Host
	Address     string
	Transport   protocol.HostTransport
	Platform    string
	Arch        string
	Version     string
	Status      protocol.HostStatus
	LatencyMs   int64
	LastError   string
	CanSetHub   bool
}

// NormalizeMachineAddress reduces an address or URL to a lowercase host[:port]
// plus case-preserving path prefix (stripping schemes, credentials, trailing
// /ws, query strings, and fragments) so the same machine matches across hub
// profiles and host records without collapsing distinct daemons behind a
// case-sensitive reverse proxy.
func NormalizeMachineAddress(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	host, path, hasPath := strings.Cut(s, "/")
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if !hasPath {
		return host
	}
	path = strings.TrimRight(path, "/")
	if strings.EqualFold(path, "ws") {
		return host
	}
	if len(path) >= 3 && strings.EqualFold(path[len(path)-3:], "/ws") {
		path = strings.TrimRight(path[:len(path)-3], "/")
	}
	if path == "" {
		return host
	}
	return host + "/" + path
}

// UnifiedMachines lists every machine once: the local machine (desktop only),
// each saved hub, and peer machines registered on the active hub. Sandboxes are
// excluded. The active hub's own host record is the "local" entry in st.Hosts.
func UnifiedMachines(st *AppState) []MachineEntry {
	if st == nil {
		return nil
	}
	remoteActive := st.IsRemoteHub()

	var activeHubHost *protocol.Host
	var peers []*protocol.Host
	for i := range st.Hosts {
		h := &st.Hosts[i]
		switch {
		case h.Kind == protocol.HostKindSandbox || h.Sandbox != nil:
		case h.IsLocal || h.ID == "local" || h.Kind == protocol.HostKindLocal:
			if activeHubHost == nil {
				activeHubHost = h
			}
		case h.Kind == protocol.HostKindMachine || h.Kind == "":
			peers = append(peers, h)
		}
	}
	claimed := make(map[string]bool, len(peers))
	claim := func(match func(*protocol.Host) bool) *protocol.Host {
		for _, h := range peers {
			if !claimed[h.ID] && match(h) {
				claimed[h.ID] = true
				return h
			}
		}
		return nil
	}

	var localHub *HubProfileView
	var remoteHubs []HubProfileView
	for _, hub := range st.SavedHubs {
		if hub.ID == "local" || strings.EqualFold(hub.Kind, "local") {
			if localHub == nil {
				cp := hub
				localHub = &cp
			}
			continue
		}
		remoteHubs = append(remoteHubs, hub)
	}
	if remoteActive && !containsHub(remoteHubs, st.ActiveHub.ID) {
		remoteHubs = append([]HubProfileView{st.ActiveHub}, remoteHubs...)
	}
	if localHub == nil && (st.ActiveHub.ID == "" || strings.EqualFold(st.ActiveHub.Kind, "local")) {
		cp := DefaultLocalHubProfile()
		if st.ActiveHub.ID != "" {
			cp = st.ActiveHub
		}
		localHub = &cp
	}

	out := make([]MachineEntry, 0, 1+len(remoteHubs)+len(peers))
	if localHub != nil {
		e := hubMachineEntry(*localHub, !remoteActive)
		e.Key = "local"
		e.IsLocal = true
		e.Address = ""
		if !remoteActive {
			e.mergeIdentity(activeHubHost)
		} else if localHub.HostID != "" {
			e.mergePeer(claim(func(h *protocol.Host) bool { return h.ID == localHub.HostID }))
		}
		out = append(out, e)
	}
	for _, hub := range remoteHubs {
		e := hubMachineEntry(hub, remoteActive && hub.ID == st.ActiveHub.ID)
		addr := NormalizeMachineAddress(hub.Address)
		e.mergePeer(claim(func(h *protocol.Host) bool {
			if hub.HostID != "" && h.ID != "" && !strings.HasPrefix(h.ID, "host_") {
				return h.ID == hub.HostID
			}
			return addr != "" && addr == NormalizeMachineAddress(firstNonEmptyString(h.HTTPURL, h.Address))
		}))
		if e.IsActiveHub {
			e.mergeIdentity(activeHubHost)
		}
		out = append(out, e)
	}
	for _, h := range peers {
		if claimed[h.ID] {
			continue
		}
		e := MachineEntry{Key: "host:" + h.ID, Name: firstNonEmptyString(h.Name, h.Hostname, h.ID)}
		e.mergePeer(h)
		out = append(out, e)
	}

	for i := range out {
		e := &out[i]
		if e.IsActiveHub {
			e.Status = activeHubStatus(st)
		}
		e.CanSetHub = !e.IsActiveHub && (e.IsLocal || e.HubID != "" || (e.Address != "" && e.Transport != protocol.HostTransportSSH))
	}
	return out
}

func hubMachineEntry(hub HubProfileView, active bool) MachineEntry {
	cp := hub
	return MachineEntry{
		Key:         "hub:" + hub.ID,
		Name:        firstNonEmptyString(hub.Name, hub.Hostname, hub.Address, hub.ID),
		IsActiveHub: active,
		HubID:       hub.ID,
		Hub:         &cp,
		Address:     hub.Address,
		Platform:    hub.Platform,
		Arch:        hub.Arch,
		Version:     hub.Version,
	}
}

// mergeIdentity copies novad identity from the active hub's own host record.
func (e *MachineEntry) mergeIdentity(h *protocol.Host) {
	if h == nil {
		return
	}
	e.Platform = firstNonEmptyString(h.Platform, e.Platform)
	e.Arch = firstNonEmptyString(h.Arch, e.Arch)
	e.Version = firstNonEmptyString(h.Version, e.Version)
	e.Name = firstNonEmptyString(e.Name, h.Hostname)
}

// mergePeer attaches a peer host record registered on the active hub.
func (e *MachineEntry) mergePeer(h *protocol.Host) {
	if h == nil {
		return
	}
	e.HostID = h.ID
	e.Host = h
	e.Status = h.Status
	e.Transport = h.Transport
	e.LatencyMs = h.LatencyMs
	e.LastError = h.LastError
	e.Platform = firstNonEmptyString(h.Platform, e.Platform)
	e.Arch = firstNonEmptyString(h.Arch, e.Arch)
	e.Version = firstNonEmptyString(h.Version, e.Version)
	if addr := firstNonEmptyString(h.HTTPURL, h.Address); addr != "" {
		e.Address = addr
	} else if e.Address == "" && h.SSH != nil {
		e.Address = h.SSH.Target
	}
}

func activeHubStatus(st *AppState) protocol.HostStatus {
	switch {
	case st.HubSwitching || st.Connection == ConnReconnecting:
		return protocol.HostStatusConnecting
	case st.Connection == ConnConnected:
		return protocol.HostStatusOnline
	default:
		return protocol.HostStatusOffline
	}
}

func containsHub(hubs []HubProfileView, id string) bool {
	for _, h := range hubs {
		if h.ID == id {
			return true
		}
	}
	return false
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
