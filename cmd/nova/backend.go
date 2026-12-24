package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// NotifyFunc delivers an optional native OS notification.
type NotifyFunc func(title, subtitle, body, group string)

// clientBackend adapts *client.Client to state.Backend and manages initial
// daemon hydration plus live subscribe.events streaming and CDC refreshes.
type clientBackend struct {
	mu                    sync.RWMutex
	client                *client.Client
	notify                NotifyFunc
	onTraySync            func()
	dispatch              func(func())
	cliUpdateInitialDelay time.Duration
	providerCachePath     string
	activeHubKey          string
	// prefsClient is the client whose preferences have been applied to the
	// UI state. UpdateSettings sends the whole AppPreferences, so it must not
	// run until the state holds this hub's prefs, or it would overwrite them.
	prefsClient *client.Client

	// crewList fetches one Captain's roster; nil uses captain.crewList.
	// Tests swap it to simulate slow or old hosts.
	crewList func(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error)
	// rosterCallTimeout bounds each captain.crewList call (0: default).
	rosterCallTimeout time.Duration
	rosters           *rosterSync
	// refresher is the running event stream's refresher, if any.
	refresher *cdcRefresher
}

var _ state.Backend = (*clientBackend)(nil)

// newClientBackend creates a state.Backend adapter backed by cli (which may be
// nil during startup and attached later via SetClient).
func newClientBackend(cli *client.Client) *clientBackend {
	return &clientBackend{client: cli}
}

// SetClient atomically replaces the underlying RPC client.
func (b *clientBackend) SetClient(cli *client.Client) {
	b.mu.Lock()
	b.client = cli
	b.prefsClient = nil
	b.mu.Unlock()
}

// PinCall captures the currently active *client.Client so an in-flight flow
// (such as Boat OAuth completion) never routes its RPC to a newly swapped hub
// if SetClient runs concurrently.
func (b *clientBackend) PinCall() func(context.Context, string, any, any) error {
	cli := b.Client()
	return func(ctx context.Context, method string, params any, result any) error {
		if cli == nil {
			return fmt.Errorf("not connected to novad")
		}
		return cli.Call(ctx, method, params, result)
	}
}

// markPrefsLoaded records that prefs fetched through cli were applied to the
// UI state. It is ignored if the active client changed since the fetch.
func (b *clientBackend) markPrefsLoaded(cli *client.Client) {
	b.mu.Lock()
	if b.client == cli {
		b.prefsClient = cli
	}
	b.mu.Unlock()
}

func (b *clientBackend) prefsLoaded(cli *client.Client) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return cli != nil && b.prefsClient == cli
}

// retryHydratePrefs retries SettingsGet in the background if initial Hydrate
// missed it so UpdateSettings does not remain gated for the rest of the session.
func (b *clientBackend) retryHydratePrefs(st *state.AppState, cli *client.Client) {
	backoff := time.Second
	for range 5 {
		time.Sleep(backoff)
		if b.Client() != cli || b.prefsLoaded(cli) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		res, err := cli.SettingsGet(ctx)
		cancel()
		if err == nil && res != nil {
			b.dispatchUI(st, func() {
				if b.Client() != cli {
					return
				}
				st.ApplyPreferences(*res)
				b.markPrefsLoaded(cli)
			})
			return
		}
		backoff = min(backoff*2, 16*time.Second)
	}
}

// Client returns the currently attached RPC client (may be nil).
func (b *clientBackend) Client() *client.Client {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.client
}

// SetNotifyFunc registers a desktop notification callback for run completion
// and pending runtime requests.
func (b *clientBackend) SetNotifyFunc(fn NotifyFunc) {
	b.mu.Lock()
	b.notify = fn
	b.mu.Unlock()
}

// SetTraySyncFunc registers a UI-thread callback invoked whenever thread list,
// run status, or pending runtime request state changes.
func (b *clientBackend) SetTraySyncFunc(fn func()) {
	b.mu.Lock()
	b.onTraySync = fn
	b.mu.Unlock()
}

func (b *clientBackend) syncTray() {
	b.mu.RLock()
	fn := b.onTraySync
	b.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// SetDispatcher overrides UI-thread marshaling (used by headless ui.NewTester
// tests to drain background updates onto the test goroutine without races).
func (b *clientBackend) SetDispatcher(fn func(func())) {
	b.mu.Lock()
	b.dispatch = fn
	b.mu.Unlock()
}

// SetProviderCachePath sets the on-disk per-hub provider/model cache file path.
func (b *clientBackend) SetProviderCachePath(path string) {
	b.mu.Lock()
	b.providerCachePath = strings.TrimSpace(path)
	b.mu.Unlock()
}

// ProviderCachePath returns the configured on-disk provider cache file path.
func (b *clientBackend) ProviderCachePath() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.providerCachePath
}

// SetActiveHubKey records the active hub identifier used to key cached providers.
func (b *clientBackend) SetActiveHubKey(hubKey string) {
	b.mu.Lock()
	b.activeHubKey = strings.TrimSpace(hubKey)
	b.mu.Unlock()
}

// HydrateCachedProviders loads cached providers for hubKey (or the active hub
// key when hubKey is empty) from disk and applies them onto st so Frame 1
// displays models immediately with ProvidersLoaded == true.
func (b *clientBackend) HydrateCachedProviders(st *state.AppState, hubKey string) bool {
	if b == nil || st == nil {
		return false
	}
	b.mu.Lock()
	path := b.providerCachePath
	if k := strings.TrimSpace(hubKey); k != "" {
		b.activeHubKey = k
		hubKey = k
	} else {
		hubKey = b.activeHubKey
	}
	b.mu.Unlock()
	if path == "" {
		return false
	}
	cached, ok := client.LoadProviderCache(path, hubKey)
	if !ok || len(cached) == 0 {
		return false
	}
	b.dispatchUI(st, func() {
		st.SetProviders(cached)
	})
	return true
}

func (b *clientBackend) saveProviderCache(providers []protocol.ProviderInfo) {
	if b == nil || len(providers) == 0 {
		return
	}
	b.mu.RLock()
	path := b.providerCachePath
	hubKey := b.activeHubKey
	b.mu.RUnlock()
	if path == "" {
		return
	}
	_ = client.SaveProviderCache(path, hubKey, providers)
}

func (b *clientBackend) dispatchUI(st *state.AppState, fn func()) {
	if fn == nil {
		return
	}
	b.mu.RLock()
	custom := b.dispatch
	b.mu.RUnlock()
	if custom != nil {
		custom(fn)
		return
	}
	if st != nil {
		st.Dispatch(fn)
		return
	}
	fn()
}

func (b *clientBackend) notifyUser(title, subtitle, body, group string) {
	b.mu.RLock()
	fn := b.notify
	b.mu.RUnlock()
	if fn != nil {
		fn(title, subtitle, body, group)
	}
}

func (b *clientBackend) ready() (*client.Client, error) {
	if b == nil {
		return nil, state.ErrBackendUnavailable
	}
	b.mu.RLock()
	cli := b.client
	b.mu.RUnlock()
	if cli == nil {
		return nil, state.ErrBackendUnavailable
	}
	return cli, nil
}

// --- state.Backend implementation ---

func (b *clientBackend) Call(ctx context.Context, method string, params any, result any) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	return cli.Call(ctx, method, params, result)
}

func (b *clientBackend) DaemonHealth(ctx context.Context) (protocol.HealthStatus, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.HealthStatus{}, err
	}
	res, err := cli.DaemonHealth(ctx)
	if err != nil || res == nil {
		return protocol.HealthStatus{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListProjects(ctx context.Context, p protocol.ProjectListParams) (protocol.ProjectListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.ProjectListResult{}, err
	}
	res, err := cli.ProjectList(ctx, p)
	if err != nil || res == nil {
		return protocol.ProjectListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) CreateProject(ctx context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.Project{}, err
	}
	res, err := cli.ProjectCreate(ctx, p)
	if err != nil || res == nil {
		return protocol.Project{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListThreads(ctx context.Context, p protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.ThreadListResult{}, err
	}
	res, err := cli.ThreadList(ctx, p)
	if err != nil || res == nil {
		return protocol.ThreadListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) PressReplyAction(ctx context.Context, threadID, actionID string) (*protocol.ReplyActionPressResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.ReplyActionPress(ctx, protocol.ReplyActionPressParams{ThreadID: threadID, ActionID: actionID})
}

func (b *clientBackend) GetThread(ctx context.Context, id string) (protocol.Thread, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.Thread{}, err
	}
	res, err := cli.ThreadGet(ctx, id)
	if err != nil || res == nil {
		return protocol.Thread{}, err
	}
	return *res, nil
}

func (b *clientBackend) CreateThread(ctx context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.Thread{}, err
	}
	res, err := cli.ThreadCreate(ctx, p)
	if err != nil || res == nil {
		return protocol.Thread{}, err
	}
	return *res, nil
}

func (b *clientBackend) UpdateThread(ctx context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.Thread{}, err
	}
	res, err := cli.ThreadUpdate(ctx, p)
	if err != nil || res == nil {
		return protocol.Thread{}, err
	}
	return *res, nil
}

func (b *clientBackend) DeleteThread(ctx context.Context, id string) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.ThreadDelete(ctx, id)
	return err
}

func (b *clientBackend) ArchiveThread(ctx context.Context, id string, archive bool) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: archive})
	return err
}

func (b *clientBackend) PinThread(ctx context.Context, id string, pinned bool) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.ThreadPin(ctx, protocol.ThreadToggleParams{ID: id, Value: pinned})
	return err
}

func (b *clientBackend) SettleThread(ctx context.Context, id string, settled bool) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.ThreadSettle(ctx, protocol.ThreadToggleParams{ID: id, Value: settled})
	return err
}

func (b *clientBackend) MarkThreadRead(ctx context.Context, id string, unread bool) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.ThreadMarkRead(ctx, protocol.ThreadMarkReadParams{ID: id, Unread: unread})
	return err
}

func (b *clientBackend) StopThread(ctx context.Context, p protocol.ThreadStopParams) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.ThreadStop(ctx, p)
	return err
}

func (b *clientBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.MessageListResult{}, err
	}
	res, err := cli.MessageList(ctx, p)
	if err != nil || res == nil {
		return protocol.MessageListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) SendMessage(ctx context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	res, err := cli.MessageSend(ctx, p)
	if err != nil || res == nil {
		return protocol.MessageSendResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ResolveRequest(ctx context.Context, p protocol.RequestResolveParams) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	_, err = cli.RequestResolve(ctx, p)
	return err
}

func (b *clientBackend) ListFolders(ctx context.Context) (protocol.FolderListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.FolderListResult{}, err
	}
	res, err := cli.FolderList(ctx)
	if err != nil || res == nil {
		return protocol.FolderListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListTags(ctx context.Context) (protocol.TagListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.TagListResult{}, err
	}
	res, err := cli.TagList(ctx)
	if err != nil || res == nil {
		return protocol.TagListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListCaptains(ctx context.Context) (protocol.CaptainListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.CaptainListResult{}, err
	}
	res, err := cli.CaptainList(ctx)
	if err != nil || res == nil {
		return protocol.CaptainListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListProviders(ctx context.Context) (protocol.ProviderListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.ProviderListResult{}, err
	}
	res, err := cli.ProviderList(ctx)
	if err != nil || res == nil {
		return protocol.ProviderListResult{}, err
	}
	if len(res.Providers) > 0 {
		b.saveProviderCache(res.Providers)
	}
	return *res, nil
}

func (b *clientBackend) CheckCLIUpdates(ctx context.Context, params protocol.ProviderCheckUpdatesParams) (*protocol.ProviderCheckUpdatesResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.CheckCLIUpdates(ctx, params)
}

func (b *clientBackend) UpdateProviderCLI(ctx context.Context, params protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.UpdateProviderCLI(ctx, params)
}

func (b *clientBackend) ListIssues(ctx context.Context, p protocol.IssueListParams) (protocol.IssueListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.IssueListResult{}, err
	}
	res, err := cli.IssueList(ctx, p)
	if err != nil || res == nil {
		return protocol.IssueListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListPulls(ctx context.Context, p protocol.PRListParams) (protocol.PRListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.PRListResult{}, err
	}
	res, err := cli.PRList(ctx, p)
	if err != nil || res == nil {
		return protocol.PRListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListAutomations(ctx context.Context, p protocol.AutomationListParams) (protocol.AutomationListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.AutomationListResult{}, err
	}
	res, err := cli.AutomationList(ctx, p)
	if err != nil || res == nil {
		return protocol.AutomationListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListDriveVolumes(ctx context.Context, p protocol.DriveVolumeListParams) (protocol.DriveVolumeListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.DriveVolumeListResult{}, err
	}
	res, err := cli.DriveVolumeList(ctx, p)
	if err != nil || res == nil {
		return protocol.DriveVolumeListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListMemory(ctx context.Context, p protocol.MemoryListParams) (protocol.MemoryListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.MemoryListResult{}, err
	}
	res, err := cli.MemoryList(ctx, p)
	if err != nil || res == nil {
		return protocol.MemoryListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListSkills(ctx context.Context, p protocol.SkillListParams) (protocol.SkillListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.SkillListResult{}, err
	}
	res, err := cli.SkillList(ctx, p)
	if err != nil || res == nil {
		return protocol.SkillListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) SkillSearch(ctx context.Context, params protocol.SkillSearchParams) (*protocol.SkillSearchResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.SkillSearch(ctx, params)
}

func (b *clientBackend) SkillInstall(ctx context.Context, params protocol.SkillInstallParams) (*protocol.SkillInstallResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.SkillInstall(ctx, params)
}

func (b *clientBackend) SkillCheckUpdates(ctx context.Context, params protocol.SkillCheckUpdatesParams) (*protocol.SkillCheckUpdatesResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.SkillCheckUpdates(ctx, params)
}

func (b *clientBackend) SkillUpdate(ctx context.Context, params protocol.SkillUpdateParams) (*protocol.SkillUpdateResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.SkillUpdate(ctx, params)
}

func (b *clientBackend) ListMCPServers(ctx context.Context, p protocol.MCPListParams) (protocol.MCPListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.MCPListResult{}, err
	}
	res, err := cli.MCPList(ctx, p)
	if err != nil || res == nil {
		return protocol.MCPListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) VisualGet(ctx context.Context, p protocol.VisualGetParams) (*protocol.VisualGetResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.VisualGet(ctx, p)
}

func (b *clientBackend) VisualList(ctx context.Context, p protocol.VisualListParams) (*protocol.VisualListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.VisualList(ctx, p)
}

func (b *clientBackend) VisualUpdateState(ctx context.Context, p protocol.VisualUpdateStateParams) (*protocol.VisualUpdateStateResult, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	return cli.VisualUpdateState(ctx, p)
}

func (b *clientBackend) VisualDownload(ctx context.Context, id string, version int) ([]byte, string, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, "", err
	}
	return cli.VisualDownload(ctx, id, version)
}

func (b *clientBackend) GetSettings(ctx context.Context) (protocol.AppPreferences, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.AppPreferences{}, err
	}
	res, err := cli.SettingsGet(ctx)
	if err != nil || res == nil {
		return protocol.AppPreferences{}, err
	}
	b.markPrefsLoaded(cli)
	return *res, nil
}

func (b *clientBackend) UpdateSettings(ctx context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.AppPreferences{}, err
	}
	if !b.prefsLoaded(cli) {
		log.Printf("nova: skipping settings update: hub preferences not loaded yet")
		return prefs, nil
	}
	raw, err := json.Marshal(prefs)
	if err != nil {
		return protocol.AppPreferences{}, fmt.Errorf("marshal preferences: %w", err)
	}
	res, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: raw})
	if err != nil || res == nil {
		return protocol.AppPreferences{}, err
	}
	return *res, nil
}

func (b *clientBackend) GetUsageSummary(ctx context.Context, p protocol.UsageSummaryParams) (protocol.UsageSummary, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.UsageSummary{}, err
	}
	res, err := cli.UsageSummary(ctx, p)
	if err != nil || res == nil {
		return protocol.UsageSummary{}, err
	}
	return *res, nil
}

func (b *clientBackend) ListNotifications(ctx context.Context, p protocol.SettingsNotifListParams) (protocol.SettingsNotifListResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.SettingsNotifListResult{}, err
	}
	res, err := cli.SettingsNotificationList(ctx, p)
	if err != nil || res == nil {
		return protocol.SettingsNotifListResult{}, err
	}
	return *res, nil
}

func (b *clientBackend) SearchGlobal(ctx context.Context, p protocol.SearchGlobalParams) (protocol.SearchGlobalResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.SearchGlobalResult{}, err
	}
	res, err := cli.SearchGlobal(ctx, p)
	if err != nil || res == nil {
		return protocol.SearchGlobalResult{}, err
	}
	return *res, nil
}

// UploadAttachment uploads binary file bytes to novad's POST /api/attachments endpoint.
func (b *clientBackend) UploadAttachment(ctx context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.Attachment{}, err
	}
	res, err := cli.UploadAttachment(ctx, threadID, filename, mimeType, bytes.NewReader(data))
	if err != nil || res == nil {
		return protocol.Attachment{}, err
	}
	return *res, nil
}

func (b *clientBackend) DownloadArtifact(ctx context.Context, threadID, digest string) ([]byte, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	body, _, err := cli.DownloadArtifact(ctx, threadID, digest)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return readAttachmentBody(body, protocol.MaxRecordingBytes)
}

// DownloadAttachment fetches attachment bytes from novad's GET /api/attachments/{id}.
func (b *clientBackend) DownloadAttachment(ctx context.Context, attachmentID string) ([]byte, error) {
	cli, err := b.ready()
	if err != nil {
		return nil, err
	}
	body, _, err := cli.DownloadAttachment(ctx, attachmentID)
	if err != nil {
		return nil, classifyAttachmentDownloadErr(err)
	}
	defer body.Close()
	return readAttachmentBody(body, protocol.MaxAttachmentBytes)
}

// readAttachmentBody reads r whole, failing rather than truncating past max bytes.
func readAttachmentBody(r io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%w: over %d bytes", protocol.ErrAttachmentTooLarge, max)
	}
	return data, nil
}

// classifyAttachmentDownloadErr marks hub refusals that retrying won't fix
// as protocol.ErrAttachmentUnavailable: a 4xx other than a timeout, a rate
// limit, or an auth failure (401/403), which a re-login or token refresh can
// clear.
func classifyAttachmentDownloadErr(err error) error {
	var httpErr *client.HubHTTPError
	if !errors.As(err, &httpErr) {
		return err
	}
	switch code := httpErr.StatusCode; {
	case code == http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %w", protocol.ErrAttachmentTooLarge, err)
	case code == http.StatusRequestTimeout, code == http.StatusTooManyRequests,
		code == http.StatusUnauthorized, code == http.StatusForbidden:
		return err
	case code >= 400 && code < 500:
		return fmt.Errorf("%w: %w", protocol.ErrAttachmentUnavailable, err)
	}
	return err
}

// --- Hydration ---

type hydrateSnapshot struct {
	projects            []protocol.Project
	hasProjects         bool
	worktrees           []protocol.Worktree
	hasWorktrees        bool
	threads             []protocol.Thread
	hasThreads          bool
	subagents           []protocol.Thread
	hasSubagents        bool
	folders             []protocol.Folder
	hasFolders          bool
	tags                []protocol.Tag
	hasTags             bool
	captains            []protocol.Thread
	hasCaptains         bool
	rosterTargets       []rosterTarget
	captainsEpoch       uint64
	issues              []protocol.Issue
	hasIssues           bool
	issueStates         []protocol.IssueState
	hasStates           bool
	issueLabels         []protocol.IssueLabel
	hasLabels           bool
	automations         []protocol.Automation
	hasAuto             bool
	driveVolumes        []protocol.DriveVolume
	hasDrive            bool
	memoryTopics        []protocol.MemoryTopic
	hasMemory           bool
	skills              []protocol.Skill
	hasSkills           bool
	mcpServers          []protocol.MCPServer
	hasMCP              bool
	providers           []protocol.ProviderInfo
	hasProviders        bool
	customThemes        []protocol.CustomTheme
	hasThemes           bool
	prefs               *protocol.AppPreferences
	daemonInfo          *protocol.DaemonInfo
	usage               *protocol.UsageSummary
	poolStatus          *protocol.PoolStatus
	notifications       []protocol.NotificationItem
	hasNotifs           bool
	pendingReqs         []protocol.RuntimeRequest
	hasReqs             bool
	reqsToken           uint64
	reqsGen             uint64
	reqsFailedHosts     []string
	hosts               []protocol.Host
	hasHosts            bool
	sandboxProviders    []protocol.SandboxProviderInfo
	hasSandboxProviders bool
	sandboxes           []protocol.SandboxInstance
	hasSandboxes        bool
}

// Hydrate loads the initial daemon state across all Nova domains concurrently
// and applies the snapshot onto st on the UI thread via st.Dispatch.
// subagentListParams lists the subagents the sidebar nests under their
// parent threads; the top-level thread list leaves them out.
var subagentListParams = protocol.ThreadListParams{Kind: protocol.ThreadKindSubagent, IncludeSubagent: true, Limit: 500}

func (b *clientBackend) Hydrate(ctx context.Context, st *state.AppState) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	b.dispatchUI(st, func() {
		if !st.ProvidersLoaded {
			st.ProvidersLoading = true
		}
	})

	var (
		mu       sync.Mutex
		snap     hydrateSnapshot
		coreErrs []error
		wg       sync.WaitGroup
	)

	fetch := func(core bool, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(reqCtx); err != nil && core {
				mu.Lock()
				coreErrs = append(coreErrs, err)
				mu.Unlock()
			}
		}()
	}

	fetch(true, func(c context.Context) error {
		res, err := cli.ProjectList(c, protocol.ProjectListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.projects = res.Projects
		snap.hasProjects = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.WorktreeList(c, protocol.WorktreeListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.worktrees = res.Worktrees
		snap.hasWorktrees = true
		mu.Unlock()
		return nil
	})

	fetch(true, func(c context.Context) error {
		res, err := cli.ThreadList(c, protocol.ThreadListParams{Limit: 500})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.threads = res.Threads
		snap.hasThreads = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.ThreadList(c, subagentListParams)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.subagents = res.Threads
		snap.hasSubagents = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.FolderList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.folders = res.Folders
		snap.hasFolders = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.TagList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.tags = res.Tags
		snap.hasTags = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		epoch := st.HubEpoch()
		res, err := cli.CaptainList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.captains = res.Captains
		// Copied before the list reaches the UI, which edits it in place.
		snap.rosterTargets = rosterTargets(res.Captains)
		snap.captainsEpoch = epoch
		snap.hasCaptains = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.IssueList(c, protocol.IssueListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.issues = res.Issues
		snap.hasIssues = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.IssueStateList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.issueStates = res.States
		snap.hasStates = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.IssueLabelList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.issueLabels = res.Labels
		snap.hasLabels = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.AutomationList(c, protocol.AutomationListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.automations = res.Automations
		snap.hasAuto = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.DriveVolumeList(c, protocol.DriveVolumeListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.driveVolumes = res.Volumes
		snap.hasDrive = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.MemoryList(c, protocol.MemoryListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.memoryTopics = res.Topics
		snap.hasMemory = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.SkillList(c, protocol.SkillListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.skills = res.Skills
		snap.hasSkills = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.MCPList(c, protocol.MCPListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.mcpServers = res.Servers
		snap.hasMCP = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.ProviderList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.providers = res.Providers
		snap.hasProviders = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.SettingsThemeList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.customThemes = res.Themes
		snap.hasThemes = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.SettingsGet(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.prefs = res
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.DaemonInfo(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.daemonInfo = res
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		from := time.Now().UTC().AddDate(0, 0, -30)
		to := time.Now().UTC()
		res, err := cli.UsageSummary(c, protocol.UsageSummaryParams{From: &from, To: &to})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.usage = res
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.PoolStatus(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.poolStatus = res
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.SettingsNotificationList(c, protocol.SettingsNotifListParams{Limit: 100})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.notifications = res.Notifications
		snap.hasNotifs = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		// Changes after this point are newer than the snapshot.
		token, gen := st.RequestsSeq(), st.NextRequestSnapshotGen()
		res, err := cli.RequestList(c, protocol.RequestListParams{Status: protocol.RequestStatusPending})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.pendingReqs = res.Requests
		snap.reqsToken = token
		snap.reqsGen = gen
		snap.reqsFailedHosts = res.FailedHostIDs
		snap.hasReqs = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.HostList(c, protocol.HostListParams{IncludeDisabled: true})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.hosts = res.Hosts
		snap.hasHosts = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.SandboxProviders(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.sandboxProviders = res.Providers
		snap.hasSandboxProviders = true
		mu.Unlock()
		return nil
	})

	fetch(false, func(c context.Context) error {
		res, err := cli.SandboxList(c, protocol.SandboxListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.sandboxes = res.Sandboxes
		snap.hasSandboxes = true
		mu.Unlock()
		return nil
	})

	wg.Wait()

	if len(coreErrs) > 0 && !snap.hasProjects && !snap.hasThreads {
		return errors.Join(coreErrs...)
	}

	if snap.hasProviders && len(snap.providers) > 0 {
		b.saveProviderCache(snap.providers)
	}

	b.dispatchUI(st, func() {
		if snap.hasProjects {
			st.Projects = snap.projects
		}
		if snap.hasWorktrees {
			st.Worktrees = snap.worktrees
		}
		if snap.hasSubagents {
			st.Subagents = snap.subagents
		}
		if snap.hasThreads {
			st.Threads = snap.threads
			st.ThreadsSeq++
			syncOpenTabTitles(st)
		}
		if snap.hasFolders {
			st.Folders = snap.folders
		}
		if snap.hasTags {
			st.Tags = snap.tags
		}
		if snap.hasCaptains {
			st.Captains = snap.captains
		}
		if snap.hasIssues {
			st.Issues = snap.issues
		}
		if snap.hasStates {
			st.IssueStates = snap.issueStates
		}
		if snap.hasLabels {
			st.IssueLabels = snap.issueLabels
		}
		if snap.hasAuto {
			st.Automations = snap.automations
		}
		if snap.hasDrive {
			st.DriveVolumes = snap.driveVolumes
		}
		if snap.hasMemory {
			st.MemoryTopics = snap.memoryTopics
		}
		if snap.hasSkills {
			st.Skills = snap.skills
		}
		if snap.hasMCP {
			st.MCPServers = snap.mcpServers
		}
		if snap.hasProviders {
			st.SetProviders(snap.providers)
		} else {
			st.ProvidersLoading = false
		}
		// Reload subscription usage on every connect: deltas keep it current
		// while connected, and this catches the ones missed while offline.
		st.ReloadRateLimits(time.Now())
		if snap.hasThemes {
			st.CustomThemes = snap.customThemes
		}
		if snap.prefs != nil {
			st.ApplyPreferences(*snap.prefs)
			b.markPrefsLoaded(cli)
		} else {
			go b.retryHydratePrefs(st, cli)
		}
		if snap.daemonInfo != nil {
			info := *snap.daemonInfo
			st.DaemonInfo = &info
		}
		if snap.poolStatus != nil {
			st.SetPoolStatus(snap.poolStatus)
		}
		if snap.usage != nil {
			u := *snap.usage
			st.Usage = &u
		}
		if snap.hasNotifs {
			st.SyncNotifications(snap.notifications, false)
		}
		if snap.hasHosts {
			st.Hosts = snap.hosts
		}
		if snap.hasSandboxProviders {
			st.SandboxProviders = snap.sandboxProviders
		}
		if snap.hasSandboxes {
			st.Sandboxes = snap.sandboxes
		}
		if snap.hasReqs {
			st.ApplyPendingRequestSnapshot(snap.pendingReqs, snap.reqsFailedHosts, snap.reqsToken, snap.reqsGen)
		}
		if snap.hasThreads || snap.hasCaptains || snap.hasReqs {
			b.syncTray()
		}
	})
	b.dispatchUI(st, st.RestorePendingThreads)
	// This snapshot may be older than events already applied, and a reconnect
	// can run two hydrations at once. Read the threads again after it.
	b.refreshThreads()
	// Rosters follow in their own dispatch so a slow host never delays the
	// first paint.
	// A (re)connect hydrate also forgets back-offs: the host may be back or
	// upgraded.
	if snap.hasCaptains {
		rs := b.rosterSyncFor(st)
		rs.resetBackoffs()
		rs.trigger(snap.rosterTargets, snap.captainsEpoch)
	}

	return nil
}

// listCrew loads one Captain's crew roster (captain.crewList), which carries
// kind=subagent crew that thread.list leaves out.
func (b *clientBackend) listCrew(ctx context.Context, cli *client.Client, captainID string) ([]protocol.Thread, error) {
	if b.crewList != nil {
		return b.crewList(ctx, cli, captainID)
	}
	res, err := cli.CaptainCrewList(ctx, captainID)
	if err != nil {
		return nil, err
	}
	return res.Threads, nil
}

// --- Realtime event stream + CDC targeted refresher ---

// RunEventStream subscribes to subscribe.events with reconnect awareness,
// forwards every protocol.RealtimeEvent into st.ApplyRealtimeEvent on the UI
// thread, triggers targeted refreshes on CDC HintEvents, and plays completion/
// attention audio cues and optional OS notifications.
func (b *clientBackend) RunEventStream(ctx context.Context, st *state.AppState, soundPlayer *theme.SoundPlayer) error {
	if st == nil {
		return errors.New("app state is required")
	}

	refresher := newCDCRefresher(ctx, b, st)
	defer refresher.stop()
	b.mu.Lock()
	b.refresher = refresher
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		if b.refresher == refresher {
			b.refresher = nil
		}
		b.mu.Unlock()
	}()

	var (
		lastSeq                int64
		needsRehydrate         bool
		initialCLICheckStarted bool
		bgWG                   sync.WaitGroup
	)
	defer bgWG.Wait()

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		cli, err := b.ready()
		if err != nil {
			if !sleepCtx(ctx, 200*time.Millisecond) {
				return ctx.Err()
			}
			continue
		}

		if cli.State() != client.StateConnected {
			if !sleepCtx(ctx, 200*time.Millisecond) {
				return ctx.Err()
			}
			continue
		}

		if !initialCLICheckStarted {
			initialCLICheckStarted = true
			bgWG.Add(1)
			go func() {
				defer bgWG.Done()
				b.runInitialCLIUpdateCheck(ctx, st)
			}()
		}

		if needsRehydrate {
			_ = b.Hydrate(ctx, st)
			needsRehydrate = false
		}

		stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
			AfterSeq: lastSeq,
		})
		if err != nil {
			if errors.Is(err, client.ErrClientClosed) {
				return err
			}
			needsRehydrate = true
			if !sleepCtx(ctx, 300*time.Millisecond) {
				return ctx.Err()
			}
			continue
		}

		// AfterSeq replays only the hub's own events. Threads on sandboxes and
		// other hosts have none, so a run that ended since the last snapshot
		// would look active forever. Read again now that events are flowing.
		b.refreshThreads()
		refresher.enqueue(protocol.HintEvent{Table: protocol.TableLaunches, Op: protocol.HintUpdate})
		b.dispatchUI(st, st.NoteEventStreamStarted)

		for {
			var ev protocol.RealtimeEvent
			ok, err := stream.NextContext(ctx, &ev)
			if err != nil {
				_ = stream.Cancel()
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if errors.Is(err, client.ErrClientClosed) {
					return err
				}
				needsRehydrate = true
				break
			}
			if !ok {
				_ = stream.Cancel()
				needsRehydrate = true
				break
			}

			if ev.Hint != nil && ev.Hint.Seq > lastSeq {
				lastSeq = ev.Hint.Seq
			}
			if ev.Delta != nil && ev.Delta.Seq > lastSeq {
				lastSeq = ev.Delta.Seq
			}

			evCopy := ev
			b.dispatchUI(st, func() {
				st.ApplyRealtimeEvent(evCopy)
				b.handleSideEffectsOnUI(st, evCopy, soundPlayer)
			})

			if ev.Type == protocol.RealtimeHint && ev.Hint != nil {
				refresher.enqueue(*ev.Hint)
			} else if ev.Type == protocol.RealtimeDelta && ev.Delta != nil {
				switch ev.Delta.Kind {
				case protocol.DeltaLaunch:
					// The record has the thread as it was created.
					if ev.Delta.Launch != nil && ev.Delta.Launch.Status == protocol.LaunchDone {
						b.refreshThreads()
					}
				case protocol.DeltaRunEnd:
					refresher.enqueue(protocol.HintEvent{
						Table:  protocol.TableThreads,
						Op:     protocol.HintUpdate,
						Scopes: protocol.HintScopes{ThreadID: ev.Delta.ThreadID},
					})
					if ev.Delta.ThreadID != "" {
						refresher.enqueue(protocol.HintEvent{
							Table:  protocol.TableMessages,
							Op:     protocol.HintUpdate,
							Scopes: protocol.HintScopes{ThreadID: ev.Delta.ThreadID},
						})
					}
					refresher.enqueue(protocol.HintEvent{
						Table: protocol.TableUsage,
						Op:    protocol.HintUpdate,
					})
				case protocol.DeltaRuntimeRequest:
					if ev.Delta.ThreadID != "" {
						refresher.enqueue(protocol.HintEvent{
							Table:  protocol.TableRuntimeRequests,
							Op:     protocol.HintUpdate,
							Scopes: protocol.HintScopes{ThreadID: ev.Delta.ThreadID},
						})
					}
				}
			}
		}

		if !sleepCtx(ctx, 250*time.Millisecond) {
			return ctx.Err()
		}
	}
}

// handleSideEffectsOnUI runs on the UI thread immediately after st.ApplyRealtimeEvent.
func (b *clientBackend) handleSideEffectsOnUI(st *state.AppState, ev protocol.RealtimeEvent, soundPlayer *theme.SoundPlayer) {
	if ev.Type != protocol.RealtimeDelta || ev.Delta == nil {
		return
	}
	d := ev.Delta
	switch d.Kind {
	case protocol.DeltaRunStart:
		b.syncTray()

	case protocol.DeltaRunEnd:
		b.syncTray()
		if d.RunEnd == nil {
			return
		}
		// st.ApplyRealtimeEvent already plays st.Sound on RunStatusCompleted.
		// Play via soundPlayer only if st.Sound is nil (avoid double sound).
		if d.RunEnd.Status == protocol.RunStatusCompleted && st.Sound == nil && soundPlayer != nil && st.Preferences.CompletionSound != "" {
			soundPlayer.Play(st.Preferences.CompletionSound)
		}
		if st.Preferences.SystemNotifications {
			title := "Turn completed"
			body := "Your agent finished its run."
			if d.RunEnd.Status == protocol.RunStatusFailed {
				title = "Run failed"
				if d.RunEnd.Error != "" {
					body = d.RunEnd.Error
				}
			}
			subtitle := ""
			if th, ok := st.FindThread(d.ThreadID); ok && th.Title != "" {
				subtitle = th.Title
			}
			if d.RunEnd.Status == protocol.RunStatusCompleted || d.RunEnd.Status == protocol.RunStatusFailed {
				b.notifyUser(title, subtitle, body, "nova.run."+d.ThreadID)
			}
		}

	case protocol.DeltaRuntimeRequest:
		b.syncTray()
		if d.RuntimeRequest == nil {
			return
		}
		req := d.RuntimeRequest.Request
		if req.Status != protocol.RequestStatusPending {
			return
		}
		player := soundPlayer
		if player == nil {
			player = st.Sound
		}
		if player != nil && st.Preferences.CompletionSound != "" {
			player.Play("knock")
		}
		if st.Preferences.SystemNotifications {
			subtitle := req.Title
			if subtitle == "" {
				subtitle = "Action required"
			}
			body := req.Description
			if body == "" {
				body = fmt.Sprintf("Thread needs your %s response.", req.Kind)
			}
			b.notifyUser("Nova needs your input", subtitle, body, "nova.req."+req.ID)
		}

	case protocol.EventCLIUpdatesAvailable:
		// Already projected into st.ApplyCLIUpdates(..., true) by st.ApplyRealtimeEvent on the UI thread.
	}
}

const defaultInitialCLIUpdateDelay = 2 * time.Second

func (b *clientBackend) shouldCheckCLIUpdates(ctx context.Context, st *state.AppState) bool {
	if st == nil {
		return false
	}
	ch := make(chan bool, 1)
	b.dispatchUI(st, func() {
		ch <- st.Preferences.CheckCLIUpdatesEnabled()
	})
	select {
	case enabled := <-ch:
		return enabled
	case <-ctx.Done():
		return false
	}
}

// runInitialCLIUpdateCheck triggers one non-forced provider.checkUpdates call
// shortly after connecting to a hub when Preferences.CheckCLIUpdatesEnabled()
// is true, so desktop and mobile clients learn about outdated CLIs across
// connected servers without blocking initial hydration.
func (b *clientBackend) runInitialCLIUpdateCheck(ctx context.Context, st *state.AppState) {
	if st == nil {
		return
	}
	b.mu.RLock()
	delay := b.cliUpdateInitialDelay
	b.mu.RUnlock()
	if delay < 0 {
		return
	}
	if delay == 0 {
		delay = defaultInitialCLIUpdateDelay
	}
	if !sleepCtx(ctx, delay) {
		return
	}
	if !b.shouldCheckCLIUpdates(ctx, st) {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	res, err := b.CheckCLIUpdates(checkCtx, protocol.ProviderCheckUpdatesParams{})
	if err != nil || res == nil || ctx.Err() != nil {
		return
	}
	updates := res.Updates
	b.dispatchUI(st, func() {
		if !st.Preferences.CheckCLIUpdatesEnabled() {
			return
		}
		st.ApplyCLIUpdates(updates, true)
	})
}

// --- Debounced CDC Refresher ---

type cdcRefresher struct {
	ctx     context.Context
	cancel  context.CancelFunc
	backend *clientBackend
	state   *state.AppState

	mu      sync.Mutex
	pending map[string]protocol.HintEvent
	wakeCh  chan struct{}
	wg      sync.WaitGroup
}

func newCDCRefresher(parent context.Context, b *clientBackend, st *state.AppState) *cdcRefresher {
	ctx, cancel := context.WithCancel(parent)
	r := &cdcRefresher{
		ctx:     ctx,
		cancel:  cancel,
		backend: b,
		state:   st,
		pending: make(map[string]protocol.HintEvent),
		wakeCh:  make(chan struct{}, 1),
	}
	r.wg.Add(1)
	go r.loop()
	return r
}

// refreshThreads reloads the thread lists through the running event stream's
// refresher. It does nothing when no stream is running.
func (b *clientBackend) refreshThreads() {
	b.mu.RLock()
	r := b.refresher
	b.mu.RUnlock()
	if r != nil {
		r.enqueue(protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate})
	}
}

func (r *cdcRefresher) stop() {
	r.cancel()
	r.wg.Wait()
}

func (r *cdcRefresher) enqueue(h protocol.HintEvent) {
	if h.Table == "" {
		return
	}
	key := h.Table
	if key == protocol.TableRuns {
		// Both refresh threads + Captains (+ rosters); one pass covers both.
		key = protocol.TableThreads
	}
	if h.Scopes.ThreadID != "" && (h.Table == protocol.TableMessages || h.Table == protocol.TableTurnItems || h.Table == protocol.TableReplyActions || h.Table == protocol.TableRuntimeRequests || h.Table == protocol.TableQueuedMessages || h.Table == protocol.TableVisualArtifacts) {
		key = h.Table + ":" + h.Scopes.ThreadID
	}
	r.mu.Lock()
	r.pending[key] = h
	r.mu.Unlock()
	select {
	case r.wakeCh <- struct{}{}:
	default:
	}
}

func (r *cdcRefresher) loop() {
	defer r.wg.Done()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-r.wakeCh:
			// Brief 40ms coalesce window so multi-table transactions collapse into one refresh batch.
			if !sleepCtx(r.ctx, 40*time.Millisecond) {
				return
			}
			r.mu.Lock()
			batch := r.pending
			r.pending = make(map[string]protocol.HintEvent)
			r.mu.Unlock()

			for _, hint := range batch {
				if r.ctx.Err() != nil {
					return
				}
				r.refreshTable(hint)
			}
		}
	}
}

func (r *cdcRefresher) refreshTable(h protocol.HintEvent) {
	cli, err := r.backend.ready()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()

	switch h.Table {
	case protocol.TableProjects, protocol.TableProjectRepos, protocol.TableProjectSetups, protocol.TableEnvVars:
		res, err := cli.ProjectList(ctx, protocol.ProjectListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Projects = res.Projects })
		}

	case protocol.TableWorktrees:
		if res, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{}); err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Worktrees = res.Worktrees })
		}
		if pres, err := cli.ProjectList(ctx, protocol.ProjectListParams{}); err == nil && pres != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Projects = pres.Projects })
		}

	case protocol.TableThreads, protocol.TableRuns:
		res, err := cli.ThreadList(ctx, protocol.ThreadListParams{Limit: 500})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() {
				r.state.Threads = res.Threads
				r.state.ThreadsSeq++
				r.state.SyncPendingThreadFlags()
				syncOpenTabTitles(r.state)
				r.backend.syncTray()
			})
		}
		if subs, err := cli.ThreadList(ctx, subagentListParams); err == nil && subs != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Subagents = subs.Threads })
		}
		epoch := r.state.HubEpoch()
		if caps, err := cli.CaptainList(ctx); err == nil && caps != nil {
			// Copy what the sweep needs before the list reaches the UI.
			r.backend.rosterSyncFor(r.state).trigger(rosterTargets(caps.Captains), epoch)
			r.backend.dispatchUI(r.state, func() {
				r.state.Captains = caps.Captains
				r.state.SyncPendingThreadFlags()
				r.backend.syncTray()
			})
		}

	case protocol.TableLaunches:
		asked := time.Now()
		var res protocol.LaunchListResult
		if err := cli.Call(ctx, protocol.MethodLaunchList, nil, &res); err == nil {
			r.backend.dispatchUI(r.state, func() { r.state.ApplyLaunches(res.Launches, asked) })
			// Launches finished meanwhile carry their threads as created.
			r.backend.refreshThreads()
		}

	case protocol.TableMessages, protocol.TableTurnItems, protocol.TableReplyActions:
		tid := h.Scopes.ThreadID
		if tid == "" {
			return
		}
		res, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: tid, Limit: 200})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() {
				r.state.ApplyMessageList(tid, *res)
			})
		}

	case protocol.TableRuntimeRequests:
		tid := h.Scopes.ThreadID
		res, err := cli.RequestList(ctx, protocol.RequestListParams{ThreadID: tid})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() {
				if tid != "" {
					r.state.ReconcileRuntimeRequests(tid, res.Requests, false)
				} else {
					grouped := make(map[string][]protocol.RuntimeRequest)
					for _, req := range res.Requests {
						grouped[req.ThreadID] = append(grouped[req.ThreadID], req)
					}
					for k, v := range grouped {
						r.state.ReconcileRuntimeRequests(k, v, false)
					}
				}
				r.backend.syncTray()
			})
		}

	case protocol.TableQueuedMessages:
		tid := h.Scopes.ThreadID
		if tid == "" {
			return
		}
		res, err := cli.MessageQueueList(ctx, tid)
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() {
				r.state.QueuedMessages[tid] = res.Items
			})
		}

	case protocol.TableVisualArtifacts:
		if h.Op == protocol.HintDelete {
			return
		}
		if tid := strings.TrimSpace(h.Scopes.ThreadID); tid != "" {
			res, err := cli.VisualList(ctx, protocol.VisualListParams{ThreadID: tid})
			if err == nil && res != nil {
				visuals := res.Visuals
				r.backend.dispatchUI(r.state, func() {
					r.state.ApplyVisualArtifacts(tid, visuals)
				})
			}
		} else if id := strings.TrimSpace(h.EntityID); id != "" {
			res, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: id})
			if err == nil && res != nil && res.Artifact.ID != "" {
				art := res.Artifact
				r.backend.dispatchUI(r.state, func() {
					r.state.ApplyVisualArtifacts(art.ThreadID, []protocol.VisualArtifact{art})
				})
			}
		}

	case protocol.TableFolders, protocol.TableFolderItems:
		res, err := cli.FolderList(ctx)
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Folders = res.Folders })
		}

	case protocol.TableTags, protocol.TableThreadTags:
		res, err := cli.TagList(ctx)
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Tags = res.Tags })
		}

	case protocol.TableIssues, protocol.TableIssueComments, protocol.TableIssueRelations:
		res, err := cli.IssueList(ctx, protocol.IssueListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Issues = res.Issues })
		}

	case protocol.TableIssueStates:
		res, err := cli.IssueStateList(ctx)
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.IssueStates = res.States })
		}

	case protocol.TableIssueLabels:
		res, err := cli.IssueLabelList(ctx)
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.IssueLabels = res.Labels })
		}

	case protocol.TableAutomations, protocol.TableAutomationRuns:
		res, err := cli.AutomationList(ctx, protocol.AutomationListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Automations = res.Automations })
		}

	case protocol.TableDriveVolumes, protocol.TableDriveEntries, protocol.TableDriveVersions:
		res, err := cli.DriveVolumeList(ctx, protocol.DriveVolumeListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.DriveVolumes = res.Volumes })
		}

	case protocol.TableMemoryTopics:
		res, err := cli.MemoryList(ctx, protocol.MemoryListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.MemoryTopics = res.Topics })
		}

	case protocol.TableSkills:
		res, err := cli.SkillList(ctx, protocol.SkillListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Skills = res.Skills })
		}

	case protocol.TableMCPServers:
		res, err := cli.MCPList(ctx, protocol.MCPListParams{})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.MCPServers = res.Servers })
		}

	case protocol.TableProviders:
		res, err := cli.ProviderList(ctx)
		if err == nil && res != nil {
			if len(res.Providers) > 0 {
				r.backend.saveProviderCache(res.Providers)
			}
			r.backend.dispatchUI(r.state, func() { r.state.SetProviders(res.Providers) })
		}

	case protocol.TablePreferences, protocol.TableCustomThemes:
		themesRes, themesErr := cli.SettingsThemeList(ctx)
		res, err := cli.SettingsGet(ctx)
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() {
				if themesErr == nil && themesRes != nil {
					r.state.CustomThemes = themesRes.Themes
				}
				r.state.ApplyPreferences(*res)
				r.backend.markPrefsLoaded(cli)
			})
		} else if themesErr == nil && themesRes != nil {
			r.backend.dispatchUI(r.state, func() {
				r.state.CustomThemes = themesRes.Themes
			})
		}

	case protocol.TableUsage:
		from := time.Now().UTC().AddDate(0, 0, -30)
		to := time.Now().UTC()
		res, err := cli.UsageSummary(ctx, protocol.UsageSummaryParams{From: &from, To: &to})
		if err == nil && res != nil {
			u := *res
			r.backend.dispatchUI(r.state, func() { r.state.Usage = &u })
		}

	case protocol.TableAccountPool:
		if res, err := cli.PoolStatus(ctx); err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.SetPoolStatus(res) })
		}

	case protocol.TableNotifications:
		res, err := cli.SettingsNotificationList(ctx, protocol.SettingsNotifListParams{Limit: 100})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.SyncNotifications(res.Notifications, true) })
		}

	case protocol.TableHosts:
		res, err := cli.HostList(ctx, protocol.HostListParams{IncludeDisabled: true})
		if err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Hosts = res.Hosts })
		}

	case protocol.TableSandboxes:
		if res, err := cli.SandboxList(ctx, protocol.SandboxListParams{}); err == nil && res != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Sandboxes = res.Sandboxes })
		}
		if pres, err := cli.SandboxProviders(ctx); err == nil && pres != nil {
			r.backend.dispatchUI(r.state, func() { r.state.SandboxProviders = pres.Providers })
		}
		if hres, err := cli.HostList(ctx, protocol.HostListParams{IncludeDisabled: true}); err == nil && hres != nil {
			r.backend.dispatchUI(r.state, func() { r.state.Hosts = hres.Hosts })
		}
	}
}

func syncOpenTabTitles(st *state.AppState) {
	for i := range st.Tabs {
		if st.Tabs[i].Route.Kind == state.RouteThread && st.Tabs[i].Route.ID != "" {
			if th, ok := st.FindThread(st.Tabs[i].Route.ID); ok && strings.TrimSpace(th.Title) != "" {
				st.Tabs[i].Title = th.Title
			}
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
