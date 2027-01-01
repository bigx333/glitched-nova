package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// NotifyFunc delivers an optional native OS notification. id is the link that a
// click on it opens.
type NotifyFunc func(id, title, body, group string)

// clientBackend adapts *client.Client to state.Backend and manages initial
// daemon hydration plus live subscribe.events streaming and CDC refreshes.
type clientBackend struct {
	mu                    sync.RWMutex
	client                *client.Client
	notify                NotifyFunc
	phone                 *phoneNotifier // On a phone, instead of notify.
	onTraySync            func()
	dispatch              func(func())
	cliUpdateInitialDelay time.Duration
	providerCachePath     string
	clientCachePath       string
	clientCache           *client.ClientCache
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
	// evBatcher is the running event stream's realtime UI batcher, if any.
	evBatcher *uiEventBatcher
	// hydrateMu has one hydration follow the other, so that an older snapshot
	// never replaces a newer one.
	hydrateMu sync.Mutex
	// missed are the tables a hydration didn't get while no refresher ran.
	missed []protocol.HintEvent
	// requestsClient is the client whose open requests the UI state has. What
	// a later hydration finds beyond them was asked while the link was down.
	requestsClient *client.Client
	// toldRequests has, by key, whether the user heard of a request. One of the
	// first list has false.
	toldRequests map[string]bool
	// turnEnds is what is known of each thread's last turn that ended.
	turnEnds map[string]*turnEnd
	// runEndGrace is how long the event of a run's end may come after the
	// thread list shows it (0: defaultRunEndGrace).
	runEndGrace time.Duration
	// askAgainAfter is the first pause before a busy hub is asked again
	// (0: a second). It doubles each time.
	askAgainAfter time.Duration
	// pinnedTo, set by PinHub, makes the calls, all to the hub activeHubKey.
	pinnedTo *clientBackend
}

var (
	_ state.Backend           = (*clientBackend)(nil)
	_ state.LocalHistoryCache = (*clientBackend)(nil)
)

// displayError carries a message for the UI and the original error for logs
// and errors.Is.
type displayError struct {
	message string
	cause   error
}

func (e *displayError) Error() string { return e.message }
func (e *displayError) Unwrap() error { return e.cause }

func forLog(err error) error {
	if e, ok := err.(*displayError); ok {
		return e.cause
	}
	return err
}

// Without a client there is nothing trying to reconnect.
var errConnectFirst = &displayError{
	message: state.ErrBackendUnavailable.Error() + ". Connect first, then try again.",
	cause:   state.ErrBackendUnavailable,
}

// explainHubError runs on the desktop and phone before a failed request reaches
// a toast or an inline message. Keep the whole error, including ErrNotSent.
func explainHubError(err error, _ bool) error {
	if !errors.Is(err, client.ErrNotConnected) {
		return err
	}
	return &displayError{message: state.ErrBackendUnavailable.Error() + ". Try again once it reconnects.", cause: err}
}

// newClientBackend creates a state.Backend adapter backed by cli (which may be
// nil during startup and attached later via SetClient).
func newClientBackend(cli *client.Client) *clientBackend {
	if cli != nil {
		cli.SetPatience(callPatience)
	}
	return &clientBackend{client: cli}
}

// SetClient atomically replaces the underlying RPC client.
func (b *clientBackend) SetClient(cli *client.Client) {
	if cli != nil {
		cli.SetPatience(callPatience)
	}
	b.mu.Lock()
	b.client = cli
	b.prefsClient = nil
	b.requestsClient = nil
	b.toldRequests = nil
	b.turnEnds = nil
	b.missed = nil
	b.mu.Unlock()
}

// PinCall captures the currently active *client.Client so an in-flight flow
// (such as Boat OAuth completion) never routes its RPC to a newly swapped hub
// if SetClient runs concurrently.
func (b *clientBackend) PinCall() func(context.Context, string, any, any) error {
	cli, err := b.ready()
	if err != nil {
		return func(context.Context, string, any, any) error { return err }
	}
	return cli.Call
}

// PinHub returns a backend for the hub that the UI shows, which fails once
// another one is active. It outlives a reconnection to the same hub.
func (b *clientBackend) PinHub(shown state.HubProfileView) state.Backend {
	return &clientBackend{pinnedTo: b, activeHubKey: state.HubKey(shown.ID, shown.Address)}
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
	if b.pinnedTo != nil {
		return b.pinnedTo.prefsLoaded(cli)
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return cli != nil && b.prefsClient == cli
}

// Client returns the currently attached RPC client (may be nil).
func (b *clientBackend) Client() *client.Client {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.client
}

// CanSend checks the socket even when the UI hasn't heard of a drop yet.
func (b *clientBackend) CanSend() bool {
	cli, err := b.ready()
	return err == nil && cli.CanSend()
}

// SetNotifyFunc registers a desktop notification callback for run completion
// and pending runtime requests.
func (b *clientBackend) SetNotifyFunc(fn NotifyFunc) {
	b.mu.Lock()
	b.notify = fn
	b.mu.Unlock()
}

// setPhoneNotifier has a phone's notifier tell what notify tells on a desktop.
func (b *clientBackend) setPhoneNotifier(n *phoneNotifier) {
	b.mu.Lock()
	b.phone = n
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

// SetClientCachePath sets the client-side SQLite cache database path (desktop and mobile).
func (b *clientBackend) SetClientCachePath(path string) {
	path = strings.TrimSpace(path)
	b.mu.Lock()
	if b.clientCachePath == path {
		b.mu.Unlock()
		return
	}
	prev := b.clientCache
	b.clientCache = nil
	b.clientCachePath = path
	b.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
}

// ClientCachePath returns the configured client-side SQLite cache database path.
func (b *clientBackend) ClientCachePath() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.clientCachePath
}

// CloseClientCache closes the client-side SQLite cache connection cleanly.
func (b *clientBackend) CloseClientCache() {
	if b == nil {
		return
	}
	b.mu.Lock()
	prev := b.clientCache
	b.clientCache = nil
	b.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
}

func (b *clientBackend) ensureClientCacheForHub(hubKey string) *client.ClientCache {
	if b == nil || !client.ShouldUseClientCache(hubKey) {
		return nil
	}
	if b.pinnedTo != nil {
		return b.pinnedTo.ensureClientCacheForHub(hubKey)
	}
	b.mu.RLock()
	cache := b.clientCache
	path := b.clientCachePath
	b.mu.RUnlock()
	if cache != nil || path == "" {
		return cache
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.clientCache != nil || b.clientCachePath == "" {
		return b.clientCache
	}
	openCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	opened, err := client.OpenClientCache(openCtx, b.clientCachePath)
	cancel()
	if err != nil {
		return nil
	}
	b.clientCache = opened
	return opened
}

func (b *clientBackend) activeHubKeySnapshot() string {
	if b == nil {
		return ""
	}
	b.mu.RLock()
	hubKey := b.activeHubKey
	b.mu.RUnlock()
	return hubKey
}

func (b *clientBackend) readyWithHubKey() (*client.Client, string, error) {
	if b == nil {
		return nil, "", errConnectFirst
	}
	if b.pinnedTo != nil {
		cli, hubKey, err := b.pinnedTo.readyWithHubKey()
		if hubKey != "" && hubKey != b.activeHubKey { // "" without a hub manager
			// No key: what is cached under it is the other hub's.
			return nil, "", fmt.Errorf("the hub was switched: %w", state.ErrBackendUnavailable)
		}
		return cli, hubKey, err
	}
	b.mu.RLock()
	cli := b.client
	hubKey := b.activeHubKey
	b.mu.RUnlock()
	if cli == nil {
		return nil, hubKey, errConnectFirst
	}
	return cli, hubKey, nil
}

func shouldFallbackToClientHistoryCache(err error) bool {
	return errors.Is(err, state.ErrBackendUnavailable) || client.IsTransportOrUnavailableError(err)
}

func (b *clientBackend) cachedThreadHighSeqForHub(hubKey, threadID string) int64 {
	cache := b.ensureClientCacheForHub(hubKey)
	if cache == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return cache.ThreadHighSeq(ctx, hubKey, threadID)
}

func (b *clientBackend) loadCachedMessagesForHub(hubKey string, p protocol.MessageListParams) (protocol.MessageListResult, bool) {
	cache := b.ensureClientCacheForHub(hubKey)
	if cache == nil {
		return protocol.MessageListResult{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return cache.LoadThreadHistory(ctx, hubKey, p)
}

func (b *clientBackend) saveCachedMessagesForHub(hubKey string, p protocol.MessageListParams, res protocol.MessageListResult) {
	cache := b.ensureClientCacheForHub(hubKey)
	if cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = cache.SaveThreadHistory(ctx, hubKey, p, res)
}

// LoadCachedMessages implements state.LocalHistoryCache, reading a thread's
// cached history directly from the client's local SQLite database.
func (b *clientBackend) LoadCachedMessages(p protocol.MessageListParams) (protocol.MessageListResult, bool) {
	return b.loadCachedMessagesForHub(b.activeHubKeySnapshot(), p)
}

// SaveCachedMessages persists a thread's message history in the client's local
// SQLite database for the currently active hub.
func (b *clientBackend) SaveCachedMessages(p protocol.MessageListParams, res protocol.MessageListResult) {
	b.saveCachedMessagesForHub(b.activeHubKeySnapshot(), p, res)
}

// FetchHubCachedMessages implements state.LocalHistoryCache, asking the hub
// for cached history (CacheOnly: true, zero VM wake) and storing any hit into
// the client's local SQLite cache under the request's bound hub key.
func (b *clientBackend) FetchHubCachedMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	cli, hubKey, err := b.readyWithHubKey()
	if err != nil {
		return protocol.MessageListResult{}, err
	}
	req := p
	req.CacheOnly, req.Opened = true, true
	res, err := cli.MessageList(ctx, req)
	if err != nil || res == nil {
		return protocol.MessageListResult{}, err
	}
	if res.Unchanged {
		b.saveCachedMessagesForHub(hubKey, req, *res)
	} else if len(res.Messages) > 0 || len(res.TurnItems) > 0 || len(res.Requests) > 0 || len(res.Queue) > 0 || len(res.ReplyActions) > 0 {
		b.saveCachedMessagesForHub(hubKey, p, *res)
	}
	return *res, nil
}

func (b *clientBackend) deleteCachedThreadForHub(hubKey, threadID string) {
	cache := b.ensureClientCacheForHub(hubKey)
	if cache == nil || strings.TrimSpace(threadID) == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = cache.DeleteThreadHistory(ctx, hubKey, threadID)
}

// RemoveHubCache deletes all locally cached workspace and thread history rows
// for hubKey from the client's SQLite cache.
func (b *clientBackend) RemoveHubCache(hubKey string) {
	if b == nil || !client.ShouldUseClientCache(hubKey) {
		return
	}
	b.mu.RLock()
	cache := b.clientCache
	path := b.clientCachePath
	b.mu.RUnlock()
	if cache != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = cache.RemoveHub(ctx, hubKey)
		cancel()
		return
	}
	if path != "" {
		_ = client.RemoveClientCacheForHub(path, hubKey)
	}
}

// LoadCachedWorkspace reads the cached per-hub workspace snapshot from the
// client's local SQLite database for synchronous Frame-1 hydration.
func (b *clientBackend) LoadCachedWorkspace(hubKey string) (client.ClientWorkspaceCache, bool) {
	if b == nil {
		return client.ClientWorkspaceCache{}, false
	}
	b.mu.RLock()
	activeKey := b.activeHubKey
	b.mu.RUnlock()
	if strings.TrimSpace(hubKey) == "" {
		hubKey = activeKey
	}
	if !client.ShouldUseClientCache(hubKey) {
		return client.ClientWorkspaceCache{}, false
	}
	cache := b.ensureClientCacheForHub(hubKey)
	if cache == nil {
		return client.ClientWorkspaceCache{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return cache.LoadWorkspace(ctx, hubKey)
}

// applyCachedWorkspaceOnUI populates st from a client-cached workspace snapshot
// synchronously on the UI thread before network hydration completes.
func applyCachedWorkspaceOnUI(st *state.AppState, ws client.ClientWorkspaceCache) {
	if st == nil {
		return
	}
	if len(ws.Projects) > 0 {
		st.Projects = ws.Projects
	}
	if len(ws.Worktrees) > 0 {
		st.Worktrees = ws.Worktrees
	}
	if len(ws.Subagents) > 0 {
		st.ShowSubagents(ws.Subagents)
	}
	if len(ws.Threads) > 0 {
		st.ShowThreads(ws.Threads)
		syncOpenTabTitles(st)
	}
	if len(ws.Folders) > 0 {
		st.Folders = ws.Folders
	}
	if len(ws.Tags) > 0 {
		st.Tags = ws.Tags
	}
	if len(ws.Captains) > 0 {
		st.ShowCaptains(ws.Captains)
	}
	if len(ws.Hosts) > 0 {
		st.SetHosts(protocol.HostListResult{Hosts: ws.Hosts, Deleted: ws.DeletedMachines})
	}
	if len(ws.Sandboxes) > 0 {
		st.Sandboxes = ws.Sandboxes
	}
	if len(ws.SandboxProviders) > 0 {
		st.SandboxProviders = ws.SandboxProviders
	}
	st.Touch(state.DomainData, state.DomainThreads)
}

// SaveMachines keeps a list of hosts or sandboxes for the hub that b is pinned to.
func (b *clientBackend) SaveMachines(list any) {
	hosts, isHosts := list.(protocol.HostListResult)
	sandboxes, isSandboxes := list.(protocol.SandboxListResult)
	b.pinnedTo.saveWorkspaceCacheForHub(b.activeHubKey, hydrateSnapshot{
		hosts: hosts, hasHosts: isHosts, sandboxes: sandboxes.Sandboxes, hasSandboxes: isSandboxes,
	})
}

func (b *clientBackend) saveWorkspaceCacheForHub(hubKey string, snap hydrateSnapshot) {
	if b == nil || (!snap.hasProjects && !snap.hasWorktrees && !snap.hasThreads && !snap.hasSubagents && !snap.hasFolders && !snap.hasTags && !snap.hasCaptains && !snap.hasHosts && !snap.hasSandboxes && !snap.hasSandboxProviders) {
		return
	}
	cache := b.ensureClientCacheForHub(hubKey)
	if cache == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// Atomically load, merge, and save under cache.mu so concurrent Hydrate
	// and CDC refreshes cannot overwrite each other's workspace domains.
	_ = cache.UpdateWorkspace(ctx, hubKey, func(ws *client.ClientWorkspaceCache) {
		if snap.hasProjects {
			ws.Projects = snap.projects
		}
		if snap.hasWorktrees {
			ws.Worktrees = snap.worktrees
		}
		if snap.hasThreads {
			ws.Threads = snap.threads
		}
		if snap.hasSubagents {
			ws.Subagents = snap.subagents
		}
		if snap.hasFolders {
			ws.Folders = snap.folders
		}
		if snap.hasTags {
			ws.Tags = snap.tags
		}
		if snap.hasCaptains {
			ws.Captains = snap.captains
		}
		if snap.hasHosts {
			ws.Hosts, ws.DeletedMachines = snap.hosts.Hosts, snap.hosts.Deleted
		}
		if snap.hasSandboxes {
			ws.Sandboxes = snap.sandboxes
		}
		if snap.hasSandboxProviders {
			ws.SandboxProviders = snap.sandboxProviders
		}
	})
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

func (b *clientBackend) saveProviderCache(hubKey string, providers []protocol.ProviderInfo) {
	if b == nil || len(providers) == 0 {
		return
	}
	if b.pinnedTo != nil {
		b = b.pinnedTo
	}
	path := b.ProviderCachePath()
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

func (b *clientBackend) dispatchUIQuiet(st *state.AppState, fn func()) {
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
		st.DispatchQuiet(fn)
		return
	}
	fn()
}

func (b *clientBackend) hasCustomDispatcher() bool {
	b.mu.RLock()
	custom := b.dispatch
	b.mu.RUnlock()
	return custom != nil
}

// notifyUser shows a wanted system notification, unless the page has it shown.
// request is the key of the one it is about, or "" for the end of a run.
func (b *clientBackend) notifyUser(st *state.AppState, threadID, request, what, detail string, shown func() bool) {
	if th, ok := st.FindThread(threadID); ok {
		b.notifyOf(st, *th, request, what, detail, shown)
		return
	}
	th := protocol.Thread{ID: threadID}
	cli, err := b.ready()
	if err != nil {
		b.notifyOf(st, th, request, what, detail, shown)
		return
	}
	// So new that the app hasn't listed it.
	hub := st.ActiveHub.ID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if got, err := cli.ThreadGet(ctx, threadID); err == nil {
			th = *got
		}
		b.dispatchUI(st, func() {
			if st.ActiveHub.ID == hub {
				b.notifyOf(st, th, request, what, detail, shown)
			}
		})
	}()
}

func (b *clientBackend) notifyOf(st *state.AppState, th protocol.Thread, request, what, detail string, shown func() bool) {
	threadID := th.ID
	title, body := notice.Text(st.NoticeTitle(th), what, detail)
	b.mu.RLock()
	fn, phone := b.notify, b.phone
	b.mu.RUnlock()
	if phone != nil {
		if phone.active() && (phone.hidden || !shown()) {
			phone.tell(threadID, request, title, body)
		}
		return
	}
	if fn != nil && !shown() && st.Preferences.SystemNotifications {
		fn(notice.PushLink(threadID, st.ActiveHub.ID, request != ""), title, body, "nova.thread."+threadID)
	}
}

func (b *clientBackend) ready() (*client.Client, error) {
	cli, _, err := b.readyWithHubKey()
	return cli, err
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

func (b *clientBackend) DeleteThread(ctx context.Context, p protocol.ThreadDeleteParams) error {
	cli, hubKey, err := b.readyWithHubKey()
	if err != nil {
		return err
	}
	_, err = cli.ThreadDeleteWith(ctx, p)
	if err == nil {
		b.deleteCachedThreadForHub(hubKey, p.ID)
	}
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

func (b *clientBackend) SawThread(ctx context.Context, id string, answeredAt *time.Time) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	if answeredAt == nil { // Left out, it would be all answers there are by then.
		none := time.Unix(0, 0)
		answeredAt = &none
	}
	_, err = cli.ThreadMarkRead(ctx, protocol.ThreadMarkReadParams{ID: id, AnsweredAt: answeredAt})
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
	cli, hubKey, err := b.readyWithHubKey()
	if p.BeforeItems != nil {
		// Fetch just the preceding steps. The cache advances their cursor
		// without changing the message snapshot or its sequence.
		if err != nil {
			return protocol.MessageListResult{}, err
		}
		res, err := cli.MessageList(ctx, p)
		if err != nil || res == nil {
			return protocol.MessageListResult{}, err
		}
		if len(res.TurnItems) != 0 && res.Messages == nil {
			b.saveCachedMessagesForHub(hubKey, p, *res)
		}
		return *res, nil
	}
	if p.CacheOnly {
		if cached, ok := b.loadCachedMessagesForHub(hubKey, p); ok {
			return cached, nil
		}
		if err != nil {
			return protocol.MessageListResult{}, err
		}
		req := p
		req.CacheOnly = true
		res, ferr := cli.MessageList(ctx, req)
		if ferr != nil || res == nil {
			return protocol.MessageListResult{}, ferr
		}
		if res.Unchanged {
			b.saveCachedMessagesForHub(hubKey, req, *res)
		} else if len(res.Messages) > 0 || len(res.TurnItems) > 0 || len(res.Requests) > 0 || len(res.Queue) > 0 || len(res.ReplyActions) > 0 {
			b.saveCachedMessagesForHub(hubKey, p, *res)
		}
		return *res, nil
	}
	if err != nil {
		if cached, ok := b.loadCachedMessagesForHub(hubKey, p); ok {
			return cached, nil
		}
		return protocol.MessageListResult{}, err
	}
	req := p
	req.Opened = true
	injectedSinceSeq := false
	if req.BeforeID == "" && req.SinceSeq == 0 {
		if seq := b.cachedThreadHighSeqForHub(hubKey, req.ThreadID); seq > 0 {
			req.SinceSeq = seq
			injectedSinceSeq = true
		}
	}
	res, err := cli.MessageList(ctx, req)
	if err != nil || res == nil {
		if err != nil {
			var rpcErr *protocol.RPCError
			if errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound {
				b.deleteCachedThreadForHub(hubKey, p.ThreadID)
			}
			if shouldFallbackToClientHistoryCache(err) {
				if cached, ok := b.loadCachedMessagesForHub(hubKey, p); ok {
					return cached, nil
				}
			}
		}
		return protocol.MessageListResult{}, err
	}
	b.saveCachedMessagesForHub(hubKey, req, *res)
	if res.Unchanged && injectedSinceSeq {
		if cached, ok := b.loadCachedMessagesForHub(hubKey, p); ok {
			if cached.HasMore && !res.HasMore && !res.Cached {
				// The copy lacks messages, or has them all without knowing it.
				req.SinceSeq = 0
				if whole, err := cli.MessageList(ctx, req); err == nil && whole != nil {
					b.saveCachedMessagesForHub(hubKey, req, *whole)
					return *whole, nil
				}
			}
			cached.HasMore = cached.HasMore || res.HasMore
			cached.HighSeq = res.HighSeq
			cached.Unchanged = true
			cached.Cached, cached.OwnCopy = res.Cached, false // the hub may have only a copy too
			return cached, nil
		}
	}
	return *res, nil
}

func (b *clientBackend) SendMessage(ctx context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	cli, err := b.ready()
	if err != nil {
		return protocol.MessageSendResult{}, err
	}
	if p.CommandID == "" {
		p.CommandID = uuid.NewString()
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
	res, err := cli.RequestResolve(ctx, p)
	if err == nil && res.AlreadyAnswered {
		return state.ErrAlreadyAnswered
	}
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
	cli, hubKey, err := b.readyWithHubKey()
	if err != nil {
		return protocol.ProviderListResult{}, err
	}
	res, err := cli.ProviderList(ctx)
	if err != nil || res == nil {
		return protocol.ProviderListResult{}, err
	}
	if len(res.Providers) > 0 {
		b.saveProviderCache(hubKey, res.Providers)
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
	data, contentType, err := cli.VisualDownload(ctx, id, version)
	return data, contentType, explainVisualError(err)
}

// explainVisualError says why a visual can't be shown. The hub's own words for
// a machine that is asleep or away (503) are for the user already.
func explainVisualError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	message := "This visual couldn't be loaded. Try again."
	var httpErr *client.HubHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.StatusCode {
		case http.StatusServiceUnavailable, http.StatusBadGateway:
			if m := httpErr.Message; m != "" && len(m) <= 300 && !strings.ContainsAny(m, "<\n") {
				message = m
			}
		case http.StatusNotFound:
			message = "This visual is no longer available. It may have been replaced, or its thread or machine removed."
		}
	} else if client.IsTransportOrUnavailableError(err) {
		message = "Loading this visual took too long or the connection dropped. Try again."
	}
	return &displayError{message: message, cause: err}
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
		return protocol.AppPreferences{}, fmt.Errorf("the hub's settings are not loaded yet: %w", state.ErrBackendUnavailable)
	}
	prefs.SandboxDefaultSizes = nil // Each provider is saved separately by SaveSandboxDefaultSize.
	prefs.CrewSandboxProvider = ""  // SaveCrewSandboxProvider
	raw, err := json.Marshal(struct {
		protocol.AppPreferences
		// SavePreferencesPatch sends these independently. An older window
		// or queued layout save must never put their previous values back.
		UserName           *string   `json:"userName,omitempty"`
		UserEmail          *string   `json:"userEmail,omitempty"`
		GlobalInstructions *string   `json:"globalInstructions,omitempty"`
		IssuePrefix        *string   `json:"issuePrefix,omitempty"`
		BackgroundImage    *string   `json:"backgroundImage,omitempty"`
		WorktreeFolder     *string   `json:"worktreeFolder,omitempty"`     // left out: SetWorktreeFolder
		SidebarThreadOrder *[]string `json:"sidebarThreadOrder,omitempty"` // left out: MoveSidebarThread
	}{AppPreferences: prefs})
	if err != nil {
		return protocol.AppPreferences{}, fmt.Errorf("marshal preferences: %w", err)
	}
	res, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: raw})
	if err != nil || res == nil {
		return protocol.AppPreferences{}, err
	}
	return *res, nil
}

func (b *clientBackend) SetWorktreeFolder(ctx context.Context, folder string) error {
	cli, err := b.ready()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(map[string]string{"worktreeFolder": folder})
	if err != nil {
		return fmt.Errorf("marshal the worktree folder: %w", err)
	}
	_, err = cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: raw})
	return err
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
	projectsAnswered    []string
	projectsRead        uint64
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
	unrecorded          []string // of the Captains
	hasCaptains         bool
	rosterTargets       []rosterTarget
	captainsEpoch       uint64
	issues              *protocol.IssueListResult
	issuesErr           error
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
	hosts               protocol.HostListResult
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

// memoryListParams asks for forgotten topics too: Drive's Memory shows them
// with "Show forgotten" and can restore them.
var memoryListParams = protocol.MemoryListParams{IncludeForgotten: true}

func (b *clientBackend) Hydrate(ctx context.Context, st *state.AppState) error {
	b.hydrateMu.Lock()
	defer b.hydrateMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	cli, hubKey, err := b.readyWithHubKey()
	if err != nil {
		return err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	prefsAsked := st.PreferencesSeq()
	machines := st.AskMachines()

	b.dispatchUI(st, func() {
		if !st.ProvidersLoaded {
			st.ProvidersLoading = true
		}
		st.IssuesAsked()
	})

	var (
		mu       sync.Mutex
		snap     hydrateSnapshot
		coreErrs []error
		missed   []protocol.HintEvent
		wg       sync.WaitGroup
	)
	replay := b.recordHints()

	fetch := func(core bool, table string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := fn(reqCtx)
			if err == nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if core {
				// Keep the cause for the hydration log before joining the errors.
				coreErrs = append(coreErrs, forLog(err))
			}
			if table != "" && worthAskingAgain(err) {
				missed = append(missed, protocol.HintEvent{Table: table, Op: protocol.HintUpdate})
			}
		}()
	}

	fetch(true, protocol.TableProjects, func(c context.Context) error {
		read := st.StartProjectRead()
		res, err := cli.ProjectList(c, protocol.ProjectListParams{})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.projects, snap.projectsAnswered, snap.projectsRead = res.Projects, res.Answered, read
		snap.hasProjects = true
		mu.Unlock()
		return nil
	})

	fetch(false, protocol.TableWorktrees, func(c context.Context) error {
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

	fetch(true, protocol.TableThreads, func(c context.Context) error {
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

	fetch(false, protocol.TableThreads, func(c context.Context) error {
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

	fetch(false, protocol.TableFolders, func(c context.Context) error {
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

	fetch(false, protocol.TableTags, func(c context.Context) error {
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

	fetch(false, protocol.TableThreads, func(c context.Context) error {
		epoch := st.HubEpoch()
		res, err := cli.CaptainList(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.captains, snap.unrecorded = res.Captains, res.Unrecorded
		// Copied before the list reaches the UI, which edits it in place.
		snap.rosterTargets = rosterTargets(res.Captains)
		snap.captainsEpoch = epoch
		snap.hasCaptains = true
		mu.Unlock()
		return nil
	})

	fetch(false, protocol.TableIssues, func(c context.Context) error {
		res, err := cli.IssueList(c, protocol.IssueListParams{})
		mu.Lock()
		defer mu.Unlock()
		snap.issues, snap.issuesErr = res, err
		return err
	})

	fetch(false, protocol.TableIssueStates, func(c context.Context) error {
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

	fetch(false, protocol.TableIssueLabels, func(c context.Context) error {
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

	fetch(false, protocol.TableAutomations, func(c context.Context) error {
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

	fetch(false, protocol.TableDriveVolumes, func(c context.Context) error {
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

	fetch(false, protocol.TableMemoryTopics, func(c context.Context) error {
		res, err := cli.MemoryList(c, memoryListParams)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.memoryTopics = res.Topics
		snap.hasMemory = true
		mu.Unlock()
		return nil
	})

	fetch(false, protocol.TableSkills, func(c context.Context) error {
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

	fetch(false, protocol.TableMCPServers, func(c context.Context) error {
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

	fetch(false, protocol.TableProviders, func(c context.Context) error {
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

	fetch(false, protocol.TableCustomThemes, func(c context.Context) error {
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

	fetch(false, protocol.TablePreferences, func(c context.Context) error {
		res, err := cli.SettingsGet(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.prefs = res
		mu.Unlock()
		return nil
	})

	fetch(false, tableDaemonInfo, func(c context.Context) error {
		res, err := cli.DaemonInfo(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.daemonInfo = res
		mu.Unlock()
		return nil
	})

	fetch(false, protocol.TableUsage, func(c context.Context) error {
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

	fetch(false, protocol.TableAccountPool, func(c context.Context) error {
		res, err := cli.PoolStatus(c)
		if err != nil {
			return err
		}
		mu.Lock()
		snap.poolStatus = res
		mu.Unlock()
		return nil
	})

	fetch(false, protocol.TableNotifications, func(c context.Context) error {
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

	fetch(false, protocol.TableRuntimeRequests, func(c context.Context) error {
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

	fetch(false, protocol.TableHosts, func(c context.Context) error {
		res, err := cli.HostList(c, protocol.HostListParams{IncludeDisabled: true})
		if err != nil {
			return err
		}
		mu.Lock()
		snap.hosts = *res
		snap.hasHosts = true
		mu.Unlock()
		return nil
	})

	fetch(false, protocol.TableSandboxes, func(c context.Context) error {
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

	fetch(false, protocol.TableSandboxes, func(c context.Context) error {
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

	if snap.hasProviders && len(snap.providers) > 0 {
		b.saveProviderCache(b.activeHubKeySnapshot(), snap.providers)
	}
	cached := snap
	cached.hasHosts, cached.hasSandboxes = false, false // Show saves these.
	b.saveWorkspaceCacheForHub(hubKey, cached)
	machines.Hub = &clientBackend{pinnedTo: b, activeHubKey: hubKey}

	b.dispatchUI(st, func() {
		if snap.hasProjects {
			st.ShowProjects(snap.projectsRead, protocol.ProjectListResult{Projects: snap.projects, Answered: snap.projectsAnswered})
		}
		if snap.hasWorktrees {
			st.Worktrees = snap.worktrees
		}
		if snap.hasSubagents {
			st.ShowSubagents(snap.subagents)
		}
		if snap.hasThreads {
			st.ShowThreads(snap.threads)
			syncOpenTabTitles(st)
		}
		if snap.hasFolders {
			st.Folders = snap.folders
		}
		if snap.hasTags {
			st.Tags = snap.tags
		}
		if snap.hasCaptains {
			st.ShowCaptains(snap.captains)
			st.UnrecordedCaptains = snap.unrecorded
		}
		b.askReopened(ctx, st, cli)
		if snap.hasStates {
			st.SetIssueStates(snap.issueStates)
		}
		if snap.hasLabels {
			st.SetIssueLabels(snap.issueLabels)
		}
		if snap.issues != nil {
			st.ShowIssueList(snap.issues)
		} else if snap.issuesErr != nil && ctx.Err() == nil {
			st.IssuesFailed(snap.issuesErr)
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
		if snap.prefs != nil && b.prefsLoaded(cli) && !st.HubPreferencesAwaited() {
			b.RefreshPreferences() // The refresher read them already, maybe after this did.
		} else if snap.prefs != nil {
			if !st.ApplyHubPreferences(*snap.prefs, prefsAsked) {
				b.RefreshPreferences() // Saved meanwhile: this may be from before.
			}
			b.markPrefsLoaded(cli)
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
			machines.Show(&snap.hosts, nil)
		}
		if snap.hasSandboxProviders {
			st.SandboxProviders = snap.sandboxProviders
		}
		if snap.hasSandboxes {
			machines.Show(nil, &protocol.SandboxListResult{Sandboxes: snap.sandboxes})
		}
		if snap.hasReqs {
			defer b.tellOfNewRequests(st, cli, true, func(threadID string) bool { return st.RequestsListed(threadID, snap.reqsFailedHosts) })
			st.ApplyPendingRequestSnapshot(snap.pendingReqs, snap.reqsFailedHosts, snap.reqsToken, snap.reqsGen)
		}
		if snap.hasThreads || snap.hasCaptains || snap.hasReqs {
			b.syncTray()
		}
	})
	b.dispatchUI(st, st.RestorePendingThreads)
	// What changed while this was read may be newer than what was read, and
	// what a busy hub didn't answer is asked for again.
	replay()
	b.askFor(missed...)
	// This snapshot may be older than events already applied. Read the threads
	// again after it.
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

	if !snap.hasProjects && !snap.hasThreads {
		return errors.Join(coreErrs...)
	}
	return nil
}

// startSession starts the event stream on connCtx, which closes streamDone when
// it ends, and then reads everything. In this order, since the hub doesn't
// repeat what it told before a client listened.
func (b *clientBackend) startSession(ctx, connCtx context.Context, st *state.AppState, hubID string, streamDone chan struct{}) {
	listening, readAgain := make(chan struct{}), make(chan struct{}, 1)
	go func() {
		defer close(streamDone)
		if err := b.runEventStream(connCtx, st, st.Sound, listening, readAgain); err != nil && connCtx.Err() == nil && !errors.Is(err, client.ErrClientClosed) {
			log.Printf("nova: event stream stopped (%s): %v", hubID, forLog(err))
		}
	}()
	select {
	case <-listening:
	case <-streamDone:
	case <-ctx.Done():
	case <-time.After(5 * time.Second): // a busy hub: the stream reads again once it is up
	}
	if err := b.Hydrate(ctx, st); err != nil && connCtx.Err() == nil {
		if ctx.Err() != nil { // no time left for the caller, but the session goes on
			readAgain <- struct{}{}
			return
		}
		log.Printf("nova: hub hydrate warning (%s): %v", hubID, forLog(err))
	}
}

// worthAskingAgain says whether a call failed because the hub was busy or
// slow, and not because it refuses it or doesn't know it.
func worthAskingAgain(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), worthAskingAgain)
	}
	if errors.Is(err, client.ErrClientClosed) || errors.Is(err, state.ErrBackendUnavailable) {
		return false
	}
	var rpcErr *protocol.RPCError
	if errors.As(err, &rpcErr) {
		switch rpcErr.Code {
		case protocol.ErrCodeTimeout, protocol.ErrCodeUnavailable, protocol.ErrCodeRateLimited, protocol.ErrCodeCanceled, protocol.ErrCodeInternal:
			return true
		}
		return rpcErr.Retryable
	}
	return true
}

// askFor reads tables through the running refresher, or as soon as one runs.
func (b *clientBackend) askFor(hints ...protocol.HintEvent) {
	b.mu.Lock()
	r := b.refresher
	if r == nil {
		b.missed = append(b.missed, hints...)
	}
	b.mu.Unlock()
	if r != nil {
		for _, h := range hints {
			r.enqueue(h)
		}
	}
}

// recordHints remembers what changes from now on until the returned function
// is called, which has all of that read once more.
func (b *clientBackend) recordHints() (replay func()) {
	b.mu.RLock()
	r := b.refresher
	b.mu.RUnlock()
	if r == nil {
		return func() {}
	}
	rec := &hintRecord{hints: make(map[string]protocol.HintEvent)}
	r.mu.Lock()
	r.records = append(r.records, rec)
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		r.records = slices.DeleteFunc(r.records, func(x *hintRecord) bool { return x == rec })
		r.mu.Unlock()
		for _, h := range rec.hints {
			r.enqueue(h)
		}
	}
}

// tellOfNewRequests tells of the open requests in the UI state that the user
// didn't hear of. The hub doesn't repeat them after a break of the link. The
// first list of a client, which is a snapshot of all, is no news. listed says
// whether the hub has just listed all requests of a thread.
func (b *clientBackend) tellOfNewRequests(st *state.AppState, cli *client.Client, snapshot bool, listed func(threadID string) bool) {
	b.mu.Lock()
	first := b.requestsClient != cli
	if first && (!snapshot || b.client != cli) {
		b.mu.Unlock()
		return
	}
	b.requestsClient = cli
	phone := b.phone
	b.mu.Unlock()
	if phone != nil {
		defer phone.forgetAnswered(listed)
	}
	for tid := range st.ActiveRequests {
		for _, req := range st.PendingRequestsFor(tid) {
			if first {
				b.markRequest(req.Key())
			} else if b.noteRequest(req.Key(), false) {
				b.tellOfRequest(st, req, nil)
			}
		}
	}
}

// markRequest records a request of the first list, which the user didn't hear
// of. It may have been asked since the app listens: then its event still comes.
func (b *clientBackend) markRequest(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.toldRequests == nil {
		b.toldRequests = make(map[string]bool)
	}
	if !b.toldRequests[key] {
		b.toldRequests[key] = false
	}
}

// noteRequest reports whether the request with key is news, and records that
// the user hears of it. One of the first list is news only as an event.
func (b *clientBackend) noteRequest(key string, event bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if told, known := b.toldRequests[key]; told || known && !event {
		return false
	}
	if b.toldRequests == nil {
		b.toldRequests = make(map[string]bool)
	}
	b.toldRequests[key] = true
	return true
}

// linkIsBack has the events that the hub repeats now be no news for the
// requests of the first list.
func (b *clientBackend) linkIsBack() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key := range b.toldRequests {
		b.toldRequests[key] = true
	}
}

func (b *clientBackend) tellOfRequest(st *state.AppState, req protocol.RuntimeRequest, player *theme.SoundPlayer) {
	if player == nil {
		player = st.Sound
	}
	if player != nil && st.Preferences.CompletionSound != "" {
		player.Play("knock")
	}
	b.notifyUser(st, req.ThreadID, req.Key(), notice.NeedsAnswer, requestText(req), func() bool { return st.CardOnScreen() == req.Key() })
}

// requestText says in a notification what a request asks for, but not with the
// command, input or message that it is about: anyone sees a locked phone.
func requestText(req protocol.RuntimeRequest) string {
	title, what := req.Title, req.Description
	if req.Plan() != "" {
		return "A plan is ready for you to read."
	}
	if req.Kind == protocol.RequestKindPermission {
		command := strings.Join(strings.Fields(req.Command), " ")
		private := func(text string) bool { // It may be cut short.
			text = strings.TrimRight(strings.Join(strings.Fields(text), " "), ".…")
			return text != "" && command != "" && (strings.Contains(text, command) || strings.HasPrefix(command, text))
		}
		if req.RawInput || private(title) {
			title = "Permission requested"
		}
		if req.RawInput || private(what) || req.ToolName == protocol.ToolCrossThreadSend {
			what = ""
		}
	} else if what == "" && len(req.Questions) > 0 && req.Kind != protocol.RequestKindEnvRequest {
		what = req.Questions[0].Prompt
	}
	switch {
	case title == "" && what == "":
		return "Open the thread to answer."
	case title == "" || what == "" || what == title:
		return cmp.Or(what, title)
	}
	return title + ": " + what
}

// turnEnd is what is known of the last turn that ended in a thread.
type turnEnd struct {
	listed time.Time // What the thread list has.
	old    time.Time // This end is no news.
	told   time.Time // The user heard of this end.
	asking bool      // tellOfMissedRunEnd runs.
}

// defaultRunEndGrace is longer than a hub holds back the end of a run whose
// last message to the agent has no answer yet (15 s).
const defaultRunEndGrace = 20 * time.Second

// noteRunEnd reports whether the end of a run at this time is news.
func (b *clientBackend) noteRunEnd(threadID string, at time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.turnEnds[threadID]
	if e == nil {
		e = &turnEnd{}
		if b.turnEnds == nil {
			b.turnEnds = make(map[string]*turnEnd)
		}
		b.turnEnds[threadID] = e
	}
	if !at.IsZero() && !at.After(e.told) {
		return false
	}
	if at.After(e.told) {
		e.told = at
	}
	return true
}

// missed reports whether the listed end is one that the user didn't hear of.
func (e *turnEnd) missed() bool { return e.listed.After(e.old) && e.listed.After(e.told) }

// noteTurnEnds looks in a thread list for runs that ended while no events came,
// such as after a break of the link: a hub repeats few events. It must run
// before the UI has the list, which changes it.
func (r *cdcRefresher) noteTurnEnds(cli *client.Client, threads []protocol.Thread) {
	b := r.backend
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != cli {
		return
	}
	if b.turnEnds == nil {
		b.turnEnds = make(map[string]*turnEnd)
	}
	for _, th := range threads {
		var end time.Time
		if th.LastTurnEndedAt != nil {
			end = *th.LastTurnEndedAt
		}
		e := b.turnEnds[th.ID]
		if e == nil { // What a thread has when it is first listed is no news.
			b.turnEnds[th.ID] = &turnEnd{listed: end, old: end}
			continue
		}
		e.listed = end
		if !e.asking && e.missed() {
			e.asking = true
			r.wg.Add(1)
			go r.tellOfMissedRunEnd(cli, th.ID, e)
		}
	}
}

// tellOfMissedRunEnd tells how a thread's last run ended, unless its event
// still comes: mostly it is only on its way.
func (r *cdcRefresher) tellOfMissedRunEnd(cli *client.Client, threadID string, e *turnEnd) {
	defer r.wg.Done()
	b := r.backend
	grace := cmp.Or(b.runEndGrace, defaultRunEndGrace)
	var end time.Time
	waited, failed := false, 0
	for {
		b.mu.Lock()
		if !e.listed.Equal(end) {
			end, waited, failed = e.listed, false, 0
		}
		if r.ctx.Err() != nil || b.client != cli || !e.missed() || failed == maxAskAgain {
			e.asking = false
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		if !waited {
			waited = sleepCtx(r.ctx, grace)
			continue
		}
		waited = false // Whatever comes next is given time again.
		run, err := howRunEnded(r.ctx, cli, threadID, end)
		if err != nil {
			failed++
			continue
		}
		if run.Status == "" {
			b.mu.Lock()
			e.old = end
			b.mu.Unlock()
			continue
		}
		at := end // The loop may go on to another end before the UI runs this.
		b.dispatchUI(r.state, func() {
			if b.Client() == cli && b.noteRunEnd(threadID, at) {
				b.tellOfRunEnd(r.state, threadID, run)
			}
		})
	}
}

// howRunEnded tells by its last message how the run ended that ended a thread's
// last turn at end. It has no status if that run goes on after all, and an error
// if another one ended since. It asks for what the host with the thread knows,
// while a hub has only runs of its own.
func howRunEnded(ctx context.Context, cli *client.Client, threadID string, end time.Time) (run protocol.RunEndDelta, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: threadID, Limit: 20, PageTurnItems: true})
	if err != nil {
		return run, err
	}
	if res.Cached {
		return run, errors.New("the thread's host is not reachable")
	}
	th, err := cli.ThreadGet(ctx, threadID)
	if err != nil {
		return run, err
	}
	if th.LastTurnEndedAt == nil || !th.LastTurnEndedAt.Equal(end) {
		return run, errors.New("another turn ended")
	}
	running := map[string]bool{th.ActiveRunID: true}
	for _, m := range slices.Backward(res.Messages) {
		if m.Role != protocol.RoleAssistant || running[m.RunID] || m.CreatedAt.After(end) {
			continue
		}
		if m.Status == "streaming" {
			running[m.RunID] = true
			continue
		}
		if m.UpdatedAt.Before(end) {
			break
		}
		switch m.Status {
		case "complete":
			run.Status = protocol.RunStatusCompleted
		case "error":
			run.Status, run.Error = protocol.RunStatusFailed, th.LastError
		default:
			run.Status = protocol.RunStatusAborted
		}
		if last := res.LastRun; last != nil && last.ID == m.RunID {
			run.StartedBy, run.Answer = last.StartedBy, last.Answer
		}
		return run, nil
	}
	return run, nil
}

func (b *clientBackend) tellOfRunEnd(st *state.AppState, threadID string, end protocol.RunEndDelta) {
	what, ok := st.TellsRunEnd(threadID, end)
	if !ok {
		return
	}
	detail := notice.Line(end.Answer)
	if end.Status == protocol.RunStatusFailed {
		detail = notice.Error(end.Error)
	}
	b.mu.RLock()
	phone := b.phone
	b.mu.RUnlock()
	shown := func() bool { return st.ThreadOnScreen(threadID) }
	if phone != nil {
		shown = func() bool { return phone.sh.OnScreenThreadID(st) == threadID }
	}
	b.notifyUser(st, threadID, "", what, detail, shown)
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
	return b.runEventStream(ctx, st, soundPlayer, nil, nil)
}

// runEventStream closes listening once the hub sends events for the first time.
// It reads everything when readAgain says so, but not before that.
func (b *clientBackend) runEventStream(ctx context.Context, st *state.AppState, soundPlayer *theme.SoundPlayer, listening chan struct{}, readAgain <-chan struct{}) error {
	if st == nil {
		return errors.New("app state is required")
	}

	refresher := newCDCRefresher(ctx, b, st)
	defer refresher.stop()
	evBatcher := newUIEventBatcher(ctx, b, st, soundPlayer)
	defer evBatcher.stop()
	b.mu.Lock()
	b.refresher = refresher
	b.evBatcher = evBatcher
	missed := b.missed
	b.missed = nil
	b.mu.Unlock()
	for _, h := range missed {
		refresher.enqueue(h)
	}
	defer func() {
		b.mu.Lock()
		if b.refresher == refresher {
			b.refresher = nil
		}
		if b.evBatcher == evBatcher {
			b.evBatcher = nil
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

	rehydrate := make(chan struct{}, 1)
	defer close(rehydrate)
	bgWG.Add(1)
	go func(listening <-chan struct{}) {
		defer bgWG.Done()
		for {
			select {
			case _, ok := <-rehydrate:
				if !ok {
					return
				}
			case <-readAgain:
				select {
				case <-listening:
				case <-ctx.Done():
				}
			}
			_ = b.Hydrate(ctx, st)
		}
	}(listening)

	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		cli, streamHubKey, err := b.readyWithHubKey()
		if err != nil {
			if !sleepCtx(ctx, 200*time.Millisecond) {
				return ctx.Err()
			}
			continue
		}

		if cli.State() != client.StateConnected {
			needsRehydrate = true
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

		if listening != nil {
			close(listening)
			listening = nil
		}

		// Only now, as in startSession: the hub replays few changes, or none, so
		// one made between reading and listening would be missed.
		if needsRehydrate {
			needsRehydrate = false
			b.linkIsBack()
			select {
			case rehydrate <- struct{}{}:
			default: // one is waiting to start already
			}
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

			evBatcher.push(ev)

			if ev.Type == protocol.RealtimeHint && ev.Hint != nil {
				if ev.Hint.Table == protocol.TableThreads && ev.Hint.Op == protocol.HintDelete && strings.TrimSpace(ev.Hint.EntityID) != "" {
					b.deleteCachedThreadForHub(streamHubKey, ev.Hint.EntityID)
				}
				refresher.enqueue(*ev.Hint)
			} else if ev.Type == protocol.RealtimeDelta && ev.Delta != nil {
				switch ev.Delta.Kind {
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
		if d.RunEnd.Status == protocol.RunStatusCompleted && !st.QuietRunEnd(d.ThreadID, *d.RunEnd) && st.Sound == nil && soundPlayer != nil && st.Preferences.CompletionSound != "" {
			soundPlayer.Play(st.Preferences.CompletionSound)
		}
		if b.noteRunEnd(d.ThreadID, d.Timestamp) {
			b.tellOfRunEnd(st, d.ThreadID, *d.RunEnd)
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
		if b.noteRequest(req.Key(), true) {
			b.tellOfRequest(st, req, soundPlayer)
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

// --- Realtime UI Event Batcher ---

const (
	// realtimeBatchInterval paces live-window event stream flushes to ~60fps so
	// high-volume crew streaming yields to AppKit between frames.
	realtimeBatchInterval = 16 * time.Millisecond
	// maxRealtimeEventsPerDrain caps events applied in one live-window UI callback
	// so draining a burst never blocks the OS run loop.
	maxRealtimeEventsPerDrain = 128
	// maxPendingRealtimeEvents bounds the queued backlog if events outpace the UI.
	maxPendingRealtimeEvents = 4096
	// maxPendingRealtimeBytes bounds total buffered streaming text/output bytes.
	maxPendingRealtimeBytes = 4 * 1024 * 1024
	// maxCoalescedCommandChunk bounds accumulated command output per pending item.
	maxCoalescedCommandChunk = 256 * 1024
	// maxCDCKeysPerDrain caps CDC table callbacks applied in one live-window tick.
	maxCDCKeysPerDrain = 4
	// maxPendingCDCMessageKeys caps distinct queued thread message snapshots.
	maxPendingCDCMessageKeys = 16
)

func (b *clientBackend) markRealtimeBarrier(threadID string) uint64 {
	if b == nil || threadID == "" {
		return 0
	}
	b.mu.RLock()
	eb := b.evBatcher
	b.mu.RUnlock()
	if eb == nil {
		return 0
	}
	return eb.markBarrier(threadID)
}

func (b *clientBackend) realtimeDrainedTo(watermark uint64) bool {
	if b == nil || watermark == 0 {
		return true
	}
	b.mu.RLock()
	eb := b.evBatcher
	b.mu.RUnlock()
	if eb == nil {
		return true
	}
	return eb.drainedTo(watermark)
}

type eventCoalesceKey struct {
	evType   protocol.RealtimeEventKind
	kind     protocol.DeltaKind
	threadID string
	id       string
}

type queuedRealtimeEvent struct {
	gen uint64
	ev  protocol.RealtimeEvent
}

const maxInvalidatedCmdItems = 512

type uiEventBatcher struct {
	ctx         context.Context
	backend     *clientBackend
	state       *state.AppState
	soundPlayer *theme.SoundPlayer
	// forcePace overrides shouldPace in tests.
	forcePace bool

	mu                  sync.Mutex
	pending             []queuedRealtimeEvent
	pendingBytes        int
	nextGen             uint64
	appliedGen          uint64
	coalesce            map[eventCoalesceKey]int
	evictedCmdItems     map[state.ItemKey]struct{}   // to clear stale partial output on next drain
	invalidatedCmdItems map[state.ItemKey]struct{}   // those whose live tail was evicted; ignore append-only chunks until replace
	evictedHints        map[string]protocol.HintEvent // latest evicted hint per table so TableRev/DirtyTables never misses an invalidation
	notFull             chan struct{}
	scheduled           bool
	closed              bool
	lastDrain           time.Time
	timer               *time.Timer
}

func realtimeEventBytes(ev protocol.RealtimeEvent) int {
	if ev.Type != protocol.RealtimeDelta || ev.Delta == nil {
		return 0
	}
	d := ev.Delta
	n := len(d.Payload)
	if d.Text != nil {
		n += len(d.Text.Delta)
	}
	if d.Reasoning != nil {
		n += len(d.Reasoning.Delta)
	}
	if d.CommandOutput != nil {
		n += len(d.CommandOutput.Chunk)
	}
	if d.ToolActivity != nil {
		n += len(d.ToolActivity.Input) + len(d.ToolActivity.Preview) + len(d.ToolActivity.Error)
	}
	return n
}

func newUIEventBatcher(ctx context.Context, b *clientBackend, st *state.AppState, soundPlayer *theme.SoundPlayer) *uiEventBatcher {
	if ctx == nil {
		ctx = context.Background()
	}
	return &uiEventBatcher{
		ctx:         ctx,
		backend:     b,
		state:       st,
		soundPlayer: soundPlayer,
		notFull:     make(chan struct{}, 1),
	}
}

func (eb *uiEventBatcher) signalNotFull() {
	if eb.notFull == nil {
		return
	}
	select {
	case eb.notFull <- struct{}{}:
	default:
	}
}

func (eb *uiEventBatcher) shouldPace() bool {
	if eb.forcePace {
		return true
	}
	return eb.state != nil && eb.state.Window() != nil && !eb.backend.hasCustomDispatcher()
}

// markBarrier returns a local enqueue watermark and clears coalescing entries
// for threadID so post-snapshot deltas never coalesce into pre-snapshot ones.
func (eb *uiEventBatcher) markBarrier(threadID string) uint64 {
	eb.mu.Lock()
	defer eb.mu.Unlock()
	for k := range eb.coalesce {
		if k.evType == protocol.RealtimeDelta && k.threadID == threadID {
			delete(eb.coalesce, k)
		}
	}
	return eb.nextGen
}

func (eb *uiEventBatcher) drainedTo(watermark uint64) bool {
	eb.mu.Lock()
	defer eb.mu.Unlock()
	return eb.closed || eb.appliedGen >= watermark
}

// tryCoalesceLocked folds compatible streaming deltas and identical CDC hints
// into an existing pending entry so bursts stay small and memory stays bounded.
func (eb *uiEventBatcher) tryCoalesceLocked(ev protocol.RealtimeEvent) bool {
	switch ev.Type {
	case protocol.RealtimeHint:
		if ev.Hint == nil {
			return false
		}
		h := *ev.Hint
		if h.HostIsBack {
			return false // each host counts
		}
		key := eventCoalesceKey{
			evType:   protocol.RealtimeHint,
			threadID: h.Scopes.ThreadID,
			id:       h.Table + "\x00" + string(h.Op) + "\x00" + h.EntityID,
		}
		if idx, ok := eb.coalesce[key]; ok && idx < len(eb.pending) {
			prev := eb.pending[idx].ev.Hint
			if prev != nil && h.Seq >= prev.Seq {
				eb.pending[idx].ev.Hint = &h
			}
			return true
		}
		if eb.coalesce == nil {
			eb.coalesce = make(map[eventCoalesceKey]int)
		}
		eb.coalesce[key] = len(eb.pending)
		return false

	case protocol.RealtimeDelta:
		if ev.Delta == nil {
			return false
		}
		d := ev.Delta
		switch d.Kind {
		case protocol.DeltaTextDelta:
			if d.Text == nil {
				return false
			}
			key := eventCoalesceKey{evType: protocol.RealtimeDelta, kind: d.Kind, threadID: d.ThreadID, id: d.RunID + "\x00" + d.Text.MessageID}
			if idx, ok := eb.coalesce[key]; ok && idx < len(eb.pending) {
				// ID-less deltas only coalesce with the immediate tail so text
				// completion never jumps ahead of intervening reasoning chunks.
				if d.Text.MessageID == "" && idx != len(eb.pending)-1 {
					eb.coalesce[key] = len(eb.pending)
					return false
				}
				if prev := eb.pending[idx].ev.Delta; prev != nil && prev.Text != nil && !prev.Text.Done {
					if (prev.Text.Offset == nil && d.Text.Offset == nil) || (prev.Text.Offset != nil && d.Text.Offset != nil && *prev.Text.Offset+len(prev.Text.Delta) == *d.Text.Offset) {
						cp := *prev
						tcp := *prev.Text
						tcp.Delta += d.Text.Delta
						tcp.Done = d.Text.Done
						cp.Text = &tcp
						if d.Seq > cp.Seq {
							cp.Seq = d.Seq
						}
						if !d.Timestamp.IsZero() {
							cp.Timestamp = d.Timestamp
						}
						eb.pending[idx].ev.Delta = &cp
						eb.pendingBytes += len(d.Text.Delta)
						return true
					}
				}
			}
			if eb.coalesce == nil {
				eb.coalesce = make(map[eventCoalesceKey]int)
			}
			eb.coalesce[key] = len(eb.pending)
			return false

		case protocol.DeltaReasoningDelta:
			if d.Reasoning == nil {
				return false
			}
			key := eventCoalesceKey{evType: protocol.RealtimeDelta, kind: d.Kind, threadID: d.ThreadID, id: d.RunID + "\x00" + d.Reasoning.MessageID}
			if idx, ok := eb.coalesce[key]; ok && idx < len(eb.pending) {
				if d.Reasoning.MessageID == "" && idx != len(eb.pending)-1 {
					eb.coalesce[key] = len(eb.pending)
					return false
				}
				if prev := eb.pending[idx].ev.Delta; prev != nil && prev.Reasoning != nil && prev.Reasoning.SameThought(d.Reasoning) {
					if (prev.Reasoning.Offset == nil && d.Reasoning.Offset == nil) || (prev.Reasoning.Offset != nil && d.Reasoning.Offset != nil && *prev.Reasoning.Offset+len(prev.Reasoning.Delta) == *d.Reasoning.Offset) {
						cp := *prev
						rcp := *prev.Reasoning
						rcp.Delta += d.Reasoning.Delta
						cp.Reasoning = &rcp
						if d.Seq > cp.Seq {
							cp.Seq = d.Seq
						}
						if !d.Timestamp.IsZero() {
							cp.Timestamp = d.Timestamp
						}
						eb.pending[idx].ev.Delta = &cp
						eb.pendingBytes += len(d.Reasoning.Delta)
						return true
					}
				}
			}
			if eb.coalesce == nil {
				eb.coalesce = make(map[eventCoalesceKey]int)
			}
			eb.coalesce[key] = len(eb.pending)
			return false

		case protocol.DeltaCommandOutput:
			if d.CommandOutput == nil {
				return false
			}
			itemID := d.CommandOutput.ItemID
			item := state.ItemKey{ThreadID: d.ThreadID, ItemID: itemID}
			if _, invalid := eb.invalidatedCmdItems[item]; invalid {
				if !d.CommandOutput.Replace {
					// Live tail was evicted; ignore append-only suffixes until a
					// replacement arrives so partial text never masks OutputPreview.
					return true
				}
				delete(eb.invalidatedCmdItems, item)
			}
			key := eventCoalesceKey{evType: protocol.RealtimeDelta, kind: d.Kind, threadID: d.ThreadID, id: itemID}
			if idx, ok := eb.coalesce[key]; ok && idx < len(eb.pending) {
				if prev := eb.pending[idx].ev.Delta; prev != nil && prev.CommandOutput != nil {
					prevBytes := len(prev.CommandOutput.Chunk)
					cp := *prev
					ccp := *prev.CommandOutput
					if d.CommandOutput.Replace || len(d.CommandOutput.Chunk) >= maxCoalescedCommandChunk {
						chunk := d.CommandOutput.Chunk
						if len(chunk) > maxCoalescedCommandChunk {
							chunk = strings.Clone(chunk[len(chunk)-maxCoalescedCommandChunk:])
						}
						ccp.Chunk = chunk
						ccp.Replace = true
					} else if len(d.CommandOutput.Chunk) == 0 {
						if len(ccp.Chunk) > maxCoalescedCommandChunk {
							ccp.Chunk = strings.Clone(ccp.Chunk[len(ccp.Chunk)-maxCoalescedCommandChunk:])
							ccp.Replace = true
						}
					} else {
						keep := maxCoalescedCommandChunk - len(d.CommandOutput.Chunk)
						if len(ccp.Chunk) > keep {
							ccp.Chunk = ccp.Chunk[len(ccp.Chunk)-keep:]
							ccp.Replace = true
						}
						ccp.Chunk += d.CommandOutput.Chunk
					}
					cp.CommandOutput = &ccp
					if d.Seq > cp.Seq {
						cp.Seq = d.Seq
					}
					eb.pending[idx].ev.Delta = &cp
					eb.pendingBytes += len(ccp.Chunk) - prevBytes
					return true
				}
			}
			if eb.coalesce == nil {
				eb.coalesce = make(map[eventCoalesceKey]int)
			}
			eb.coalesce[key] = len(eb.pending)
			return false

		case protocol.DeltaToolActivity:
			if d.ToolActivity == nil {
				return false
			}
			key := eventCoalesceKey{evType: protocol.RealtimeDelta, kind: d.Kind, threadID: d.ThreadID, id: d.ToolActivity.ItemID}
			if idx, ok := eb.coalesce[key]; ok && idx < len(eb.pending) {
				if prev := eb.pending[idx].ev.Delta; prev != nil && prev.ToolActivity != nil {
					prevBytes := realtimeEventBytes(eb.pending[idx].ev)
					cp := *prev
					tacp := *prev.ToolActivity
					ta := d.ToolActivity
					tacp.Phase = ta.Phase
					if ta.Title != "" {
						tacp.Title = ta.Title
					}
					if ta.ToolName != "" {
						tacp.ToolName = ta.ToolName
					}
					if ta.Input != "" {
						tacp.Input = ta.Input
					}
					if ta.Preview != "" {
						tacp.Preview = ta.Preview
					}
					if ta.Error != "" {
						tacp.Error = ta.Error
					}
					if ta.DurationMs > 0 {
						tacp.DurationMs = ta.DurationMs
					}
					if len(ta.TouchedPath) > 0 {
						tacp.TouchedPath = ta.TouchedPath
					}
					cp.ToolActivity = &tacp
					if d.Seq > cp.Seq {
						cp.Seq = d.Seq
					}
					eb.pending[idx].ev.Delta = &cp
					eb.pendingBytes += realtimeEventBytes(eb.pending[idx].ev) - prevBytes
					return true
				}
			}
			if eb.coalesce == nil {
				eb.coalesce = make(map[eventCoalesceKey]int)
			}
			eb.coalesce[key] = len(eb.pending)
			return false

		default:
			// Lifecycle events establish an ordering barrier for this thread.
			for k := range eb.coalesce {
				if k.evType == protocol.RealtimeDelta && k.threadID == d.ThreadID {
					delete(eb.coalesce, k)
				}
			}
			return false
		}
	}
	return false
}

func isDroppableStreamingEvent(ev protocol.RealtimeEvent) bool {
	if ev.Type == protocol.RealtimeHint {
		// Never drop deletion hints: refreshThreads() alone doesn't replay
		// immediate client-side removals for deleted entities. Nor those that
		// have open chats reload.
		return ev.Hint != nil && ev.Hint.Op != protocol.HintDelete && !ev.Hint.HostIsBack
	}
	if ev.Type != protocol.RealtimeDelta || ev.Delta == nil {
		return false
	}
	switch ev.Delta.Kind {
	case protocol.DeltaTextDelta, protocol.DeltaReasoningDelta, protocol.DeltaCommandOutput, protocol.DeltaToolActivity:
		return true
	default:
		return false
	}
}

func overflowRecoveryHint(ev protocol.RealtimeEvent) (protocol.HintEvent, bool) {
	if ev.Type == protocol.RealtimeHint && ev.Hint != nil {
		return *ev.Hint, true
	}
	if ev.Type == protocol.RealtimeDelta && ev.Delta != nil && ev.Delta.ThreadID != "" {
		return protocol.HintEvent{
			Table:  protocol.TableMessages,
			Op:     protocol.HintUpdate,
			Scopes: protocol.HintScopes{ThreadID: ev.Delta.ThreadID},
		}, true
	}
	return protocol.HintEvent{}, false
}

func (eb *uiEventBatcher) evictOverflowLocked(recoveryHints *[]protocol.HintEvent) {
	for len(eb.pending) > maxPendingRealtimeEvents || eb.pendingBytes > maxPendingRealtimeBytes {
		dropIdx := -1
		for i, cand := range eb.pending {
			if isDroppableStreamingEvent(cand.ev) {
				dropIdx = i
				break
			}
		}
		if dropIdx < 0 {
			// Only lifecycle/deletion events remain; never drop them.
			return
		}
		dropped := eb.pending[dropIdx]
		eb.pendingBytes -= realtimeEventBytes(dropped.ev)
		if eb.pendingBytes < 0 {
			eb.pendingBytes = 0
		}
		if dropped.ev.Type == protocol.RealtimeHint && dropped.ev.Hint != nil {
			h := *dropped.ev.Hint
			if eb.evictedHints == nil {
				eb.evictedHints = make(map[string]protocol.HintEvent)
			}
			if prev, exists := eb.evictedHints[h.Table]; !exists || h.Seq >= prev.Seq {
				eb.evictedHints[h.Table] = h
			}
		}
		if dropped.ev.Type == protocol.RealtimeDelta && dropped.ev.Delta != nil && dropped.ev.Delta.Kind == protocol.DeltaCommandOutput && dropped.ev.Delta.CommandOutput != nil {
			item := state.ItemKey{ThreadID: dropped.ev.Delta.ThreadID, ItemID: dropped.ev.Delta.CommandOutput.ItemID}
			if eb.evictedCmdItems == nil {
				eb.evictedCmdItems = make(map[state.ItemKey]struct{})
			}
			eb.evictedCmdItems[item] = struct{}{}
			if eb.invalidatedCmdItems == nil {
				eb.invalidatedCmdItems = make(map[state.ItemKey]struct{})
			}
			if len(eb.invalidatedCmdItems) >= maxInvalidatedCmdItems {
				clear(eb.invalidatedCmdItems)
			}
			eb.invalidatedCmdItems[item] = struct{}{}
		}
		if h, ok := overflowRecoveryHint(dropped.ev); ok {
			*recoveryHints = append(*recoveryHints, h)
		}
		copy(eb.pending[dropIdx:], eb.pending[dropIdx+1:])
		eb.pending[len(eb.pending)-1] = queuedRealtimeEvent{}
		eb.pending = eb.pending[:len(eb.pending)-1]
		eb.coalesce = nil
	}
}

func (eb *uiEventBatcher) push(ev protocol.RealtimeEvent) {
	var recoveryHints []protocol.HintEvent
	for {
		eb.mu.Lock()
		if eb.closed {
			eb.mu.Unlock()
			return
		}
		// Apply backpressure on the event stream goroutine if the queue is full
		// of non-evictable lifecycle/deletion events.
		if eb.shouldPace() && !isDroppableStreamingEvent(ev) && len(eb.pending) >= maxPendingRealtimeEvents {
			eb.evictOverflowLocked(&recoveryHints)
			if len(eb.pending) >= maxPendingRealtimeEvents {
				ch := eb.notFull
				ctx := eb.ctx
				eb.mu.Unlock()
				if len(recoveryHints) > 0 {
					eb.backend.askFor(recoveryHints...)
					recoveryHints = nil
				}
				if ctx == nil || ch == nil {
					return
				}
				select {
				case <-ch:
					continue
				case <-ctx.Done():
					return
				}
			}
		}
		if !eb.tryCoalesceLocked(ev) {
			eb.nextGen++
			eb.pending = append(eb.pending, queuedRealtimeEvent{gen: eb.nextGen, ev: ev})
			eb.pendingBytes += realtimeEventBytes(ev)
		}
		if len(eb.pending) > maxPendingRealtimeEvents || eb.pendingBytes > maxPendingRealtimeBytes {
			eb.evictOverflowLocked(&recoveryHints)
		}
		break
	}
	if eb.scheduled {
		eb.mu.Unlock()
		if len(recoveryHints) > 0 {
			eb.backend.askFor(recoveryHints...)
		}
		return
	}
	eb.scheduled = true
	if eb.shouldPace() {
		if since := time.Since(eb.lastDrain); since < realtimeBatchInterval {
			delay := realtimeBatchInterval - since
			if eb.timer != nil {
				eb.timer.Stop()
			}
			eb.timer = time.AfterFunc(delay, eb.postDrain)
			eb.mu.Unlock()
			if len(recoveryHints) > 0 {
				eb.backend.askFor(recoveryHints...)
			}
			return
		}
	}
	eb.mu.Unlock()
	if len(recoveryHints) > 0 {
		eb.backend.askFor(recoveryHints...)
	}
	eb.postDrain()
}

func (eb *uiEventBatcher) postDrain() {
	eb.mu.Lock()
	if eb.closed {
		eb.scheduled = false
		eb.mu.Unlock()
		return
	}
	eb.mu.Unlock()
	eb.backend.dispatchUIQuiet(eb.state, eb.drain)
}

func (eb *uiEventBatcher) drain() {
	pace := eb.shouldPace()
	eb.mu.Lock()
	evictedCmds := eb.evictedCmdItems
	eb.evictedCmdItems = nil
	evictedHints := eb.evictedHints
	eb.evictedHints = nil
	var (
		evs     []queuedRealtimeEvent
		nextApp uint64
	)
	if pace && len(eb.pending) > maxRealtimeEventsPerDrain {
		evs = make([]queuedRealtimeEvent, maxRealtimeEventsPerDrain)
		copy(evs, eb.pending[:maxRealtimeEventsPerDrain])
		for _, q := range evs {
			eb.pendingBytes -= realtimeEventBytes(q.ev)
		}
		if eb.pendingBytes < 0 {
			eb.pendingBytes = 0
		}
		rem := len(eb.pending) - maxRealtimeEventsPerDrain
		copy(eb.pending[:rem], eb.pending[maxRealtimeEventsPerDrain:])
		clear(eb.pending[rem:])
		eb.pending = eb.pending[:rem]
		eb.coalesce = nil
		nextApp = evs[len(evs)-1].gen
	} else {
		evs = eb.pending
		eb.pending = nil
		eb.pendingBytes = 0
		eb.coalesce = nil
		nextApp = eb.nextGen
	}
	eb.mu.Unlock()
	eb.signalNotFull()

	for item := range evictedCmds {
		// Drop stale partial live output so the row falls back to the hub's
		// OutputPreview and on-demand full journal reader.
		eb.state.DropPartialOutput(item)
		eb.state.TouchThreadMessages(item.ThreadID)
	}
	for _, h := range evictedHints {
		eb.state.ApplyHint(h)
	}
	for _, q := range evs {
		eb.state.ApplyRealtimeEvent(q.ev)
		eb.backend.handleSideEffectsOnUI(eb.state, q.ev, eb.soundPlayer)
	}

	if pace {
		// Finish reactive work before starting the yield timer so the timer
		// measures idle headroom after MyGo's flush, not time spent flushing.
		ui.Flush()
	}

	eb.mu.Lock()
	if nextApp > eb.appliedGen {
		eb.appliedGen = nextApp
	}
	eb.lastDrain = time.Now()
	if len(eb.pending) == 0 || eb.closed {
		eb.scheduled = false
		eb.mu.Unlock()
		return
	}
	if pace {
		// Yield back to the OS run loop before applying the next batch so
		// MyGo's mainLoop.drain() never starves input or rendering.
		if eb.timer != nil {
			eb.timer.Stop()
		}
		eb.timer = time.AfterFunc(realtimeBatchInterval, eb.postDrain)
		eb.mu.Unlock()
		return
	}
	eb.mu.Unlock()
	eb.postDrain()
}

func (eb *uiEventBatcher) stop() {
	eb.mu.Lock()
	eb.closed = true
	if eb.timer != nil {
		eb.timer.Stop()
		eb.timer = nil
	}
	eb.pending = nil
	eb.pendingBytes = 0
	eb.coalesce = nil
	eb.evictedCmdItems = nil
	eb.invalidatedCmdItems = nil
	eb.evictedHints = nil
	eb.mu.Unlock()
	eb.signalNotFull()
}

// --- Debounced CDC Refresher ---

type cdcRefresher struct {
	ctx     context.Context
	cancel  context.CancelFunc
	backend *clientBackend
	state   *state.AppState

	mu      sync.Mutex
	pending map[string]protocol.HintEvent
	records []*hintRecord // see recordHints
	wakeCh  chan struct{}
	wg      sync.WaitGroup

	// uiMu coalesces pending CDC UI updates by key (latest-wins) so a slow UI
	// thread never accumulates stale multi-MB snapshots in MyGo's mainLoop.
	uiMu        sync.Mutex
	uiPending   map[string]func()
	uiOrder     []string
	uiScheduled bool
	uiClosed    bool
	uiTimer     *time.Timer
	// forceCoalesceUI enables latest-wins UI coalescing in headless tests.
	forceCoalesceUI bool

	// attempts counts per table how often a busy hub was asked again.
	attempts map[string]int

	// online has the other machines that were online in the last list of hosts, for
	// showHosts. The app's state may know of one sooner, as from connecting it.
	online map[string]bool
}

// hintRecord collects the hints that arrive during a hydration.
type hintRecord struct{ hints map[string]protocol.HintEvent }

// tableDaemonInfo is no table: it has the refresher read daemon.info again.
const tableDaemonInfo = "_daemon_info"

// maxAskAgain is how often a table is asked for again: after 1, 2, 4, 8 and 16
// seconds.
const maxAskAgain = 5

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

// RefreshPreferences reads the hub's preferences again, as a hint from the hub
// does. The refresher reads and applies them one at a time, so an older answer
// never follows a newer one.
func (b *clientBackend) RefreshPreferences() {
	b.askFor(protocol.HintEvent{Table: protocol.TablePreferences, Op: protocol.HintUpdate})
}

func (r *cdcRefresher) stop() {
	r.cancel()
	r.wg.Wait()
	r.uiMu.Lock()
	r.uiClosed = true
	if r.uiTimer != nil {
		r.uiTimer.Stop()
		r.uiTimer = nil
	}
	r.uiPending = nil
	r.uiOrder = nil
	r.uiMu.Unlock()
}

// dispatchCDC schedules fn on the UI thread using latest-wins coalescing per
// key on a live window, or directly via dispatchUIQuiet in headless/test mode.
func (r *cdcRefresher) dispatchCDC(key string, fn func()) {
	if fn == nil {
		return
	}
	if !r.forceCoalesceUI && (r.state == nil || r.state.Window() == nil || r.backend.hasCustomDispatcher()) {
		r.backend.dispatchUIQuiet(r.state, fn)
		return
	}
	r.uiMu.Lock()
	if r.uiClosed {
		r.uiMu.Unlock()
		return
	}
	if r.uiPending == nil {
		r.uiPending = make(map[string]func())
	}
	if _, exists := r.uiPending[key]; exists {
		// Preserve enqueue order so a newer update for key runs after older
		// updates to other keys that may overlap.
		if idx := slices.Index(r.uiOrder, key); idx >= 0 {
			r.uiOrder = slices.Delete(r.uiOrder, idx, idx+1)
		}
	}
	r.uiOrder = append(r.uiOrder, key)
	r.uiPending[key] = fn
	// Cap distinct pending per-thread message snapshots so background crew
	// refreshes cannot accumulate unboundedly across many threads.
	var reenqueue []protocol.HintEvent
	const msgPrefix = protocol.TableMessages + ":"
	if strings.HasPrefix(key, msgPrefix) {
		msgCount := 0
		for k := range r.uiPending {
			if strings.HasPrefix(k, msgPrefix) {
				msgCount++
			}
		}
		for msgCount > maxPendingCDCMessageKeys {
			evictIdx := slices.IndexFunc(r.uiOrder, func(k string) bool {
				return k != key && strings.HasPrefix(k, msgPrefix)
			})
			if evictIdx < 0 {
				break
			}
			evictedKey := r.uiOrder[evictIdx]
			r.uiOrder = slices.Delete(r.uiOrder, evictIdx, evictIdx+1)
			delete(r.uiPending, evictedKey)
			msgCount--
			reenqueue = append(reenqueue, protocol.HintEvent{
				Table:  protocol.TableMessages,
				Op:     protocol.HintUpdate,
				Scopes: protocol.HintScopes{ThreadID: strings.TrimPrefix(evictedKey, msgPrefix)},
			})
		}
	}
	if r.uiScheduled {
		r.uiMu.Unlock()
		for _, h := range reenqueue {
			r.enqueue(h)
		}
		return
	}
	r.uiScheduled = true
	r.uiMu.Unlock()
	for _, h := range reenqueue {
		r.enqueue(h)
	}
	r.backend.dispatchUIQuiet(r.state, r.drainUI)
}

// deferCDC re-queues key for the next paced drain tick unless a newer snapshot
// for key is already queued.
func (r *cdcRefresher) deferCDC(key string, fn func()) {
	if fn == nil {
		return
	}
	if !r.forceCoalesceUI && (r.state == nil || r.state.Window() == nil || r.backend.hasCustomDispatcher()) {
		r.backend.dispatchUIQuiet(r.state, fn)
		return
	}
	r.uiMu.Lock()
	if r.uiClosed {
		r.uiMu.Unlock()
		return
	}
	if r.uiPending == nil {
		r.uiPending = make(map[string]func())
	}
	if _, newer := r.uiPending[key]; !newer {
		r.uiPending[key] = fn
		r.uiOrder = append(r.uiOrder, key)
	}
	r.uiMu.Unlock()
}

func (r *cdcRefresher) drainUI() {
	pace := r.state != nil && r.state.Window() != nil && !r.backend.hasCustomDispatcher()
	r.uiMu.Lock()
	var (
		batchKeys []string
		batchFns  []func()
	)
	limit := len(r.uiOrder)
	if (pace || r.forceCoalesceUI) && limit > maxCDCKeysPerDrain {
		limit = maxCDCKeysPerDrain
	}
	if limit > 0 {
		batchKeys = append([]string(nil), r.uiOrder[:limit]...)
		batchFns = make([]func(), 0, limit)
		for _, key := range batchKeys {
			batchFns = append(batchFns, r.uiPending[key])
			delete(r.uiPending, key)
		}
		rem := len(r.uiOrder) - limit
		copy(r.uiOrder[:rem], r.uiOrder[limit:])
		clear(r.uiOrder[rem:])
		r.uiOrder = r.uiOrder[:rem]
	}
	r.uiMu.Unlock()

	for _, fn := range batchFns {
		if fn != nil {
			fn()
		}
	}

	if pace {
		ui.Flush()
	}

	r.uiMu.Lock()
	if len(r.uiOrder) == 0 || r.uiClosed {
		r.uiScheduled = false
		r.uiMu.Unlock()
		return
	}
	if pace {
		if r.uiTimer != nil {
			r.uiTimer.Stop()
		}
		r.uiTimer = time.AfterFunc(realtimeBatchInterval, func() {
			r.uiMu.Lock()
			closed := r.uiClosed
			r.uiMu.Unlock()
			if !closed {
				r.backend.dispatchUIQuiet(r.state, r.drainUI)
			}
		})
		r.uiMu.Unlock()
		return
	}
	r.uiMu.Unlock()
	r.backend.dispatchUIQuiet(r.state, r.drainUI)
}

func (r *cdcRefresher) enqueue(h protocol.HintEvent) {
	if h.Table == "" || h.Table == protocol.TableVisualArtifacts && h.Op == protocol.HintDelete {
		return // a deletion asks for nothing, and would take a change's place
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
	if r.pending == nil {
		r.pending = make(map[string]protocol.HintEvent)
	}
	keep := func(key string, h protocol.HintEvent) {
		r.pending[key] = h
		for _, rec := range r.records {
			rec.hints[key] = h
		}
	}
	keep(key, h)
	if changesThreads(h) { // now, as the next hint of its table takes its place
		keep(protocol.TableThreads, protocol.HintEvent{Table: protocol.TableThreads, Op: protocol.HintUpdate})
	}
	r.mu.Unlock()
	r.wake()
	if h.HostIsBack {
		r.askAll()
	}
}

// changesThreads reports whether h is about the folder or the tags that threads
// have, which come with the threads.
func changesThreads(h protocol.HintEvent) bool {
	switch h.Table {
	case protocol.TableFolderItems, protocol.TableThreadTags:
		return true
	case protocol.TableFolders, protocol.TableTags:
		return h.Op == protocol.HintDelete
	}
	return false
}

// askAll reads again what a host is asked for that is back: the open requests
// and the projects.
func (r *cdcRefresher) askAll() {
	r.enqueue(protocol.HintEvent{Table: protocol.TableProjects, Op: protocol.HintUpdate})
	r.enqueue(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Op: protocol.HintUpdate})
}

// showHosts shows the hosts, and asks one again that the hub couldn't reach until
// now. It may have answered some requests meanwhile.
func (r *cdcRefresher) showHosts(machines state.MachineAsk, res *protocol.HostListResult) {
	online, back := make(map[string]bool), false
	for _, h := range res.Hosts {
		if !h.IsLocal && h.Enabled && h.Status == protocol.HostStatusOnline {
			online[h.ID] = true
			back = back || !r.online[h.ID]
		}
	}
	r.online = online
	machines.Show(res, nil)
	if back {
		r.askAll()
	}
}

func (r *cdcRefresher) wake() {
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

			for key, hint := range batch {
				if r.ctx.Err() != nil {
					return
				}
				r.settle(key, hint, r.refreshTable(hint))
			}
		}
	}
}

// settle has a table read again later that a busy hub didn't answer for.
func (r *cdcRefresher) settle(key string, h protocol.HintEvent, err error) {
	if !worthAskingAgain(err) || r.attempts[key] >= maxAskAgain {
		delete(r.attempts, key)
		return
	}
	if r.attempts == nil {
		r.attempts = make(map[string]int)
	}
	first := r.backend.askAgainAfter
	if first <= 0 {
		first = time.Second
	}
	time.AfterFunc(first<<r.attempts[key], func() {
		if r.ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		if _, newer := r.pending[key]; !newer {
			r.pending[key] = h
		}
		r.mu.Unlock()
		r.wake()
	})
	r.attempts[key]++
}

// refreshTable reads what a hint is about and shows it. It returns what went
// wrong; the part that did arrive is shown all the same. Lists are cached before
// they are dispatched: from then on the UI thread owns them and changes them.
// The machines are saved once they show (MachineAsk).
func (r *cdcRefresher) refreshTable(h protocol.HintEvent) error {
	machines, reading := r.state.AskMachines(), r.state.StartMessageReadAsync(h.Scopes.ThreadID)
	epoch := r.state.HubEpoch()
	cli, hubKey, err := r.backend.readyWithHubKey()
	if err != nil {
		return err
	}
	machines.Hub = &clientBackend{pinnedTo: r.backend, activeHubKey: hubKey}
	ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
	defer cancel()

	var errs []error
	got := func(err error) bool {
		if err != nil {
			errs = append(errs, err)
		}
		return err == nil
	}

	switch h.Table {
	case tableDaemonInfo:
		if res, err := cli.DaemonInfo(ctx); got(err) && res != nil {
			info := *res
			r.dispatchCDC(tableDaemonInfo, func() {
				r.state.DaemonInfo = &info
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableProjects, protocol.TableProjectRepos, protocol.TableProjectSetups, protocol.TableEnvVars:
		read := r.state.StartProjectRead()
		res, err := cli.ProjectList(ctx, protocol.ProjectListParams{})
		if got(err) && res != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{projects: res.Projects, hasProjects: true})
			r.dispatchCDC(protocol.TableProjects, func() {
				r.state.ShowProjects(read, *res)
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableWorktrees:
		if res, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{}); got(err) && res != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{worktrees: res.Worktrees, hasWorktrees: true})
			worktrees := res.Worktrees
			r.dispatchCDC(protocol.TableWorktrees, func() {
				r.state.Worktrees = worktrees
				r.state.Touch(state.DomainData)
			})
		}
		read := r.state.StartProjectRead()
		if pres, err := cli.ProjectList(ctx, protocol.ProjectListParams{}); got(err) && pres != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{projects: pres.Projects, hasProjects: true})
			r.dispatchCDC(protocol.TableProjects, func() {
				r.state.ShowProjects(read, *pres)
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableThreads, protocol.TableRuns:
		asked := time.Now()
		res, err := cli.ThreadList(ctx, protocol.ThreadListParams{Limit: 500})
		if got(err) && res != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{threads: res.Threads, hasThreads: true})
			r.noteTurnEnds(cli, res.Threads)
		}
		subs, err := cli.ThreadList(ctx, subagentListParams)
		if got(err) && subs != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{subagents: subs.Threads, hasSubagents: true})
			r.noteTurnEnds(cli, subs.Threads)
		}
		caps, err := cli.CaptainList(ctx)
		if got(err) && caps != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{captains: caps.Captains, hasCaptains: true})
			r.backend.rosterSyncFor(r.state).trigger(rosterTargets(caps.Captains), epoch)
			r.noteTurnEnds(cli, caps.Captains)
		}
		// Show the lists together so a chat isn't asked for while its list
		// (in particular the subagents) is still on its way.
		r.dispatchCDC(protocol.TableThreads, func() {
			if r.state.HubEpoch() != epoch {
				return
			}
			if res != nil {
				r.state.ShowThreads(r.state.FilterThreadList(res.Threads, asked))
				tabChanged := syncOpenTabTitles(r.state)
				r.state.SyncPendingThreadFlags()
				r.backend.syncTray()
				if tabChanged {
					r.state.Touch(state.DomainThreads, state.DomainNav)
				}
			}
			if subs != nil {
				r.state.ShowSubagents(r.state.FilterThreadList(subs.Threads, asked))
				r.state.Touch(state.DomainThreads)
			}
			if caps != nil {
				r.state.ShowCaptains(r.state.FilterThreadList(caps.Captains, asked))
				r.state.UnrecordedCaptains = caps.Unrecorded
				r.state.SyncPendingThreadFlags()
				r.backend.syncTray()
			}
			if res != nil || subs != nil {
				r.state.RefreshOpenThreads()
			}
		})

	case protocol.TableLaunches:
		asked := time.Now()
		var res protocol.LaunchListResult
		if err := cli.Call(ctx, protocol.MethodLaunchList, nil, &res); got(err) {
			r.dispatchCDC(protocol.TableLaunches, func() { r.state.ApplyLaunches(res.Launches, asked) })
			// Launches finished meanwhile carry their threads as created.
			r.backend.refreshThreads()
		}

	case protocol.TableMessages, protocol.TableTurnItems, protocol.TableReplyActions:
		tid := h.Scopes.ThreadID
		if tid == "" {
			return nil
		}
		watermark := r.backend.markRealtimeBarrier(tid)
		params := protocol.MessageListParams{ThreadID: tid, Limit: 200, PageTurnItems: true}
		res, err := cli.MessageList(ctx, params)
		if got(err) && res != nil {
			r.backend.saveCachedMessagesForHub(hubKey, params, *res)
			msgKey := protocol.TableMessages + ":" + tid
			snapshot := *res
			var applyFn func()
			applyFn = func() {
				if watermark > 0 && !r.backend.realtimeDrainedTo(watermark) {
					// Wait for pre-snapshot realtime deltas to finish draining
					// through paced callbacks so older offset-less hubs never
					// append duplicate text after this snapshot lands.
					r.deferCDC(msgKey, applyFn)
					return
				}
				if reading.Apply(snapshot) == state.PageObsolete {
					r.enqueue(h)
				}
			}
			r.dispatchCDC(msgKey, applyFn)
		}

	case protocol.TableRuntimeRequests:
		tid := h.Scopes.ThreadID
		asked, gen := r.state.RequestsSeq(), r.state.NextRequestSnapshotGen()
		params := protocol.RequestListParams{ThreadID: tid}
		if tid == "" {
			params.Status = protocol.RequestStatusPending
		}
		res, err := cli.RequestList(ctx, params)
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableRuntimeRequests+":"+tid, func() {
				if tid != "" {
					r.state.ReconcileRuntimeRequests(tid, res.Requests, r.state.RequestsChangedSince(tid, asked))
				} else {
					r.state.ApplyPendingRequestSnapshot(res.Requests, res.FailedHostIDs, asked, gen)
				}
				// A list of one thread may be older than its newest request.
				r.backend.tellOfNewRequests(r.state, cli, false, func(id string) bool { return tid == "" && r.state.RequestsListed(id, res.FailedHostIDs) })
				r.backend.syncTray()
			})
		}

	case protocol.TableQueuedMessages:
		tid := h.Scopes.ThreadID
		if tid == "" {
			return nil
		}
		res, err := cli.MessageQueueList(ctx, tid)
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableQueuedMessages+":"+tid, func() {
				r.state.ShowQueue(tid, res.Items)
			})
		}

	case protocol.TableVisualArtifacts:
		if h.Op == protocol.HintDelete {
			return nil
		}
		if tid := strings.TrimSpace(h.Scopes.ThreadID); tid != "" {
			res, err := cli.VisualList(ctx, protocol.VisualListParams{ThreadID: tid})
			if got(err) && res != nil {
				visuals := res.Visuals
				r.dispatchCDC(protocol.TableVisualArtifacts+":"+tid, func() {
					r.state.ApplyVisualArtifacts(tid, visuals)
				})
			}
		} else if id := strings.TrimSpace(h.EntityID); id != "" {
			res, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: id})
			if got(err) && res != nil && res.Artifact.ID != "" {
				art := res.Artifact
				r.dispatchCDC(protocol.TableVisualArtifacts+":id:"+id, func() {
					r.state.ApplyVisualArtifacts(art.ThreadID, []protocol.VisualArtifact{art})
				})
			}
		}

	case protocol.TableFolders, protocol.TableFolderItems:
		res, err := cli.FolderList(ctx)
		if got(err) && res != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{folders: res.Folders, hasFolders: true})
			r.dispatchCDC(protocol.TableFolders, func() {
				r.state.Folders = res.Folders
				r.state.Touch(state.DomainData, state.DomainSidebar)
			})
		}

	case protocol.TableTags, protocol.TableThreadTags:
		res, err := cli.TagList(ctx)
		if got(err) && res != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{tags: res.Tags, hasTags: true})
			r.dispatchCDC(protocol.TableTags, func() {
				r.state.Tags = res.Tags
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableIssues, protocol.TableIssueComments, protocol.TableIssueRelations:
		res, err := cli.IssueList(ctx, protocol.IssueListParams{})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableIssues, func() {
				r.state.ShowIssueList(res)
				r.state.Touch(state.DomainData)
			})
		} else if err != nil && r.ctx.Err() == nil {
			// A key of its own: a list that still waits for the UI stays.
			r.dispatchCDC(protocol.TableIssues+":failed", func() {
				r.state.IssuesFailed(err)
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableIssueStates:
		res, err := cli.IssueStateList(ctx)
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableIssueStates, func() {
				r.state.SetIssueStates(res.States)
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableIssueLabels:
		res, err := cli.IssueLabelList(ctx)
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableIssueLabels, func() {
				r.state.SetIssueLabels(res.Labels)
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableAutomations, protocol.TableAutomationRuns:
		res, err := cli.AutomationList(ctx, protocol.AutomationListParams{})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableAutomations, func() {
				r.state.Automations = res.Automations
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableDriveVolumes, protocol.TableDriveEntries, protocol.TableDriveVersions:
		res, err := cli.DriveVolumeList(ctx, protocol.DriveVolumeListParams{})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableDriveVolumes, func() {
				r.state.DriveVolumes = res.Volumes
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableMemoryTopics:
		res, err := cli.MemoryList(ctx, memoryListParams)
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableMemoryTopics, func() {
				r.state.MemoryTopics = res.Topics
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableSkills:
		res, err := cli.SkillList(ctx, protocol.SkillListParams{})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableSkills, func() {
				r.state.Skills = res.Skills
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableMCPServers:
		res, err := cli.MCPList(ctx, protocol.MCPListParams{})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableMCPServers, func() {
				r.state.MCPServers = res.Servers
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableProviders:
		res, err := cli.ProviderList(ctx)
		if got(err) && res != nil {
			if len(res.Providers) > 0 {
				r.backend.saveProviderCache(r.backend.activeHubKeySnapshot(), res.Providers)
			}
			r.dispatchCDC(protocol.TableProviders, func() {
				r.state.SetProviders(res.Providers)
				r.state.ReloadRateLimits(time.Now()) // Somebody may have signed in or out.
			})
		}

	case protocol.TablePreferences, protocol.TableCustomThemes:
		themesRes, themesErr := cli.SettingsThemeList(ctx)
		got(themesErr)
		if themesErr == nil && themesRes != nil {
			themes := themesRes.Themes
			r.dispatchCDC(protocol.TableCustomThemes, func() {
				r.state.CustomThemes = themes
				r.state.Touch(state.DomainTheme, state.DomainData)
			})
		}
		asked := r.state.PreferencesSeq()
		res, err := cli.SettingsGet(ctx)
		if got(err) && res != nil {
			prefs := *res
			r.dispatchCDC(protocol.TablePreferences, func() {
				if !r.state.ApplyHubPreferences(prefs, asked) {
					// Saved meanwhile: this may be from before.
					time.AfterFunc(300*time.Millisecond, func() { r.enqueue(h) })
				}
				r.backend.markPrefsLoaded(cli)
				r.state.Touch(state.DomainTheme, state.DomainSidebar, state.DomainData)
			})
		}

	case protocol.TableUsage:
		from := time.Now().UTC().AddDate(0, 0, -30)
		to := time.Now().UTC()
		res, err := cli.UsageSummary(ctx, protocol.UsageSummaryParams{From: &from, To: &to})
		if got(err) && res != nil {
			u := *res
			r.dispatchCDC(protocol.TableUsage, func() {
				r.state.Usage = &u
				r.state.Touch(state.DomainData)
			})
		}

	case protocol.TableAccountPool:
		if res, err := cli.PoolStatus(ctx); got(err) && res != nil {
			r.dispatchCDC(protocol.TableAccountPool, func() { r.state.SetPoolStatus(res) })
		}

	case protocol.TableNotifications:
		res, err := cli.SettingsNotificationList(ctx, protocol.SettingsNotifListParams{Limit: 100})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableNotifications, func() { r.state.SyncNotifications(res.Notifications, true) })
		}

	case protocol.TableHosts:
		res, err := cli.HostList(ctx, protocol.HostListParams{IncludeDisabled: true})
		if got(err) && res != nil {
			r.dispatchCDC(protocol.TableHosts, func() { r.showHosts(machines, res) })
		}

	case protocol.TableSandboxes:
		if res, err := cli.SandboxList(ctx, protocol.SandboxListParams{}); got(err) && res != nil {
			r.dispatchCDC(protocol.TableSandboxes, func() { machines.Show(nil, res) })
		}
		if pres, err := cli.SandboxProviders(ctx); got(err) && pres != nil {
			r.backend.saveWorkspaceCacheForHub(hubKey, hydrateSnapshot{sandboxProviders: pres.Providers, hasSandboxProviders: true})
			providers := pres.Providers
			r.dispatchCDC("sandbox_providers", func() {
				r.state.SandboxProviders = providers
				r.state.Touch(state.DomainData)
			})
		}
		if hres, err := cli.HostList(ctx, protocol.HostListParams{IncludeDisabled: true}); got(err) && hres != nil {
			r.dispatchCDC(protocol.TableHosts, func() { r.showHosts(machines, hres) })
		}
	}
	return errors.Join(errs...)
}

// askReopened asks the hub about the threads of reopened tabs that its lists don't
// have, and closes the tabs of those that are gone.
func (b *clientBackend) askReopened(ctx context.Context, st *state.AppState, cli *client.Client) {
	ids := st.ReopenedUnlisted()
	epoch := st.HubEpoch()
	for _, id := range ids {
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
			defer cancel()
			th, err := cli.ThreadGet(ctx, id)
			b.dispatchUI(st, func() {
				var rpcErr *protocol.RPCError
				switch {
				case st.HubEpoch() != epoch:
				case err == nil && th != nil:
					st.ReopenedIs(*th)
				case errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound:
					st.RemoveThread(id)
				default:
					st.ReopenedNoAnswer(id)
				}
			})
		}()
	}
}

func syncOpenTabTitles(st *state.AppState) bool {
	changed := false
	for i := range st.Tabs {
		if st.Tabs[i].Route.Kind == state.RouteThread && st.Tabs[i].Route.ID != "" {
			if th, ok := st.FindThread(st.Tabs[i].Route.ID); ok && strings.TrimSpace(th.Title) != "" && st.Tabs[i].Title != th.Title {
				st.Tabs[i].Title = th.Title
				changed = true
			}
		}
	}
	return changed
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
