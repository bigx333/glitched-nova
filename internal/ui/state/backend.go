// Package state manages Nova's persistent UI state, window tabs, sidebar
// configuration, recursive binary-split tiling trees, domain caches, realtime
// event projection, and daemon backend abstraction.
//
// Strictly zero transient MyGo ui.* build values are stored in this package.
package state

import (
	"context"
	"errors"
	"time"

	"glitched-nova/internal/protocol"
)

// ErrBackendUnavailable is the error of a call that no hub got, because there is
// no connection to one. Reads in the background may keep quiet about it; what
// the user asked for has failed, as with any other error. Users read its text.
var ErrBackendUnavailable = errors.New("Nova isn’t connected to the hub")

// PinCall returns a Call function bound to the backend's currently active hub
// client so multi-step RPC flows cannot drift onto a newly switched hub.
func PinCall(b Backend) func(context.Context, string, any, any) error {
	if b == nil {
		return func(context.Context, string, any, any) error { return ErrBackendUnavailable }
	}
	if p, ok := b.(interface {
		PinCall() func(context.Context, string, any, any) error
	}); ok {
		return p.PinCall()
	}
	return b.Call
}

// PinHub returns the backend bound to the hub that the UI shows now. A call
// made after a switch to another hub fails instead of going there.
func (s *AppState) PinHub() Backend {
	if s.Backend == nil {
		return BaseBackend{}
	}
	if p, ok := s.Backend.(interface{ PinHub(HubProfileView) Backend }); ok {
		return p.PinHub(s.ActiveHub)
	}
	return s.Backend
}

// Backend abstracts local novad RPC calls so UI packages compile and test
// cleanly against either the real internal/client or an in-memory mock.
type Backend interface {
	// Call invokes an arbitrary daemon RPC method for specialized/extension flows.
	Call(ctx context.Context, method string, params any, result any) error

	// Daemon
	DaemonHealth(ctx context.Context) (protocol.HealthStatus, error)

	// Projects
	ListProjects(ctx context.Context, p protocol.ProjectListParams) (protocol.ProjectListResult, error)
	CreateProject(ctx context.Context, p protocol.ProjectCreateParams) (protocol.Project, error)

	// Threads & Messages
	ListThreads(ctx context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error)
	GetThread(ctx context.Context, id string) (protocol.Thread, error)
	CreateThread(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error)
	UpdateThread(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error)
	DeleteThread(ctx context.Context, p protocol.ThreadDeleteParams) error
	ArchiveThread(ctx context.Context, id string, archive bool) error
	PinThread(ctx context.Context, id string, pinned bool) error
	SettleThread(ctx context.Context, id string, settled bool) error
	MarkThreadRead(ctx context.Context, id string, unread bool) error
	// SawThread tells the hub that the user saw a thread with its answer of then.
	SawThread(ctx context.Context, id string, answeredAt *time.Time) error
	StopThread(ctx context.Context, p protocol.ThreadStopParams) error

	ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error)
	SendMessage(ctx context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error)
	ResolveRequest(ctx context.Context, p protocol.RequestResolveParams) error
	PressReplyAction(ctx context.Context, threadID, actionID string) (*protocol.ReplyActionPressResult, error)

	// Organization
	ListFolders(ctx context.Context) (protocol.FolderListResult, error)
	ListTags(ctx context.Context) (protocol.TagListResult, error)
	ListCaptains(ctx context.Context) (protocol.CaptainListResult, error)

	// Providers & Models
	ListProviders(ctx context.Context) (protocol.ProviderListResult, error)
	CheckCLIUpdates(ctx context.Context, params protocol.ProviderCheckUpdatesParams) (*protocol.ProviderCheckUpdatesResult, error)
	UpdateProviderCLI(ctx context.Context, params protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error)

	// Workspace Domains
	ListIssues(ctx context.Context, p protocol.IssueListParams) (protocol.IssueListResult, error)
	ListPulls(ctx context.Context, p protocol.PRListParams) (protocol.PRListResult, error)
	ListAutomations(ctx context.Context, p protocol.AutomationListParams) (protocol.AutomationListResult, error)
	ListDriveVolumes(ctx context.Context, p protocol.DriveVolumeListParams) (protocol.DriveVolumeListResult, error)
	ListMemory(ctx context.Context, p protocol.MemoryListParams) (protocol.MemoryListResult, error)
	ListSkills(ctx context.Context, p protocol.SkillListParams) (protocol.SkillListResult, error)
	SkillSearch(ctx context.Context, params protocol.SkillSearchParams) (*protocol.SkillSearchResult, error)
	SkillInstall(ctx context.Context, params protocol.SkillInstallParams) (*protocol.SkillInstallResult, error)
	SkillCheckUpdates(ctx context.Context, params protocol.SkillCheckUpdatesParams) (*protocol.SkillCheckUpdatesResult, error)
	SkillUpdate(ctx context.Context, params protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error)
	ListMCPServers(ctx context.Context, p protocol.MCPListParams) (protocol.MCPListResult, error)

	// Generative Visuals
	VisualGet(ctx context.Context, p protocol.VisualGetParams) (*protocol.VisualGetResult, error)
	VisualList(ctx context.Context, p protocol.VisualListParams) (*protocol.VisualListResult, error)
	VisualUpdateState(ctx context.Context, p protocol.VisualUpdateStateParams) (*protocol.VisualUpdateStateResult, error)
	VisualDownload(ctx context.Context, id string, version int) ([]byte, string, error)

	// Settings, Usage, Notifications & Search
	GetSettings(ctx context.Context) (protocol.AppPreferences, error)
	// UpdateSettings saves every preference but WorktreeFolder and
	// SidebarThreadOrder, which are saved alone.
	UpdateSettings(ctx context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error)
	// SetWorktreeFolder saves WorktreeFolder alone. The hub may refuse it.
	SetWorktreeFolder(ctx context.Context, folder string) error
	GetUsageSummary(ctx context.Context, p protocol.UsageSummaryParams) (protocol.UsageSummary, error)
	ListNotifications(ctx context.Context, p protocol.SettingsNotifListParams) (protocol.SettingsNotifListResult, error)
	SearchGlobal(ctx context.Context, p protocol.SearchGlobalParams) (protocol.SearchGlobalResult, error)
}

// LocalHistoryCache is an optional client-side interface implemented by desktop
// and mobile backends to read/write thread history in the client's local SQLite
// cache without network round-trips, and to fetch hub-cached history for
// sleeping VMs without waking them.
type LocalHistoryCache interface {
	LoadCachedMessages(p protocol.MessageListParams) (protocol.MessageListResult, bool)
	FetchHubCachedMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error)
}

// BaseBackend implements Backend with no-op stubs returning ErrBackendUnavailable.
// Embed BaseBackend in test mocks or partial adapters to override only needed methods.
type BaseBackend struct{}

func (BaseBackend) Call(context.Context, string, any, any) error { return ErrBackendUnavailable }
func (BaseBackend) DaemonHealth(context.Context) (protocol.HealthStatus, error) {
	return protocol.HealthStatus{}, ErrBackendUnavailable
}
func (BaseBackend) ListProjects(context.Context, protocol.ProjectListParams) (protocol.ProjectListResult, error) {
	return protocol.ProjectListResult{}, ErrBackendUnavailable
}
func (BaseBackend) CreateProject(context.Context, protocol.ProjectCreateParams) (protocol.Project, error) {
	return protocol.Project{}, ErrBackendUnavailable
}
func (BaseBackend) ListThreads(context.Context, protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	return protocol.ThreadListResult{}, ErrBackendUnavailable
}
func (BaseBackend) GetThread(context.Context, string) (protocol.Thread, error) {
	return protocol.Thread{}, ErrBackendUnavailable
}
func (BaseBackend) CreateThread(context.Context, protocol.ThreadCreateParams) (protocol.Thread, error) {
	return protocol.Thread{}, ErrBackendUnavailable
}
func (BaseBackend) UpdateThread(context.Context, protocol.ThreadUpdateParams) (protocol.Thread, error) {
	return protocol.Thread{}, ErrBackendUnavailable
}
func (BaseBackend) DeleteThread(context.Context, protocol.ThreadDeleteParams) error {
	return ErrBackendUnavailable
}
func (BaseBackend) ArchiveThread(context.Context, string, bool) error  { return ErrBackendUnavailable }
func (BaseBackend) PinThread(context.Context, string, bool) error      { return ErrBackendUnavailable }
func (BaseBackend) SettleThread(context.Context, string, bool) error   { return ErrBackendUnavailable }
func (BaseBackend) MarkThreadRead(context.Context, string, bool) error { return ErrBackendUnavailable }
func (BaseBackend) SawThread(context.Context, string, *time.Time) error { return ErrBackendUnavailable }
func (BaseBackend) StopThread(context.Context, protocol.ThreadStopParams) error {
	return ErrBackendUnavailable
}
func (BaseBackend) ListMessages(context.Context, protocol.MessageListParams) (protocol.MessageListResult, error) {
	return protocol.MessageListResult{}, ErrBackendUnavailable
}
func (BaseBackend) SendMessage(context.Context, protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	return protocol.MessageSendResult{}, ErrBackendUnavailable
}
func (BaseBackend) ResolveRequest(context.Context, protocol.RequestResolveParams) error {
	return ErrBackendUnavailable
}
func (BaseBackend) PressReplyAction(context.Context, string, string) (*protocol.ReplyActionPressResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) ListFolders(context.Context) (protocol.FolderListResult, error) {
	return protocol.FolderListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListTags(context.Context) (protocol.TagListResult, error) {
	return protocol.TagListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListCaptains(context.Context) (protocol.CaptainListResult, error) {
	return protocol.CaptainListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListProviders(context.Context) (protocol.ProviderListResult, error) {
	return protocol.ProviderListResult{}, ErrBackendUnavailable
}
func (BaseBackend) CheckCLIUpdates(context.Context, protocol.ProviderCheckUpdatesParams) (*protocol.ProviderCheckUpdatesResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) UpdateProviderCLI(context.Context, protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) ListIssues(context.Context, protocol.IssueListParams) (protocol.IssueListResult, error) {
	return protocol.IssueListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListPulls(context.Context, protocol.PRListParams) (protocol.PRListResult, error) {
	return protocol.PRListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListAutomations(context.Context, protocol.AutomationListParams) (protocol.AutomationListResult, error) {
	return protocol.AutomationListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListDriveVolumes(context.Context, protocol.DriveVolumeListParams) (protocol.DriveVolumeListResult, error) {
	return protocol.DriveVolumeListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListMemory(context.Context, protocol.MemoryListParams) (protocol.MemoryListResult, error) {
	return protocol.MemoryListResult{}, ErrBackendUnavailable
}
func (BaseBackend) ListSkills(context.Context, protocol.SkillListParams) (protocol.SkillListResult, error) {
	return protocol.SkillListResult{}, ErrBackendUnavailable
}
func (BaseBackend) SkillSearch(context.Context, protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) SkillInstall(context.Context, protocol.SkillInstallParams) (*protocol.SkillInstallResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) SkillCheckUpdates(context.Context, protocol.SkillCheckUpdatesParams) (*protocol.SkillCheckUpdatesResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) SkillUpdate(context.Context, protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) ListMCPServers(context.Context, protocol.MCPListParams) (protocol.MCPListResult, error) {
	return protocol.MCPListResult{}, ErrBackendUnavailable
}
func (BaseBackend) GetSettings(context.Context) (protocol.AppPreferences, error) {
	return protocol.AppPreferences{}, ErrBackendUnavailable
}
func (BaseBackend) UpdateSettings(context.Context, protocol.AppPreferences) (protocol.AppPreferences, error) {
	return protocol.AppPreferences{}, ErrBackendUnavailable
}

func (BaseBackend) SetWorktreeFolder(context.Context, string) error { return ErrBackendUnavailable }
func (BaseBackend) GetUsageSummary(context.Context, protocol.UsageSummaryParams) (protocol.UsageSummary, error) {
	return protocol.UsageSummary{}, ErrBackendUnavailable
}
func (BaseBackend) ListNotifications(context.Context, protocol.SettingsNotifListParams) (protocol.SettingsNotifListResult, error) {
	return protocol.SettingsNotifListResult{}, ErrBackendUnavailable
}
func (BaseBackend) SearchGlobal(context.Context, protocol.SearchGlobalParams) (protocol.SearchGlobalResult, error) {
	return protocol.SearchGlobalResult{}, ErrBackendUnavailable
}
func (BaseBackend) VisualGet(context.Context, protocol.VisualGetParams) (*protocol.VisualGetResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) VisualList(context.Context, protocol.VisualListParams) (*protocol.VisualListResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) VisualUpdateState(context.Context, protocol.VisualUpdateStateParams) (*protocol.VisualUpdateStateResult, error) {
	return nil, ErrBackendUnavailable
}
func (BaseBackend) VisualDownload(context.Context, string, int) ([]byte, string, error) {
	return nil, "", ErrBackendUnavailable
}
