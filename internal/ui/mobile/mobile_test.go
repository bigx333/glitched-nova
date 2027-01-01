package mobile

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/state/launchtest"
	"glitched-nova/internal/ui/theme"
)

// refusal is how the hub answers calls of method.
type refusal struct {
	method string
	err    error
}

type mockMobileBackend struct {
	sandboxAccount protocol.SandboxAccount
	afterPlan protocol.PermissionMode // what a thread gets back
	state.BaseBackend

	mu                sync.Mutex
	sent              []protocol.MessageSendParams
	sendRes           *protocol.MessageSendResult
	created           []protocol.ThreadCreateParams
	updated           []protocol.ThreadUpdateParams
	resolved          []protocol.RequestResolveParams
	refuse            *refusal
	checkpointAt      *time.Time // of what a rollback goes back to
	archived          []string
	archiveErr        error
	pinned            []string
	pinErr            error
	hostTest          protocol.HostTestResult
	moveHost          func() protocol.ThreadMoveHostResult
	moveHostErr       error
	stopped           []string
	rpcCalls          []rpcCallRecord
	prefsUpdated      []protocol.AppPreferences
	cliChecks         []protocol.ProviderCheckUpdatesParams
	cliUpdates        []protocol.CLIUpdateStatus
	cliUpdateReq      []protocol.ProviderUpdateCLIParams
	cliUpdateRes      map[string]protocol.ProviderUpdateCLIResult
	threads           []protocol.Thread
	projects          []protocol.Project
	createdProjects   []protocol.ProjectCreateParams
	providers         []protocol.ProviderInfo
	hosts             []protocol.Host
	sandboxes         []protocol.SandboxInstance
	boatOAuthStartRes *protocol.SandboxOAuthStatusResult
	captainCreateErr  error
	createThreadErr   error
	searchGHFunc      func(p protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error)
	browseDirsFunc    func(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error)
	inspectDirFunc    func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error)
	findCheckouts     []protocol.CheckoutInfo
	cloneFunc         func(p protocol.ProjectCloneParams) (protocol.ProjectCloneResult, error)
	promptSuggestions map[string]*protocol.PromptSuggestionDelta
	promptSugErr      error
	listMessagesCalls int
	listMessagesErr   error
	messages          map[string][]protocol.Message // what ListMessages returns
	files             []string                      // what a search for files finds
	archivedCrew      []protocol.Thread
	children          []protocol.Thread
	crew              []protocol.Thread
	crewErr           error // of the three above
	githubAccess      protocol.SandboxGitHubAccess
}

type rpcCallRecord struct {
	Method           string
	Params           any
	TimeoutRemaining time.Duration
}

func (m *mockMobileBackend) Call(ctx context.Context, method string, params any, result any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var remaining time.Duration
	if dl, ok := ctx.Deadline(); ok {
		remaining = time.Until(dl)
	}
	m.rpcCalls = append(m.rpcCalls, rpcCallRecord{Method: method, Params: params, TimeoutRemaining: remaining})
	if m.refuse != nil && method == m.refuse.method {
		return m.refuse.err
	}
	switch method {
	case protocol.MethodHostList:
		return copyJSON(protocol.HostListResult{Hosts: m.hosts}, result)
	case protocol.MethodThreadRollbackPreview:
		id := cmp.Or(params.(protocol.ThreadRollbackParams).CheckpointID, "cp-latest")
		return copyJSON(protocol.ThreadRollbackPreview{CheckpointID: id, CheckpointAt: m.checkpointAt, State: "seen", CopyLimit: 1 << 30, Files: []protocol.RollbackFile{{Path: "main.go", Action: protocol.RollbackChanges, Uncommitted: true}}}, result)
	case protocol.MethodThreadRollback:
		return copyJSON(protocol.ThreadRollbackResult{OK: true, Undo: &protocol.RollbackUndo{ID: "undo-1"}}, result)
	case protocol.MethodPushStatus:
		return copyJSON(protocol.PushStatus{
			Firebase: &protocol.PushFirebase{ProjectID: "a-firebase-project-with-a-long-name"}, KeyID: "0123456789abcdef0123456789abcdef01234567",
			Apple: &protocol.PushApple{KeyID: "ABC123DEFG", TeamID: "DEF123GHIJ"},
			Phones: []protocol.PushPhone{
				{ID: "p1", Name: "Pixel 11 Pro Fold of the living room", SignInID: "token-1", SeenAt: time.Now().Add(-2 * time.Hour), Problem: "Google can't take notifications right now."},
				{ID: "p2", Name: "Fold", SeenAt: time.Now()},
				{ID: "p3", Name: "iPhone", System: protocol.PushSystemIOS, SeenAt: time.Now()},
			},
		}, result)
	case protocol.MethodSandboxAccount:
		return copyJSON(m.sandboxAccount, result)
	case protocol.MethodSandboxGitHubAccess:
		return copyJSON(m.githubAccess, result)
	case protocol.MethodSearchFiles:
		return copyJSON(protocol.SearchResult{Files: m.files}, result)
	case protocol.MethodThreadList:
		p, _ := params.(protocol.ThreadListParams)
		var res protocol.ThreadListResult
		for _, t := range m.archivedCrew {
			if t.CaptainID == p.CaptainID && p.IncludeArchived && p.IncludeSubagent && p.HostID == "" {
				res.Threads = append(res.Threads, t)
			}
		}
		return errors.Join(m.crewErr, copyJSON(res, result))
	case protocol.MethodCaptainCrewList:
		return errors.Join(m.crewErr, copyJSON(protocol.ThreadListResult{Threads: m.crew}, result))
	case protocol.MethodThreadChildren:
		return errors.Join(m.crewErr, copyJSON(protocol.ThreadChildrenResult{Children: m.children}, result))
	case protocol.MethodSandboxList:
		return copyJSON(protocol.SandboxListResult{Sandboxes: m.sandboxes}, result)
	case protocol.MethodSandboxProviders:
		return copyJSON(protocol.SandboxProvidersResult{}, result)
	case protocol.MethodSandboxOAuthStart:
		if m.boatOAuthStartRes != nil {
			return copyJSON(m.boatOAuthStartRes, result)
		}
		return copyJSON(protocol.SandboxOAuthStatusResult{
			ProviderID: protocol.SandboxProviderBoat,
			Pending:    true,
		}, result)
	case protocol.MethodSandboxOAuthDisconnect:
		return copyJSON(protocol.OKResult{OK: true}, result)
	case protocol.MethodHostTest:
		return copyJSON(m.hostTest, result)
	case protocol.MethodSandboxStop:
		p, _ := params.(protocol.SandboxActionParams)
		return copyJSON(protocol.SandboxInstance{
			ID:         p.SandboxID,
			ProviderID: p.ProviderID,
			Name:       "boat-worker",
			State:      "stopped",
		}, result)
	case protocol.MethodSandboxStart:
		p, _ := params.(protocol.SandboxActionParams)
		return copyJSON(protocol.SandboxInstance{
			ID:         p.SandboxID,
			ProviderID: p.ProviderID,
			Name:       "boat-worker",
			State:      "running",
		}, result)
	case protocol.MethodThreadMoveHost:
		if m.moveHostErr != nil {
			return m.moveHostErr
		}
		if m.moveHost != nil {
			return copyJSON(m.moveHost(), result)
		}
	case protocol.MethodSandboxDelete:
		return copyJSON(protocol.OKResult{OK: true}, result)
	case protocol.MethodSandboxCreate:
		p, _ := params.(protocol.SandboxCreateParams)
		hostID := "host-mobile-sb-" + string(p.ProviderID)
		return copyJSON(protocol.SandboxCreateResult{
			Sandbox: protocol.SandboxInstance{
				ID:         "sb-mobile-" + string(p.ProviderID),
				ProviderID: p.ProviderID,
				HostID:     hostID,
				Name:       p.Name,
				State:      "running",
			},
			Host: &protocol.Host{
				ID:   hostID,
				Name: p.Name,
				Kind: protocol.HostKindSandbox,
			},
		}, result)
	case protocol.MethodLaunchStart:
		lp := params.(protocol.LaunchStartParams)
		if lp.Thread != nil {
			return launchtest.Finish(lp, result, m.createThreadLocked(*lp.Thread), nil)
		}
		p := *lp.Captain
		title := p.Title
		if title == "" {
			title = "Captain"
		}
		return launchtest.Finish(lp, result, protocol.Thread{
			ID:             "cap-mobile-1",
			Kind:           protocol.ThreadKindCaptain,
			Title:          title,
			HostID:         p.HostID,
			ProjectID:      p.ProjectID,
			WorktreeMode:   p.WorktreeMode,
			Branch:         p.Branch,
			ProviderID:     p.ProviderID,
			ModelID:        p.ModelID,
			Effort:         p.Effort,
			Speed:          p.Speed,
			PermissionMode: p.PermissionMode,
			Status:         protocol.ThreadStatusWorking,
			UpdatedAt:      time.Now(),
		}, m.captainCreateErr)
	case protocol.MethodProjectSearchGitHub:
		p, _ := params.(protocol.ProjectSearchGitHubParams)
		if m.searchGHFunc != nil {
			res, err := m.searchGHFunc(p)
			if err != nil {
				return err
			}
			return copyJSON(res, result)
		}
		return copyJSON(protocol.ProjectSearchGitHubResult{GHAvailable: true, GHAuthenticated: true}, result)
	case protocol.MethodProjectBrowseDirs:
		p, _ := params.(protocol.ProjectBrowseDirsParams)
		if m.browseDirsFunc != nil {
			res, err := m.browseDirsFunc(p)
			if err != nil {
				return err
			}
			return copyJSON(res, result)
		}
		return copyJSON(protocol.ProjectBrowseDirsResult{}, result)
	case protocol.MethodProjectInspectDir:
		p, _ := params.(protocol.ProjectInspectDirParams)
		if m.inspectDirFunc != nil {
			res, err := m.inspectDirFunc(p)
			if err != nil {
				return err
			}
			return copyJSON(res, result)
		}
		return copyJSON(protocol.ProjectInspectDirResult{}, result)
	case protocol.MethodProjectFindCheckout:
		return copyJSON(protocol.ProjectFindCheckoutsResult{Checkouts: m.findCheckouts}, result)
	case protocol.MethodProjectClone:
		p, _ := params.(protocol.ProjectCloneParams)
		if m.cloneFunc != nil {
			res, err := m.cloneFunc(p)
			if err != nil {
				return err
			}
			return copyJSON(res, result)
		}
		base := p.BaseDir
		if base == "" {
			base = "/srv/clones"
		}
		repoName := strings.TrimSuffix(path.Base(strings.TrimRight(p.RemoteURL, "/")), ".git")
		if repoName == "" || repoName == "." {
			repoName = "repo"
		}
		clonedPath := path.Join(base, repoName)
		return copyJSON(protocol.ProjectCloneResult{
			Path: clonedPath,
			Checkout: protocol.CheckoutInfo{
				Path:          clonedPath,
				RepoFullName:  normalizeRepoKey(p.RemoteURL),
				RemoteURL:     normalizeRepoURLForProject(p.RemoteURL),
				DefaultBranch: nonEmpty(p.Branch, "main"),
			},
		}, result)
	case protocol.MethodThreadPromptSuggestion:
		if m.promptSugErr != nil {
			return m.promptSugErr
		}
		p, _ := params.(protocol.IDParams)
		var sug *protocol.PromptSuggestionDelta
		if m.promptSuggestions != nil {
			sug = m.promptSuggestions[p.ID]
		}
		return copyJSON(protocol.ThreadPromptSuggestionResult{Suggestion: sug}, result)
	}
	return nil
}

func copyJSON(src, dst any) error {
	if dst == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

func (m *mockMobileBackend) ListThreads(_ context.Context, _ protocol.ThreadListParams) (protocol.ThreadListResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return protocol.ThreadListResult{Threads: m.threads, Total: len(m.threads)}, nil
}

func (m *mockMobileBackend) ListProjects(_ context.Context, _ protocol.ProjectListParams) (protocol.ProjectListResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return protocol.ProjectListResult{Projects: m.projects}, nil
}

func (m *mockMobileBackend) ListProviders(_ context.Context) (protocol.ProviderListResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return protocol.ProviderListResult{Providers: m.providers}, nil
}

func (m *mockMobileBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listMessagesCalls++
	if m.listMessagesErr != nil {
		return protocol.MessageListResult{}, m.listMessagesErr
	}
	return protocol.MessageListResult{Messages: m.messages[p.ThreadID]}, nil
}

func (m *mockMobileBackend) CreateThread(_ context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createThreadLocked(p), nil
}

func (m *mockMobileBackend) createThreadLocked(p protocol.ThreadCreateParams) protocol.Thread {
	m.created = append(m.created, p)
	if m.messages == nil {
		m.messages = make(map[string][]protocol.Message)
	}
	m.messages["th-created-1"] = []protocol.Message{{ID: "u-created-1", ThreadID: "th-created-1", Role: protocol.RoleUser, Status: "complete", Text: p.InitialPrompt}}
	return protocol.Thread{
		ID:             "th-created-1",
		Title:          p.InitialPrompt,
		HostID:         p.HostID,
		ProjectID:      p.ProjectID,
		ProviderID:     p.ProviderID,
		ModelID:        p.ModelID,
		Effort:         p.Effort,
		PermissionMode: p.PermissionMode,
		Status:         protocol.ThreadStatusWorking,
		UpdatedAt:      time.Now(),
	}
}

func (m *mockMobileBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updated = append(m.updated, p)
	if p.LeavePlan != nil {
		return protocol.Thread{ID: p.ID, PermissionMode: m.afterPlan}, nil
	}
	return protocol.Thread{ID: p.ID}, nil
}

func (m *mockMobileBackend) PinThread(_ context.Context, id string, pinned bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pinned = append(m.pinned, fmt.Sprint(id, " ", pinned))
	return m.pinErr
}

func (m *mockMobileBackend) ArchiveThread(_ context.Context, id string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.archived = append(m.archived, id)
	return m.archiveErr
}

func (m *mockMobileBackend) StopThread(_ context.Context, p protocol.ThreadStopParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = append(m.stopped, p.ThreadID)
	return nil
}

func (m *mockMobileBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, p)
	if m.refuse != nil && m.refuse.method == protocol.MethodMessageSend {
		return protocol.MessageSendResult{}, m.refuse.err
	}
	if m.sendRes != nil {
		return *m.sendRes, nil
	}
	return protocol.MessageSendResult{
		Run: &protocol.Run{ID: "run-1", ThreadID: p.ThreadID, Status: protocol.RunStatusRunning},
	}, nil
}

func (m *mockMobileBackend) ResolveRequest(_ context.Context, p protocol.RequestResolveParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolved = append(m.resolved, p)
	return nil
}

func (m *mockMobileBackend) UpdateSettings(_ context.Context, prefs protocol.AppPreferences) (protocol.AppPreferences, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prefsUpdated = append(m.prefsUpdated, prefs)
	return prefs, nil
}

func (m *mockMobileBackend) CheckCLIUpdates(_ context.Context, p protocol.ProviderCheckUpdatesParams) (*protocol.ProviderCheckUpdatesResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cliChecks = append(m.cliChecks, p)
	out := make([]protocol.CLIUpdateStatus, len(m.cliUpdates))
	copy(out, m.cliUpdates)
	return &protocol.ProviderCheckUpdatesResult{Updates: out}, nil
}

func (m *mockMobileBackend) UpdateProviderCLI(_ context.Context, p protocol.ProviderUpdateCLIParams) (*protocol.ProviderUpdateCLIResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cliUpdateReq = append(m.cliUpdateReq, p)
	key := p.HostID + "|" + p.Provider
	if m.cliUpdateRes != nil {
		if res, ok := m.cliUpdateRes[key]; ok {
			resCopy := res
			return &resCopy, nil
		}
	}
	return &protocol.ProviderUpdateCLIResult{
		Status: protocol.CLIUpdateStatus{
			HostID:    p.HostID,
			Provider:  p.Provider,
			Installed: "2.0.0",
			Latest:    "2.0.0",
			Available: false,
		},
	}, nil
}

type mockMobileHubs struct {
	mu       sync.Mutex
	added    []state.HubConnectParams
	switched []string
	saved    []state.HubProfileView
	activeID string
	st       *state.AppState // the app that it switches, as the real one does
}

func (h *mockMobileHubs) use(hub state.HubProfileView) {
	h.activeID = hub.ID
	if h.st != nil {
		h.st.SwitchToHub(hub)
		h.st.Connection, h.st.HubSwitching = state.ConnConnected, false
	}
}

func (h *mockMobileHubs) ListHubs(_ context.Context) ([]state.HubProfileView, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.saved, h.activeID, nil
}

func (h *mockMobileHubs) SwitchHub(_ context.Context, hubID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.switched = append(h.switched, hubID)
	to := state.HubProfileView{ID: hubID}
	for _, hub := range h.saved {
		if hub.ID == hubID {
			to = hub
		}
	}
	h.use(to)
	return nil
}

func (h *mockMobileHubs) AddAndConnectHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.added = append(h.added, params)
	prof := state.HubProfileView{
		ID:       "hub-vps-1",
		Name:     nonEmpty(params.Name, "Production VPS"),
		Kind:     "remote",
		Address:  params.Address,
		Hostname: "vps.tailnet",
		Platform: "linux",
		Arch:     "amd64",
		Version:  "0.10.0",
		Active:   true,
	}
	h.saved = append(h.saved, prof)
	h.use(prof)
	return prof, nil
}

func (h *mockMobileHubs) TestHub(_ context.Context, params state.HubConnectParams) (state.HubProfileView, error) {
	return state.HubProfileView{Name: params.Name, Address: params.Address, Kind: "remote"}, nil
}

func (h *mockMobileHubs) RemoveHub(_ context.Context, _ string) error { return nil }
func (h *mockMobileHubs) JoinCurrentHubAsPeer(_ context.Context, _ string) (protocol.Host, error) {
	return protocol.Host{}, nil
}

func advanceFrames(tt *ui.Tester, d time.Duration) {
	steps := max(int(d/(16*time.Millisecond)), 1)
	for range steps {
		tt.Advance(16 * time.Millisecond)
	}
}

func tapRect(tt *ui.Tester, r ui.Rect) {
	x := r.X + r.W/2
	y := r.Y + r.H/2
	tt.FingerDown(ui.Point{X: x, Y: y})
	tt.Frame()
	tt.FingerUp(ui.Point{X: x, Y: y})
	tt.Frame()
	tt.Frame()
}

func tapByLabel(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	r, ok := tt.Find(label)
	if !ok {
		t.Fatalf("could not find element with label %q", label)
	}
	tapRect(tt, r)
}

// pickEffort taps the level i of n on the slider of the model sheet.
func pickEffort(t *testing.T, tt *ui.Tester, i, n int) {
	t.Helper()
	slider, ok := tt.AccessByRole(ui.RoleSlider, "Effort")
	if !ok {
		t.Fatalf("no effort to pick; texts=%q", tt.Texts())
	}
	const inset = 10
	r := slider.Bounds
	tapRect(tt, ui.Rect{X: r.X + inset + (r.W-2*inset)*float32(i)/float32(n-1), Y: r.Y, H: r.H})
}

// newPhoneTester is a phone showing s, closed as t ends: the app's own signals
// would keep it to the end of the process.
func newPhoneTester(t testing.TB, st *state.AppState, s *Shell) *ui.Tester {
	tt := ui.NewTester(func() {
		RootView(st, s)
	}, 390, 844)
	t.Cleanup(tt.Close)
	tt.SetInsets(47, 0, 34, 0)
	tt.Frame()
	tt.Frame()
	return tt
}

func seededAppState(be *mockMobileBackend, hubs *mockMobileHubs) *state.AppState {
	st := state.NewAppState(be)
	st.Hubs, hubs.st = hubs, st
	st.Connection = state.ConnConnected
	st.ActiveHub = state.HubProfileView{
		ID:       "hub-vps-1",
		Name:     "Prod VPS",
		Kind:     "remote",
		Address:  "https://vps.tailnet:3773",
		Platform: "linux",
		Arch:     "amd64",
		Active:   true,
	}
	st.Projects = []protocol.Project{
		{
			ID:           "proj-1",
			Name:         "capy-swarm",
			RootPath:     "/srv/repos/capy-swarm",
			RepoIdentity: "https://github.com/acme/capy-swarm.git",
		},
	}
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Prod VPS", Kind: protocol.HostKindLocal, Status: protocol.HostStatusOnline, IsLocal: true, Platform: "linux", Arch: "amd64"},
		{ID: "host-boat-1", Name: "boat-worker", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64"},
	}
	st.Sandboxes = []protocol.SandboxInstance{
		{ID: "sb-1", ProviderID: protocol.SandboxProviderBoat, HostID: "host-boat-1", Name: "boat-worker", State: "running", Size: "default"},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:   "claude",
			Name: "Claude Code",
			Models: []protocol.ModelInfo{
				{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true, SupportsEffort: true},
			},
		},
		{
			ID:   "codex",
			Name: "Codex",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true, SupportsEffort: true},
			},
		},
		{
			ID:   "antigravity",
			Name: "Antigravity",
			Models: []protocol.ModelInfo{
				{ID: "gemini-2.5-pro", ProviderID: "antigravity", Name: "Gemini 2.5 Pro", Enabled: true, SupportsEffort: true},
			},
		},
	})
	now := time.Now()
	st.Threads = []protocol.Thread{
		{
			ID:             "th-1",
			Title:          "Deploy mobile shell",
			ProjectID:      "proj-1",
			ProviderID:     "claude",
			ModelID:        "claude-sonnet-4-5",
			PermissionMode: protocol.PermissionSupervised,
			Status:         protocol.ThreadStatusIdle,
			UpdatedAt:      now,
		},
	}
	st.Captains = []protocol.Thread{
		{
			ID:     "cap-1",
			Kind:   protocol.ThreadKindCaptain,
			Title:  "Release Captain",
			Status: protocol.ThreadStatusWorking,
			CaptainMeta: &protocol.CaptainMeta{
				Alias:       "Release Captain",
				Description: "Coordinates nightly builds",
				CrewIDs:     []string{"th-1"},
			},
			UpdatedAt: now,
		},
	}
	return st
}

func TestOnboardingHubPairingFlow(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := state.NewAppState(be)
	st.Hubs, hubs.st = hubs, st
	st.ActiveHub = state.DefaultLocalHubProfile()
	st.Connection = state.ConnDisconnected

	sh := NewShell()
	tt := newPhoneTester(t, st, sh)

	if _, ok := tt.Find("Connect to Glitched Nova"); !ok {
		t.Fatalf("expected onboarding heading 'Connect to Glitched Nova'")
	}

	sh.HubURL = "https://vps.tailnet:3773"
	sh.HubPairingCode = "NOVA-8421-9930"
	sh.HubName = "My VPS"
	tt.Frame()

	tapByLabel(t, tt, "Connect")
	tt.Frame()

	hubs.mu.Lock()
	added := append([]state.HubConnectParams(nil), hubs.added...)
	hubs.mu.Unlock()
	if len(added) != 1 {
		t.Fatalf("expected 1 AddAndConnectHub call, got %d", len(added))
	}
	if added[0].Address != "https://vps.tailnet:3773" || added[0].PairingCode != "NOVA-8421-9930" || !added[0].Activate {
		t.Fatalf("unexpected AddAndConnectHub params: %+v", added[0])
	}
	if !st.IsRemoteHub() || st.Connection != state.ConnConnected {
		t.Fatalf("expected connected remote hub after pairing, got hub=%+v conn=%v", st.ActiveHub, st.Connection)
	}
	if _, ok := tt.Find("Inbox"); !ok {
		t.Fatalf("expected transition to main 4-tab navigation shell after pairing")
	}
}

func TestFourTabNavigation(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)

	if sh.ActiveTab != TabInbox {
		t.Fatalf("expected initial tab TabInbox, got %d", sh.ActiveTab)
	}

	tapByLabel(t, tt, "Chat")
	if sh.ActiveTab != TabChat {
		t.Fatalf("expected TabChat after tapping Chat, got %d", sh.ActiveTab)
	}

	tapByLabel(t, tt, "Agents")
	if sh.ActiveTab != TabAgents {
		t.Fatalf("expected TabAgents after tapping Agents, got %d", sh.ActiveTab)
	}
	if _, ok := tt.Find("Release Captain, Running, 1 crew · Coordinates nightly builds, Remote hub · Prod VPS"); !ok {
		t.Fatalf("expected Captain row visible in Agents tab")
	}

	tapByLabel(t, tt, "More")
	if sh.ActiveTab != TabMore {
		t.Fatalf("expected TabMore after tapping More, got %d", sh.ActiveTab)
	}

	tapByLabel(t, tt, "Inbox")
	if sh.ActiveTab != TabInbox {
		t.Fatalf("expected TabInbox after tapping Inbox, got %d", sh.ActiveTab)
	}
}

func TestOpenThreadSendMessageAndBottomSheets(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.ActiveMessages["th-1"] = []protocol.Message{
		{ID: "m-1", ThreadID: "th-1", Role: protocol.RoleAssistant, Status: "complete", Text: "Ready on VPS."},
	}
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)

	// Open thread from Inbox via finger tap.
	r, ok := tt.Find("Deploy mobile shell, capy-swarm · Prod VPS · just now")
	if !ok {
		// Fallback: locate by prefix if time elapsed slightly
		for _, cand := range []string{"Deploy mobile shell"} {
			if r, ok = tt.Find(cand); ok {
				break
			}
		}
	}
	if !ok {
		t.Fatalf("could not find thread row in Inbox")
	}
	tapRect(tt, r)
	if sh.ActiveThreadID != "th-1" {
		t.Fatalf("expected ActiveThreadID=th-1 after tapping row, got %q", sh.ActiveThreadID)
	}

	// Open Model & Effort bottom sheet, pick High effort and GPT-5 Codex model.
	tapByLabel(t, tt, "Model Claude Sonnet 4.5 · Medium")
	if !sh.ModelSheetOpen {
		t.Fatalf("expected ModelSheetOpen=true")
	}
	advanceFrames(tt, 1*time.Second)

	pickEffort(t, tt, 2, 4)
	if sh.DraftEffort != protocol.EffortHigh {
		t.Fatalf("expected DraftEffort=high, got %q", sh.DraftEffort)
	}

	tapByLabel(t, tt, "OpenAI")
	tt.Frame()
	tapByLabel(t, tt, "GPT-5 Codex")
	advanceFrames(tt, 1*time.Second)
	if sh.DraftModelID != "gpt-5-codex" || sh.DraftProviderID != "codex" {
		t.Fatalf("expected codex/gpt-5-codex selected, got %q/%q", sh.DraftProviderID, sh.DraftModelID)
	}
	// It stays open as on the desktop, to choose an effort for the model.
	if !sh.ModelSheetOpen {
		t.Fatalf("expected ModelSheetOpen=true after selecting model")
	}
	sh.ModelSheetOpen = false
	sh.Sync()
	advanceFrames(tt, 1*time.Second)

	// Open Access bottom sheet, pick Full access. The end of its chip is under
	// the attach button.
	chip := findRect(t, tt, "Access Supervised")
	chip.W = findRect(t, tt, "Attach photos or files").X - chip.X
	tapRect(tt, chip)
	if !sh.AccessSheetOpen {
		t.Fatalf("expected AccessSheetOpen=true")
	}
	advanceFrames(tt, 1*time.Second)

	tapByLabel(t, tt, "Full access, Run commands and edit files without asking")
	advanceFrames(tt, 1*time.Second)
	if sh.DraftPermission != protocol.PermissionFullAccess {
		t.Fatalf("expected PermissionFullAccess, got %q", sh.DraftPermission)
	}

	// Send a message.
	sh.DraftText = "Ship Android APK build"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")

	be.mu.Lock()
	sent := append([]protocol.MessageSendParams(nil), be.sent...)
	be.mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("expected 1 SendMessage call, got %d", len(sent))
	}
	if sent[0].ThreadID != "th-1" || sent[0].Text != "Ship Android APK build" ||
		sent[0].ModelID != "gpt-5-codex" || sent[0].Effort != protocol.EffortHigh {
		t.Fatalf("unexpected SendMessage params: %+v", sent[0])
	}
	// The hub has the access from the picker, so the message doesn't name it.
	be.mu.Lock()
	picked := slices.ContainsFunc(be.updated, func(p protocol.ThreadUpdateParams) bool {
		return p.ID == "th-1" && p.PermissionMode != nil && *p.PermissionMode == protocol.PermissionFullAccess
	})
	be.mu.Unlock()
	if !picked || sent[0].PermissionMode != "" {
		t.Fatalf("access: the hub was told %v, the message says %q", picked, sent[0].PermissionMode)
	}

	// Tap Back button to return cleanly to Inbox.
	tapByLabel(t, tt, "Back")
	if sh.ActiveThreadID != "" || sh.ActiveTab != TabInbox {
		t.Fatalf("expected return to Inbox, got thread=%q tab=%d", sh.ActiveThreadID, sh.ActiveTab)
	}
}

type failedBoatMobileBackend struct {
	*mockMobileBackend
	timeout time.Duration
	waiting func()
}

func (b *failedBoatMobileBackend) SendMessage(ctx context.Context, _ protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	deadline, _ := ctx.Deadline()
	b.timeout = time.Until(deadline)
	b.waiting()
	return protocol.MessageSendResult{}, errors.New("resume failed")
}

func TestMobileBoatChatWake(t *testing.T) {
	be := &failedBoatMobileBackend{mockMobileBackend: &mockMobileBackend{}}
	st := seededAppState(be.mockMobileBackend, &mockMobileHubs{})
	st.Backend = be
	h := protocol.Host{ID: "host-boat", Name: "build", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusStopped, Enabled: true,
		Sandbox: &protocol.HostSandboxMeta{SandboxID: "vm", ProviderID: protocol.SandboxProviderBoat, SandboxState: "stopped"}}
	st.UpsertHost(h)
	th, _ := st.FindThread("th-1")
	th.HostID = h.ID
	sh := NewShell()
	sh.ActiveTab, sh.ActiveThreadID, sh.LastThreadID = TabChat, th.ID, th.ID
	tt := newPhoneTester(t, st, sh)
	tt.Frame()
	if _, ok := tt.Find("Project and host Sleeping · build · capy-swarm"); !ok || be.listMessagesCalls != 0 {
		t.Fatalf("sleeping chat made %d history calls, texts %q", be.listMessagesCalls, tt.Texts())
	}
	sh.DraftText = "Keep this message"
	sh.Sync()
	tt.Frame()
	be.waiting = func() {
		// Until the machine is up there is no turn to stop or to add to.
		sh2 := NewShell()
		sh2.ActiveTab, sh2.ActiveThreadID, sh2.LastThreadID, sh2.DraftText = TabChat, th.ID, th.ID, "A second message"
		sh2.Sync()
		tt2 := newPhoneTester(t, st, sh2)
		defer tt2.Close()
		if send, ok := tt2.AccessByRole(ui.RoleButton, "Send message"); !ok || !send.Disabled || tt2.HasText("Stop run") {
			t.Errorf("while waking: Send found %v, disabled %v; texts %q", ok, send.Disabled, tt2.Texts())
		}
	}
	tapByLabel(t, tt, "Send message")
	tt.Frame()
	const kept = "Send again: Keep this message"
	if _, ok := tt.Find(kept); !ok || be.timeout < 4*time.Minute || sh.DraftText != "" || len(st.ActiveMessages[th.ID]) != 0 {
		t.Fatalf("timeout %v, draft %q, messages %v", be.timeout, sh.DraftText, st.ActiveMessages[th.ID])
	}
	tapByLabel(t, tt, "Back")
	tapByLabel(t, tt, "Chat")
	if _, ok := tt.Find(kept); !ok {
		t.Fatal("failed message missing on Chat tab")
	}
	tapByLabel(t, tt, "New thread")
	sh.openThread(st, "cap-1")
	tt.Frame()
	if _, ok := tt.Find(kept); ok || sh.DraftText != "" {
		t.Fatal("failed message leaked into a different chat")
	}
	sh.openThread(st, th.ID)
	tt.Frame()
	if _, ok := tt.Find(kept); !ok {
		t.Fatal("failed message missing on return")
	}
	prevCalls := be.listMessagesCalls
	h.Status, h.Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	st.UpsertHost(h)
	tt.Frame()
	if _, ok := tt.Find("Project and host Awake · build · capy-swarm"); !ok || be.listMessagesCalls != prevCalls+1 {
		t.Fatalf("awake chat made %d history calls, texts %q", be.listMessagesCalls, tt.Texts())
	}
}

func TestTakeoverCardsPermissionAndEnvSecrets(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{
		{
			ID:       "req-perm-1",
			ThreadID: "th-1",
			Kind:     protocol.RequestKindPermission,
			Status:   protocol.RequestStatusPending,
			Title:    "Run shell command",
			ToolName: "bash",
			Command:  "go test ./...",
		},
		{
			ID:          "req-env-1",
			ThreadID:    "th-1",
			Kind:        protocol.RequestKindEnvRequest,
			Status:      protocol.RequestStatusPending,
			Title:       "API key required",
			Description: "Needed to query model endpoint",
			EnvFile:     ".env.local",
			EnvFields: []protocol.EnvRequestField{
				{Key: "OPENAI_API_KEY", URL: "https://platform.openai.com/api-keys", Secret: true, Required: true},
			},
		},
	}

	sh := NewShell()
	sh.ActiveThreadID = "th-1"
	sh.LastThreadID = "th-1"
	messagesLoaded(st, sh, "th-1")

	tt := newPhoneTester(t, st, sh)

	// 1. Resolve Permission takeover card with "Allow once".
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Allow once")
	advanceFrames(tt, stopGuard+50*time.Millisecond)

	// 2. Toggle reveal on masked EnvRequest input, populate secret, and tap "Save to Project".
	tapByLabel(t, tt, "Show OPENAI_API_KEY")
	if !sh.EnvRevealed["th-1/req-env-1:OPENAI_API_KEY"] {
		t.Fatalf("expected EnvRevealed toggled to true")
	}
	tapByLabel(t, tt, "Hide OPENAI_API_KEY")
	if sh.EnvRevealed["th-1/req-env-1:OPENAI_API_KEY"] {
		t.Fatalf("expected EnvRevealed toggled back to false")
	}

	save := func() int {
		if a, ok := tt.AccessNamed("Save to Project"); ok && !a.Disabled {
			tapByLabel(t, tt, "Save to Project")
		}
		be.mu.Lock()
		defer be.mu.Unlock()
		return len(be.resolved)
	}
	if n := save(); n != 1 {
		t.Fatal("a required secret was saved without a value")
	}
	sh.envDraftSig("th-1/req-env-1:OPENAI_API_KEY", "").Set("sk-mobile-secret")
	tt.Frame()
	save()

	be.mu.Lock()
	resolved := append([]protocol.RequestResolveParams(nil), be.resolved...)
	be.mu.Unlock()
	if len(resolved) != 2 {
		t.Fatalf("expected 2 ResolveRequest calls, got %d", len(resolved))
	}
	if resolved[0].ID != "req-perm-1" || resolved[0].Resolution.Decision != "allow" {
		t.Fatalf("unexpected permission resolution: %+v", resolved[0])
	}
	if resolved[1].ID != "req-env-1" || resolved[1].Resolution.Decision != "submit" ||
		resolved[1].Resolution.EnvValues["OPENAI_API_KEY"] != "sk-mobile-secret" || resolved[1].Resolution.EnvScope != protocol.EnvScopeProject {
		t.Fatalf("unexpected env resolution: %+v", resolved[1])
	}
	if _, leaked := sh.EnvDrafts["th-1/req-env-1:OPENAI_API_KEY"]; leaked {
		t.Fatalf("expected plaintext secret draft cleared after Save to Project")
	}
	if len(st.PendingRequestsFor("th-1")) != 0 {
		t.Fatalf("expected zero pending requests remaining, got %d", len(st.PendingRequestsFor("th-1")))
	}
}

func TestAppearanceAccentSwatchAndSandboxToggle(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	sh := NewShell()
	sh.OpenMachines()
	sh.MachinesFetched = true
	sh.HubsFetched = true

	tt := newPhoneTester(t, st, sh)

	// Tap Stop on running boat.dev sandbox.
	tapByLabel(t, tt, "Stop boat-worker")
	if len(st.Sandboxes) == 0 || st.Sandboxes[0].State != "stopped" {
		t.Fatalf("expected sandbox stopped after tapping Stop, got %+v", st.Sandboxes)
	}

	sh.openPage(settingsPage("appearance"), "")
	tt.Frame()
	tt.Frame()

	// Verify standalone Accent swatches are replaced by coordinated Themes presets with Glitched default.
	if tt.HasText("Accent") {
		t.Fatalf("expected standalone Accent row removed from mobile Appearance; texts=%q", tt.Texts())
	}
	if !tt.HasText("Themes") || !tt.HasText("Glitched Dark") || !tt.HasText("Glitched Light") {
		t.Fatalf("expected Themes presets rendered in mobile Appearance; texts=%q", tt.Texts())
	}

	// Toggle Dark theme mode and select Glitched Light, then restore Glitched Dark default.
	sh.scroll.ScrollTo(0, 5000)
	tt.Frame()
	tt.Frame()
	tapByLabel(t, tt, "Dark")
	if st.ThemeMode != "dark" || !st.DarkMode {
		t.Fatalf("expected dark mode enabled, got mode=%q dark=%v", st.ThemeMode, st.DarkMode)
	}

	sh.scroll.ScrollTo(0, 0)
	tt.Frame()
	tt.Frame()
	tapByLabel(t, tt, "Glitched Light")
	if st.Preferences.ActiveThemeID != "glitched-light" || st.ThemeMode != "light" {
		t.Fatalf("expected Glitched Light preset applied, got id=%q mode=%q", st.Preferences.ActiveThemeID, st.ThemeMode)
	}
	if st.ResolvedAccentColor() != theme.AccentByName("Violet") {
		t.Fatalf("expected resolved accent color to match Glitched Light violet")
	}

	tapByLabel(t, tt, "Glitched Dark")
	if st.Preferences.ActiveThemeID != theme.DefaultThemePresetID || !st.DarkMode {
		t.Fatalf("expected Glitched default theme restored, got id=%q dark=%v", st.Preferences.ActiveThemeID, st.DarkMode)
	}
	if st.HasCustomThemeColors() {
		t.Fatalf("expected Glitched default to use pure black dark canvas without custom overrides")
	}
	if want := theme.AccentByName(theme.DefaultAccentName); st.ResolvedAccentColor() != want {
		t.Fatalf("expected Glitched default accent %v, got %v", want, st.ResolvedAccentColor())
	}
	be.mu.Lock()
	prefsCount := len(be.prefsUpdated)
	be.mu.Unlock()
	if prefsCount < 2 {
		t.Fatalf("expected UpdateSettings called for theme mode and preset changes, got %d", prefsCount)
	}
}

func (m *mockMobileBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createdProjects = append(m.createdProjects, p)
	id := "proj-remote-1"
	if len(m.createdProjects) > 1 {
		id = fmt.Sprintf("proj-remote-%d", len(m.createdProjects))
	}
	proj := protocol.Project{
		ID:            id,
		HostID:        p.HostID,
		Name:          p.Name,
		RootPath:      p.RootPath,
		RepoIdentity:  p.RepoURL,
		DefaultBranch: p.DefaultBranch,
	}
	m.projects = append(m.projects, proj)
	return proj, nil
}

func TestClarifyTakeoverAndProjectSheet(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{
		{
			ID:       "req-clarify-1",
			ThreadID: "th-1",
			Kind:     protocol.RequestKindClarify,
			Status:   protocol.RequestStatusPending,
			Title:    "Choose target platform",
			Questions: []protocol.ClarifyQuestion{
				{
					ID:         "q1",
					Prompt:     "Which mobile build first?",
					AllowOther: true,
					Options: []protocol.ClarifyOption{
						{ID: "android", Label: "Android"},
						{ID: "ios", Label: "iOS"},
					},
				},
			},
		},
	}

	sh := NewShell()
	sh.ActiveThreadID = "th-1"
	sh.LastThreadID = "th-1"
	messagesLoaded(st, sh, "th-1")

	tt := newPhoneTester(t, st, sh)

	// Select "Android" option and confirm clarifying answer.
	tapByLabel(t, tt, "Android")
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Confirm")

	be.mu.Lock()
	resolved := append([]protocol.RequestResolveParams(nil), be.resolved...)
	be.mu.Unlock()
	if len(resolved) != 1 || resolved[0].ID != "req-clarify-1" ||
		resolved[0].Resolution.Decision != "confirm" ||
		len(resolved[0].Resolution.Answers["q1"]) != 1 ||
		resolved[0].Resolution.Answers["q1"][0] != "android" {
		t.Fatalf("unexpected clarify resolution: %+v", resolved)
	}

	// Open Project & Host sheet, switch to Browse, and attach a path on VPS.
	tapByLabel(t, tt, "Project and host Prod VPS · capy-swarm")
	if !sh.ProjectSheetOpen {
		t.Fatalf("expected ProjectSheetOpen=true")
	}
	advanceFrames(tt, 1*time.Second)

	tapByLabel(t, tt, "Browse")
	sh.RemotePathInput = "/srv/repos/nova-mobile"
	tt.Frame()
	tapByLabel(t, tt, "Attach project")
	advanceFrames(tt, 500*time.Millisecond)

	if sh.ProjectSheetOpen {
		t.Fatalf("expected ProjectSheetOpen=false after attaching path")
	}
	// The thread moves once its folder there is chosen.
	tapByLabel(t, tt, "New worktree")
	advanceFrames(tt, 500*time.Millisecond)
	be.mu.Lock()
	updated := slices.Clone(be.updated)
	be.mu.Unlock()
	if len(updated) != 1 || updated[0].ID != "th-1" || updated[0].ProjectID == nil || *updated[0].ProjectID != "proj-remote-1" {
		t.Fatalf("expected th-1 to move to proj-remote-1, got %+v", updated)
	}
}

func countText(tt *ui.Tester, text string) (n int) {
	for _, got := range tt.Texts() {
		if got == text {
			n++
		}
	}
	return n
}

// Plan is a switch beside the three modes, not a fourth one.
func TestMobileThreeModeAccessPickerNoPlanOnly(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.Threads[0].PermissionMode = protocol.PermissionPlan

	sh := NewShell()
	sh.ActiveThreadID = "th-1"
	sh.LastThreadID = "th-1"
	messagesLoaded(st, sh, "th-1")

	tt := newPhoneTester(t, st, sh)

	if _, ok := tt.Find("Access Plan"); !ok {
		t.Fatalf("expected the Plan thread to show 'Access Plan'; texts=%q", tt.Texts())
	}

	onPill := countText(tt, "Plan")
	chip, _ := tt.Find("Model Claude Sonnet 4.5 · Medium")
	tt.Scroll(chip.Center(), 500, 0) // The effort leaves no room for it.
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "Access Plan")
	advanceFrames(tt, 600*time.Millisecond)

	// PERM-13. Reading the access picker should explain each choice.
	for _, want := range []string{
		"Supervised", "Ask before file edits and most commands",
		"Auto-accept edits", "Edit files without asking; other actions may still ask",
		"Full access", "Run commands and edit files without asking",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected access option %q; texts=%q", want, tt.Texts())
		}
	}
	if countText(tt, "Plan") != onPill || tt.HasText("Plan only") {
		t.Fatalf("expected no Plan / Plan only option in mobile access picker; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Auto-accept edits, Edit files without asking; other actions may still ask")
	advanceFrames(tt, 600*time.Millisecond)
	if sh.DraftPermission != protocol.PermissionAutoEdit {
		t.Fatalf("expected PermissionAutoEdit, got %q", sh.DraftPermission)
	}
}

func TestMobileLabNamesAndFastSuperfastSpeedModes(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:   "claude",
			Name: "Claude Code",
			Models: []protocol.ModelInfo{
				{
					ID:         "claude-opus-4-6",
					ProviderID: "claude",
					Name:       "Claude Opus 4.6",
					Enabled:    true, SupportsEffort: true,
					Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast},
				},
			},
		},
		{
			ID:   "codex",
			Name: "Codex",
			Models: []protocol.ModelInfo{
				{
					ID:         "gpt-5-codex",
					ProviderID: "codex",
					Name:       "GPT-5 Codex",
					Enabled:    true, SupportsEffort: true,
					// No Speeds supported!
				},
			},
		},
		{
			ID:   "antigravity",
			Name: "Antigravity",
			Models: []protocol.ModelInfo{
				{
					ID:         "gemini-2.5-pro",
					ProviderID: "antigravity",
					Name:       "Gemini 2.5 Pro",
					Enabled:    true, SupportsEffort: true,
					Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast},
				},
			},
		},
	})
	st.Threads[0].ProviderID = "claude"
	st.Threads[0].ModelID = "claude-opus-4-6"

	sh := NewShell()
	sh.ActiveThreadID = "th-1"
	sh.LastThreadID = "th-1"
	messagesLoaded(st, sh, "th-1")

	tt := newPhoneTester(t, st, sh)

	// Open model sheet on Anthropic model that supports Fast + Superfast.
	tapByLabel(t, tt, "Model Claude Opus 4.6 · Medium")
	advanceFrames(tt, 600*time.Millisecond)

	// Verify real lab names (Anthropic, OpenAI, Antigravity) and Speed toggles.
	for _, want := range []string{"Anthropic", "OpenAI", "Antigravity", "Fast", "Superfast"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile model sheet; texts=%q", want, tt.Texts())
		}
	}

	// Pick Superfast -> calls UpdateThread with Speed=ultrafast and displays electric Speed Superfast pill.
	tapByLabel(t, tt, "Superfast")
	if sh.DraftSpeed != protocol.ModelSpeedUltrafast {
		t.Fatalf("expected DraftSpeed=ultrafast, got %q", sh.DraftSpeed)
	}
	be.mu.Lock()
	updCount := len(be.updated)
	var lastUpd protocol.ThreadUpdateParams
	if updCount > 0 {
		lastUpd = be.updated[updCount-1]
	}
	be.mu.Unlock()
	if updCount == 0 || lastUpd.Speed == nil || *lastUpd.Speed != protocol.ModelSpeedUltrafast {
		t.Fatalf("expected UpdateThread with Speed=ultrafast, got %+v", lastUpd)
	}

	// Close sheet and verify electric lightning pill + SendMessage carries Speed.
	sh.ModelSheetOpen = false
	sh.Sync()
	advanceFrames(tt, 1*time.Second)
	if _, ok := tt.Find("Speed Superfast"); !ok {
		t.Fatalf("expected electric 'Speed Superfast' pill in composer; texts=%q", tt.Texts())
	}

	sh.DraftText = "Run ultrafast build"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	be.mu.Lock()
	sent := append([]protocol.MessageSendParams(nil), be.sent...)
	be.mu.Unlock()
	if len(sent) != 1 || sent[0].Speed != protocol.ModelSpeedUltrafast {
		t.Fatalf("expected SendMessage with Speed=ultrafast, got %+v", sent)
	}

	// Switch to GPT-5 Codex (no Speeds supported) -> Speed resets to standard and toggles hide.
	tapByLabel(t, tt, "Model Claude Opus 4.6 · Medium")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "OpenAI")
	tt.Frame()
	tapByLabel(t, tt, "GPT-5 Codex")
	advanceFrames(tt, 600*time.Millisecond)
	if sh.DraftSpeed != protocol.ModelSpeedStandard {
		t.Fatalf("expected DraftSpeed cleared on unsupported model, got %q", sh.DraftSpeed)
	}
	findRect(t, tt, "Model GPT-5 Codex · Medium")
	if texts := tt.Texts(); slices.Contains(texts, "Superfast") || slices.Contains(texts, "Fast") {
		t.Fatalf("expected no Fast/Superfast toggles for model without Speeds; texts=%q", tt.Texts())
	}

	// Creating a new thread with Fast enabled passes Speed on CreateThread.
	sh.ModelSheetOpen = false
	sh.Sync()
	advanceFrames(tt, 1*time.Second)
	sh.ActiveThreadID = ""
	sh.ComposingNew = true
	sh.DraftProviderID = "antigravity"
	sh.DraftModelID = "gemini-2.5-pro"
	sh.DraftSpeed = protocol.ModelSpeedFast
	sh.Sync()
	tt.Frame()
	sh.DraftText = "Start fast thread"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	be.mu.Lock()
	created := append([]protocol.ThreadCreateParams(nil), be.created...)
	be.mu.Unlock()
	if len(created) != 1 || created[0].Speed != protocol.ModelSpeedFast {
		t.Fatalf("expected CreateThread with Speed=fast, got %+v", created)
	}
}

func TestMobileActivityBucketsSnoozeSettleAndCaptainsUntouched(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)
	st.Threads = []protocol.Thread{
		{ID: "th-inbox", Title: "Review PR", ProjectID: "proj-1", Status: protocol.ThreadStatusIdle, Disposition: protocol.DispositionOpen, UpdatedAt: now},
		{ID: "th-working", Title: "Build server", ProjectID: "proj-1", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-9", UpdatedAt: now},
		{ID: "cap-in-threads", Kind: protocol.ThreadKindCaptain, Title: "Nightly Captain", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
	}

	sh := NewShell()
	tt := newPhoneTester(t, st, sh)

	// Inbox shows normal open thread, NOT working thread and NOT Captain.
	if !tt.HasText("Review PR") {
		t.Fatalf("expected Review PR in Inbox; texts=%q", tt.Texts())
	}
	if tt.HasText("Build server") || tt.HasText("Nightly Captain") {
		t.Fatalf("expected working thread and Captain excluded from Inbox; texts=%q", tt.Texts())
	}

	// Working bucket shows working thread only.
	tapByLabel(t, tt, "Filter Working")
	if !tt.HasText("Build server") || tt.HasText("Review PR") {
		t.Fatalf("expected only Build server in Working bucket; texts=%q", tt.Texts())
	}

	// Return to Inbox and open Snooze sheet -> tap Later today.
	tapByLabel(t, tt, "Filter Inbox")
	tapByLabel(t, tt, "Snooze Review PR")
	advanceFrames(tt, 600*time.Millisecond)
	for _, want := range []string{"Later today", "Tomorrow", "Next week"} {
		if !tt.HasText(want) {
			t.Fatalf("expected snooze preset %q; texts=%q", want, tt.Texts())
		}
	}
	tapByLabel(t, tt, "Later today, "+computeMobileSnoozeUntil(time.Unix(1_000_000, 0), "later").Format("3:04 PM"))
	advanceFrames(tt, 1*time.Second)

	// Inbox is now empty -> exact copy "Inbox zero. Nothing needs you."
	if !tt.HasText("Inbox zero. Nothing needs you.") {
		t.Fatalf("expected 'Inbox zero. Nothing needs you.' empty state; texts=%q", tt.Texts())
	}

	// Switch to Snoozed bucket -> Review PR appears -> tap Back to inbox.
	tapByLabel(t, tt, "Filter Snoozed")
	if !tt.HasText("Review PR") {
		t.Fatalf("expected Review PR in Snoozed bucket; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Back to inbox Review PR")
	tt.Frame()

	// Return to Inbox -> Review PR is back -> tap Settle -> toast "Settled. Provisionally." and moves to Settled.
	tapByLabel(t, tt, "Filter Inbox")
	if !tt.HasText("Review PR") {
		t.Fatalf("expected Review PR back in Inbox; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Settle Review PR")
	tt.Frame()
	if len(st.Toasts) == 0 || st.Toasts[len(st.Toasts)-1].Title != "Settled. Provisionally." {
		t.Fatalf("expected 'Settled. Provisionally.' toast, got %+v", st.Toasts)
	}
	tapByLabel(t, tt, "Filter Settled")
	if !tt.HasText("Review PR") {
		t.Fatalf("expected Review PR in Settled bucket; texts=%q", tt.Texts())
	}

	// Captains remain completely untouched on the Agents tab.
	tapByLabel(t, tt, "Agents")
	if !tt.HasText("Release Captain") || !tt.HasText("Nightly Captain") {
		t.Fatalf("expected Captains untouched in Agents tab; texts=%q", tt.Texts())
	}
}

func TestMobileSettingsWindCompactCLIUpdatesAndUpdateSheet(t *testing.T) {
	be := &mockMobileBackend{
		cliUpdateRes: map[string]protocol.ProviderUpdateCLIResult{
			"host-vps|codex": {
				Busy: true,
			},
			"local|claude": {
				Status: protocol.CLIUpdateStatus{
					HostID:    "local",
					HostName:  "Prod VPS",
					Provider:  "claude",
					Installed: "1.5.0",
					Latest:    "1.5.0",
					Available: false,
				},
			},
		},
	}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	sh := NewShell()
	sh.OpenMachines()
	sh.MachinesFetched = true
	sh.HubsFetched = true

	tt := newPhoneTester(t, st, sh)

	sh.openPage(settingsPage("appearance"), "")
	tt.Frame()
	sh.scroll.ScrollTo(0, 5000)
	tt.Frame()
	tt.Frame()

	// 1. Unified Background mode selector (Wind default, no "New wind" reseed row).
	if got := st.ActiveBackgroundMode(); got != theme.BgEffectWind {
		t.Fatalf("expected default mobile background mode %q, got %q", theme.BgEffectWind, got)
	}
	tapByLabel(t, tt, "Aurora")
	if st.Preferences.BackgroundMode != theme.BgEffectAurora || st.Preferences.WindBackground {
		t.Fatalf("expected Aurora background mode persisted, got mode=%q wind=%v", st.Preferences.BackgroundMode, st.Preferences.WindBackground)
	}
	tapByLabel(t, tt, "Wind")
	if st.Preferences.BackgroundMode != theme.BgEffectWind || !st.Preferences.WindBackground {
		t.Fatalf("expected Wind background mode restored, got mode=%q wind=%v", st.Preferences.BackgroundMode, st.Preferences.WindBackground)
	}
	if tt.HasText("New wind") {
		t.Fatalf("expected no New wind reseed row on mobile")
	}

	sh.openPage(settingsPage("general"), "")
	tt.Frame()
	tt.Frame()

	// 2. Compact before cache expires & Check for CLI updates toggles.
	if !st.Preferences.CompactBeforeExpireEnabled() {
		t.Fatalf("expected CompactBeforeExpireEnabled default true")
	}
	tapByLabel(t, tt, "Toggle Compact before cache expires")
	if st.Preferences.CompactBeforeExpireEnabled() {
		t.Fatalf("expected CompactBeforeExpire toggled to false")
	}
	sh.scroll.ScrollTo(0, 5000)
	tt.Frame()
	tt.Frame()
	tapByLabel(t, tt, "Toggle Check for CLI updates")
	if st.Preferences.CheckCLIUpdatesEnabled() {
		t.Fatalf("expected CheckCLIUpdates toggled to false")
	}

	// 3. Check now with outdated CLIs (normal, busy, manual) does NOT auto-open sheet;
	// instead it surfaces the quiet header update icon, and tapping it opens the bottom sheet!
	be.cliUpdates = []protocol.CLIUpdateStatus{
		{HostID: "local", HostName: "Prod VPS", Provider: "claude", Installed: "1.4.0", Latest: "1.5.0", Available: true},
		{HostID: "host-vps", HostName: "GPU Node", Provider: "codex", Installed: "0.40.0", Latest: "0.42.0", Available: true},
		{HostID: "host-mac", HostName: "Mac Studio", Provider: "antigravity", Installed: "0.8.0", Latest: "0.9.0", Available: true, Manual: "Its Homebrew is another user's.", Command: []string{"brew", "upgrade", "antigravity"}},
	}
	tapByLabel(t, tt, "Check now")
	advanceFrames(tt, 300*time.Millisecond)

	if st.ShowCLIUpdatePopup || sh.CLIUpdateSheetOpen {
		t.Fatalf("expected mobile CLI update sheet NOT auto-opened on check, popup=%v sheet=%v", st.ShowCLIUpdatePopup, sh.CLIUpdateSheetOpen)
	}
	if !st.HasUndismissedCLIUpdates() {
		t.Fatalf("expected HasUndismissedCLIUpdates()=true")
	}
	// Clear toast so top header icon is unobstructed for tapping.
	st.Toasts = nil
	tt.Frame()
	if _, ok := tt.Find("CLI updates icon"); !ok {
		t.Fatalf("expected quiet header update icon in mobile top bar")
	}

	// Tap the header update icon to open the touch-friendly CLI update bottom sheet.
	tapByLabel(t, tt, "CLI updates icon")
	advanceFrames(tt, 600*time.Millisecond)

	if !st.ShowCLIUpdatePopup || !sh.CLIUpdateSheetOpen {
		t.Fatalf("expected mobile CLI update sheet open after tapping header icon, popup=%v sheet=%v", st.ShowCLIUpdatePopup, sh.CLIUpdateSheetOpen)
	}
	for _, want := range []string{"CLI updates available", "Anthropic", "Prod VPS", "v1.4.0 → v1.5.0", "OpenAI", "GPU Node", "v0.40.0 → v0.42.0", "Antigravity", "Mac Studio", "Its Homebrew is another user's.", "brew upgrade antigravity", "Copy command", "Update all"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile CLI update sheet; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Dismiss") {
		t.Fatalf("mobile CLI update sheet should not render Dismiss; texts=%q", tt.Texts())
	}

	// Tap Copy command on manual entry.
	tapByLabel(t, tt, "Copy command")
	if tt.Clipboard() != "brew upgrade antigravity" {
		t.Fatalf("expected clipboard 'brew upgrade antigravity', got %q", tt.Clipboard())
	}

	// Tap Update on first outdated entry (claude -> succeeds) then second (codex -> Busy -> shows Update when idle).
	tapByLabel(t, tt, "Update")
	tt.Frame()
	tapByLabel(t, tt, "Update")
	tt.Frame()
	if !tt.HasText("Update when idle") {
		t.Fatalf("expected 'Update when idle' button after Busy response; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Update when idle")
	tt.Frame()

	be.mu.Lock()
	reqs := append([]protocol.ProviderUpdateCLIParams(nil), be.cliUpdateReq...)
	be.mu.Unlock()
	if len(reqs) < 3 || !reqs[2].WhenIdle || reqs[2].Provider != "codex" {
		t.Fatalf("expected UpdateProviderCLI(WhenIdle: true) for codex, got %+v", reqs)
	}

	// Dismiss button is removed; closing the sheet clears ShowCLIUpdatePopup while keeping the update state.
	st.Toasts = nil
	tt.Frame()
	if tt.HasText("Dismiss") {
		t.Fatalf("expected no Dismiss button in mobile CLI update sheet; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	advanceFrames(tt, 1*time.Second)
	if st.ShowCLIUpdatePopup || sh.CLIUpdateSheetOpen {
		t.Fatalf("expected CLI update popup closed when sheet closes, popup=%v sheet=%v", st.ShowCLIUpdatePopup, sh.CLIUpdateSheetOpen)
	}
	if !st.HasUndismissedCLIUpdates() {
		t.Fatalf("expected HasUndismissedCLIUpdates()=true when sheet is closed")
	}
	if _, ok := tt.Find("CLI updates icon"); !ok {
		t.Fatalf("expected header update icon to remain visible after closing sheet")
	}
}

func TestMobileNewCaptainLaunchFlowAndNoPromote(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(t, st, sh)

	// Zero Promote UI on Agents tab.
	if tt.HasText("Promote") || tt.HasText("Promote Thread") {
		t.Fatalf("expected zero Promote UI on mobile Agents tab; texts=%q", tt.Texts())
	}

	// Tap New Captain to open the launch bottom sheet. It starts with Full access, whatever a new chat has.
	st.Hosts = append(st.Hosts, protocol.Host{
		ID: "host-gpu-1", Name: "gpu-node", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64",
	})
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}}}
	st.Projects = append(st.Projects, protocol.Project{ID: "proj-boat", HostID: "host-boat-1", Name: "on-the-boat", RootPath: "/workspace/on-the-boat"})
	st.Hosts[1].Enabled = true
	st.Preferences.DefaultPermissions = protocol.PermissionSupervised
	tapByLabel(t, tt, "New Captain")
	if !sh.NewCaptainSheetOpen {
		t.Fatalf("expected NewCaptainSheetOpen=true")
	}
	if sh.NewCaptainPermission != protocol.PermissionFullAccess {
		t.Fatalf("expected mobile New Captain to default to PermissionFullAccess, got %q", sh.NewCaptainPermission)
	}
	advanceFrames(tt, 600*time.Millisecond)

	for _, want := range []string{
		"New Captain",
		"Uses built-in Captain orchestration prompts automatically.",
		"Where it runs",
		"Project",
		"Model",
		"Access",
		"Full access",
		"Launch Captain",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile New Captain sheet; texts=%q", want, tt.Texts())
		}
	}
	for _, forbid := range []string{"Supervised", "Auto-accept edits", "Plan only", "Promote"} {
		if tt.HasText(forbid) {
			t.Fatalf("expected no %q in mobile New Captain sheet; texts=%q", forbid, tt.Texts())
		}
	}

	// New and existing sandboxes are offered, and neither the hub nor the paired gpu-node.
	for _, no := range []string{"Host Prod VPS", "Host gpu-node"} {
		if _, found := tt.Find(no); found {
			t.Fatalf("a Captain can't run on %q; texts=%q", no, tt.Texts())
		}
	}
	if sh.NewCaptainHostID != "cloud:boat" {
		t.Fatalf("expected a new cloud sandbox as the default, got %q", sh.NewCaptainHostID)
	}
	tapByLabel(t, tt, "Host boat-worker")
	tt.Frame()

	// Pick model GPT-5 Codex, keep optional name empty, and launch!
	openCaptainModels(t, tt)
	for _, want := range []string{"Anthropic", "OpenAI", "Antigravity"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in the model sheet; texts=%q", want, tt.Texts())
		}
	}
	tapByLabel(t, tt, "OpenAI")
	advanceFrames(tt, 300*time.Millisecond)
	tapByLabel(t, tt, "GPT-5 Codex")
	sh.modelSheetSig.Set(false)
	advanceFrames(tt, time.Second)
	tapByLabel(t, tt, "Launch Captain")
	advanceFrames(tt, 1*time.Second)

	be.mu.Lock()
	var capCalls []protocol.CaptainCreateParams
	for _, call := range be.rpcCalls {
		if p, ok := call.Params.(protocol.LaunchStartParams); ok && p.Captain != nil {
			capCalls = append(capCalls, *p.Captain)
		}
	}
	be.mu.Unlock()
	if len(capCalls) != 1 {
		t.Fatalf("expected 1 launch.start RPC call, got %d", len(capCalls))
	}
	got := capCalls[0]
	if got.HostID != "host-boat-1" || got.ProjectID != "proj-boat" || got.ProviderID != "codex" || got.ModelID != "gpt-5-codex" ||
		got.PermissionMode != protocol.PermissionFullAccess || !got.AutoStart {
		t.Fatalf("unexpected mobile CaptainCreateParams: %+v", got)
	}
	if sh.NewCaptainSheetOpen {
		t.Fatalf("expected NewCaptainSheetOpen closed after launch")
	}
	if sh.ActiveThreadID != "cap-mobile-1" {
		t.Fatalf("expected mobile Chat opened on new Captain thread cap-mobile-1, got %q", sh.ActiveThreadID)
	}

	// On the opened Captain thread in mobile Chat, the Access button shows its access and sending a message uses PermissionFullAccess.
	if th, ok := st.FindThread("cap-mobile-1"); ok {
		th.Status = protocol.ThreadStatusIdle
		st.Notify()
	}
	tt.Frame()
	findRect(t, tt, "Access Full access")
	for _, forbidLabel := range []string{"Access Supervised", "Access Auto-accept edits"} {
		if _, found := tt.Find(forbidLabel); found {
			t.Fatalf("the mobile Captain composer shows %q", forbidLabel)
		}
	}
	sh.DraftText = "Ship it"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	be.mu.Lock()
	sentCount := len(be.sent)
	var lastSent protocol.MessageSendParams
	if sentCount > 0 {
		lastSent = be.sent[sentCount-1]
	}
	be.mu.Unlock()
	if sentCount == 0 || lastSent.PermissionMode != "" {
		t.Fatalf("expected mobile Captain SendMessage without a PermissionMode, got count=%d last=%+v", sentCount, lastSent)
	}
}

func TestMobileNewCaptainCloudAutoSandboxOptionsAndLaunch(t *testing.T) {
	be := &mockMobileBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "glitched-nova",
			RootPath:      "/tmp/glitched-nova",
			RepoIdentity:  "https://github.com/acme/glitched-nova.git",
			DefaultBranch: "main",
		},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
		},
	})

	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := ui.NewTester(func() {
		RootView(st, sh)
	}, 393, 852)
	t.Cleanup(tt.Close)

	// Open New Captain sheet with 1 configured sandbox provider -> shows single "Cloud" pill.
	tapByLabel(t, tt, "New Captain")
	advanceFrames(tt, 600*time.Millisecond)

	if _, ok := tt.Find("Host Cloud"); !ok {
		t.Fatalf("expected 'Host Cloud' pill with 1 configured provider; texts=%q", tt.Texts())
	}

	if !tt.HasText("Claude Opus 4.6") {
		t.Fatalf("expected Claude Opus 4.6 still shown when Cloud selected; texts=%q", tt.Texts())
	}

	// Launch Captain -> asks the hub, which does all of the setup, and nothing else.
	tapByLabel(t, tt, "Launch Captain")
	advanceFrames(tt, 1*time.Second)

	be.mu.Lock()
	calls := be.rpcCalls
	be.mu.Unlock()
	if len(calls) != 1 || calls[0].Method != protocol.MethodLaunchStart {
		t.Fatalf("expected only launch.start, got %+v", calls)
	}
	capt := calls[0].Params.(protocol.LaunchStartParams).Captain
	if capt == nil || capt.HostID != "cloud:boat" || capt.ProjectID != "proj-1" {
		t.Fatalf("unexpected mobile cloud Captain launch: %+v", capt)
	}

	// With 2 configured remote sandbox providers -> shows separate "Cloud · <Provider>" pills.
	st.SandboxProviders = append(st.SandboxProviders, protocol.SandboxProviderInfo{
		ID: protocol.SandboxProviderID("custom"), Name: "Custom", Credentials: protocol.SandboxCredentialStatus{Configured: true},
	})
	sh.ActiveThreadID = ""
	sh.ActiveTab = TabAgents
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "New Captain")
	advanceFrames(tt, 600*time.Millisecond)
	if _, ok := tt.Find("Host Cloud · boat.dev"); !ok {
		t.Fatalf("expected 'Host Cloud · boat.dev' pill; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Host Cloud · custom"); !ok {
		t.Fatalf("expected 'Host Cloud · custom' pill; texts=%q", tt.Texts())
	}
}

func TestMobileNewCaptainRequiresProject(t *testing.T) {
	// 1. With 0 projects: hides "No project (Scratch)", shows inline helper message,
	//    disables Launch Captain, and tapping Launch does not call captain.create.
	be := &mockMobileBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
		},
	})

	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(t, st, sh)
	tapByLabel(t, tt, "New Captain")
	advanceFrames(tt, 600*time.Millisecond)

	if tt.HasText("No project (Scratch)") {
		t.Fatalf("expected 'No project (Scratch)' absent from mobile New Captain sheet; texts=%q", tt.Texts())
	}
	if _, found := tt.Find("Project Scratch"); found {
		t.Fatalf("expected cap-proj-scratch pill absent from mobile New Captain sheet")
	}
	if !tt.HasText("Add a project first to launch a Captain.") {
		t.Fatalf("expected inline message when 0 projects exist; texts=%q", tt.Texts())
	}
	launchInfo, ok := tt.AccessByRole(ui.RoleButton, "Launch Captain")
	if !ok {
		t.Fatalf("expected Launch Captain button in mobile New Captain sheet; texts=%q", tt.Texts())
	}
	if !launchInfo.Disabled {
		t.Fatalf("expected Launch Captain disabled when 0 projects exist, got %+v", launchInfo)
	}
	_ = tt.Click("Launch Captain")
	advanceFrames(tt, 300*time.Millisecond)
	be.mu.Lock()
	callCount := len(be.rpcCalls)
	be.mu.Unlock()
	if callCount != 0 {
		t.Fatalf("expected 0 RPC calls when launching mobile Captain with 0 projects, got %d", callCount)
	}

	// 2. Adding a project auto-selects it, enables Launch, and hides "No project (Scratch)".
	st.Projects = []protocol.Project{
		{ID: "proj-local-1", Name: "local-only-repo", RootPath: "/tmp/local-only-repo", DefaultBranch: "main"},
	}
	st.Notify()
	tt.Frame()
	if sh.NewCaptainProjectID != "proj-local-1" {
		t.Fatalf("expected mobile New Captain sheet to auto-select first project proj-local-1, got %q", sh.NewCaptainProjectID)
	}
	if tt.HasText("No project (Scratch)") {
		t.Fatalf("expected 'No project (Scratch)' absent even when projects exist; texts=%q", tt.Texts())
	}
	launchInfo, ok = tt.AccessByRole(ui.RoleButton, "Launch Captain")
	if !ok || launchInfo.Disabled {
		t.Fatalf("expected Launch Captain enabled after project exists, got ok=%v info=%+v", ok, launchInfo)
	}

	// 3. Selecting Cloud host for a project without a Git remote URL blocks launch with an inline error.
	tapByLabel(t, tt, "Host Cloud")
	tt.Frame()
	tapByLabel(t, tt, "Launch Captain")
	advanceFrames(tt, 300*time.Millisecond)
	if !strings.Contains(sh.NewCaptainError, "no Git remote URL") {
		t.Fatalf("expected NewCaptainError about missing Git remote URL, got %q", sh.NewCaptainError)
	}
	be.mu.Lock()
	callCount = len(be.rpcCalls)
	be.mu.Unlock()
	if callCount != 0 {
		t.Fatalf("expected 0 RPC calls when launching mobile cloud Captain without Git remote URL, got %d", callCount)
	}

	// 4. A sandbox that is disabled after it was chosen can't be used.
	st.Hosts = append(st.Hosts, protocol.Host{ID: "box", Name: "Box", Kind: protocol.HostKindSandbox})
	sh.NewCaptainHostID = "box"
	st.Notify()
	sh.touch()
	tt.Frame()
	if launchInfo, _ = tt.AccessByRole(ui.RoleButton, "Launch Captain"); !launchInfo.Disabled || !tt.HasText("Box is disabled. Choose another host.") {
		t.Fatalf("launch %+v; texts=%q", launchInfo, tt.Texts())
	}
}

func TestMobileSandboxHideOrphanCleanupAndExtendedTimeouts(t *testing.T) {
	be := &mockMobileBackend{captainCreateErr: context.DeadlineExceeded}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.Hosts = append(st.Hosts, protocol.Host{
		ID: "host-vps-1", Name: "dev-vps", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64",
	})
	for i := range st.Hosts {
		if st.Hosts[i].ID == "host-boat-1" {
			st.Hosts[i].Sandbox = &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb-1"}
		}
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.Sandboxes = nil

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ComposingNew = true
	sh.ProjectSheetOpen = true
	sh.DraftHostID = "host-boat-1" // stale sandbox host should normalize cleanly

	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, 600*time.Millisecond)

	// 1. Mobile Chat Project & Host sheet hides HostKindSandbox (boat-worker) and keeps Local, Cloud, and dev-vps.
	if _, found := tt.Find("Host boat-worker"); found {
		t.Fatalf("expected HostKindSandbox boat-worker hidden in mobile Project & Host sheet; texts=%q", tt.Texts())
	}
	if _, found := tt.Find("Host Cloud"); !found {
		t.Fatalf("expected Host Cloud pill in mobile Project & Host sheet; texts=%q", tt.Texts())
	}
	if _, found := tt.Find("Host dev-vps"); !found {
		t.Fatalf("expected paired remote machine dev-vps in mobile Project & Host sheet; texts=%q", tt.Texts())
	}
	if sh.DraftHostID != "cloud:boat" {
		t.Fatalf("expected stale boat sandbox DraftHostID normalized to cloud:boat, got %q", sh.DraftHostID)
	}

	// 2. Failed mobile cloud CaptainCreate triggers sandbox.delete cleanup, uses 4m timeout, and does not leak into AppState.
	shCap := NewShell()
	shCap.ActiveTab = TabAgents
	ttCap := newPhoneTester(t, st, shCap)
	tapByLabel(t, ttCap, "New Captain")
	if !shCap.NewCaptainSheetOpen {
		t.Fatalf("expected NewCaptainSheetOpen=true")
	}
	advanceFrames(ttCap, 600*time.Millisecond)
	if _, found := ttCap.Find("Host boat-worker"); found {
		t.Fatalf("expected HostKindSandbox boat-worker hidden in mobile New Captain sheet")
	}
	tapByLabel(t, ttCap, "Host Cloud")
	ttCap.Frame()
	tapByLabel(t, ttCap, "Launch Captain")
	advanceFrames(ttCap, 600*time.Millisecond)

	be.mu.Lock()
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodSandboxCreate || c.Method == protocol.MethodSandboxDelete {
			t.Fatalf("the phone must leave sandboxes to the hub, called %s", c.Method)
		}
	}
	be.mu.Unlock()
	if !ttCap.HasText("Setup failed") || !ttCap.HasText(context.DeadlineExceeded.Error()) {
		t.Fatalf("failed launch not shown: %q", ttCap.Texts())
	}

	// 3. Boat wake also allows time for archiving to finish.
	be.mu.Lock()
	be.rpcCalls = nil
	be.mu.Unlock()
	sh.projectSheetSig.Set(false)
	sh.OpenMachines()
	tt.Resize(390, 3000)
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "New sandbox")
	advanceFrames(tt, 600*time.Millisecond)
	tapByLabel(t, tt, "Create sandbox")
	advanceFrames(tt, 600*time.Millisecond)
	toggleSandboxState(st, sh, protocol.SandboxInstance{
		ID: "sb-1", ProviderID: protocol.SandboxProviderBoat, HostID: "host-boat-1", Name: "boat-worker", State: "stopped",
	}, true)

	be.mu.Lock()
	var createRem, startRem time.Duration
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodSandboxCreate {
			createRem = c.TimeoutRemaining
		}
		if c.Method == protocol.MethodSandboxStart {
			startRem = c.TimeoutRemaining
		}
	}
	be.mu.Unlock()
	if createRem < 3*time.Minute || startRem < state.BoatWakeTimeout-time.Second {
		t.Fatalf("unexpected mobile sandbox create (%v) or wake (%v) timeout", createRem, startRem)
	}
}

func TestMobileProviderCacheHydratesWithoutLoadingAndPersistsFresh(t *testing.T) {
	dataDir := t.TempDir()
	cachePath := filepath.Join(dataDir, client.ClientModelsCacheFileName)

	hub1Cached := []protocol.ProviderInfo{
		{
			ID:           "claude",
			Name:         "Claude Code",
			Available:    true,
			DefaultModel: "claude-sonnet-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Sonnet 4.6", Enabled: true, SupportsEffort: true},
			},
		},
	}
	hub2Cached := []protocol.ProviderInfo{
		{
			ID:           "codex",
			Name:         "Codex",
			Available:    true,
			DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5.4", ProviderID: "codex", Name: "GPT-5.4", Enabled: true, SupportsEffort: true},
			},
		},
	}
	if err := client.SaveProviderCache(cachePath, "hub-remote-1", hub1Cached); err != nil {
		t.Fatalf("SaveProviderCache(hub-remote-1): %v", err)
	}
	if err := client.SaveProviderCache(cachePath, "hub-remote-2", hub2Cached); err != nil {
		t.Fatalf("SaveProviderCache(hub-remote-2): %v", err)
	}

	freshProviders := []protocol.ProviderInfo{
		{
			ID:           "claude",
			Name:         "Claude Code",
			Available:    true,
			DefaultModel: "claude-opus-5-0",
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-5-0", ProviderID: "claude", Name: "Opus 5.0", Enabled: true, SupportsEffort: true},
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Sonnet 4.6", Enabled: true},
			},
		},
	}
	backend := &mockMobileBackend{providers: freshProviders}
	st := state.NewAppState(backend)
	st.Connection = state.ConnConnected
	st.ActiveHub = state.HubProfileView{ID: "hub-remote-1", Name: "VPS 1", Kind: "remote", Active: true}
	st.SavedHubs = []state.HubProfileView{
		st.ActiveHub,
		{ID: "hub-remote-2", Name: "VPS 2", Kind: "remote"},
	}

	sh := NewShell()
	sh.DataDir = dataDir

	// 1. First frame hydrates cached providers without setting ProvidersLoading = true.
	tt := ui.NewTester(func() {
		RootView(st, sh)
	}, 390, 844)
	t.Cleanup(tt.Close)
	tt.Frame()

	if !st.ProvidersLoaded || st.ProvidersLoading {
		t.Fatalf("expected cached providers loaded without ProvidersLoading, loaded=%v loading=%v", st.ProvidersLoaded, st.ProvidersLoading)
	}
	if len(st.Models) != 1 || st.Models[0].ID != "claude-sonnet-4-6" {
		t.Fatalf("expected cached hub-remote-1 model on Frame 1, got %+v", st.Models)
	}

	// 2. Refreshing from backend updates state and persists fresh providers to disk.
	refreshAll(st, sh)
	if len(st.Models) != 2 || st.Providers[0].DefaultModel != "claude-opus-5-0" {
		t.Fatalf("expected fresh providers after refreshAll, got providers=%+v models=%+v", st.Providers, st.Models)
	}
	persisted, ok := client.LoadProviderCache(cachePath, "hub-remote-1")
	if !ok || len(persisted) != 1 || persisted[0].DefaultModel != "claude-opus-5-0" || len(persisted[0].Models) != 2 {
		t.Fatalf("expected fresh providers persisted to disk, got (%+v, %v)", persisted, ok)
	}

	// 3. Hub switch resets state and hydrates target hub's cached providers cleanly.
	st.ResetForHubSwitch()
	st.ActiveHub = st.SavedHubs[1]
	if !sh.HydrateCachedProviders(st) {
		t.Fatal("expected HydrateCachedProviders(hub-remote-2) == true")
	}
	if !st.ProvidersLoaded || st.ProvidersLoading || len(st.Models) != 1 || st.Models[0].ID != "gpt-5.4" {
		t.Fatalf("expected hub-remote-2 cached model without loading flag, loaded=%v loading=%v models=%+v",
			st.ProvidersLoaded, st.ProvidersLoading, st.Models)
	}
}

func TestMobileCloudPickerSupportsGeminiClaudeAndCodex(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.Preferences.DefaultProviderID = "antigravity"
	st.Preferences.DefaultModelID = "gemini-2.5-pro"
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true, DefaultModel: "gemini-2.5-pro",
			Models: []protocol.ModelInfo{{ID: "gemini-2.5-pro", ProviderID: "antigravity", Name: "Gemini 2.5 Pro", Enabled: true, SupportsEffort: true}},
		},
		{
			ID: "claude", Name: "Claude", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
		},
		{
			ID: "codex", Name: "Codex", Available: true, Authenticated: true, DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{{ID: "gpt-5.4", ProviderID: "codex", Name: "GPT-5.4", Enabled: true, SupportsEffort: true}},
		},
	})

	// 1. Mobile New Captain sheet: Docker pill labeled "Docker" (never "Cloud"),
	// tapping Docker keeps Gemini, Claude, and Codex all selectable with no local-only note.
	shCap := NewShell()
	shCap.ActiveTab = TabAgents
	ttCap := newPhoneTester(t, st, shCap)
	tapByLabel(t, ttCap, "New Captain")
	advanceFrames(ttCap, 600*time.Millisecond)
	if shCap.NewCaptainProviderID != "antigravity" {
		t.Fatalf("expected Local mobile New Captain to start on antigravity default, got %q", shCap.NewCaptainProviderID)
	}
	if _, ok := ttCap.Find("Host Cloud"); ok {
		t.Fatalf("expected Docker-only mobile New Captain not to label Docker as 'Host Cloud'; texts=%q", ttCap.Texts())
	}
	tapByLabel(t, ttCap, "Host Docker")
	ttCap.Frame()
	if shCap.NewCaptainProviderID != "antigravity" || shCap.NewCaptainModelID != "gemini-2.5-pro" {
		t.Fatalf("expected Docker mobile New Captain to keep antigravity/gemini-2.5-pro, got %q/%q", shCap.NewCaptainProviderID, shCap.NewCaptainModelID)
	}
	openCaptainModels(t, ttCap)
	for lab, wantModel := range map[string]string{"Antigravity": "Gemini 2.5 Pro", "Anthropic": "Claude Opus 4.6", "OpenAI": "GPT-5.4"} {
		tapByLabel(t, ttCap, lab)
		ttCap.Frame()
		if !ttCap.HasText(wantModel) {
			t.Fatalf("expected %q selectable in Docker mobile New Captain models; texts=%q", wantModel, ttCap.Texts())
		}
	}
	if ttCap.HasText("Gemini (Antigravity) is available on Local Mac only.") {
		t.Fatalf("expected no local-only Gemini note in mobile New Captain sheet; texts=%q", ttCap.Texts())
	}

	// 2. Mobile Chat Project & Host sheet: tapping Docker preserves antigravity,
	// and opening the Model sheet shows Antigravity, Anthropic, and OpenAI with no local-only note.
	shChat := NewShell()
	shChat.ActiveTab = TabChat
	shChat.ComposingNew = true
	shChat.ProjectSheetOpen = true
	shChat.DraftProviderID = "antigravity"
	shChat.DraftModelID = "gemini-2.5-pro"
	ttChat := newPhoneTester(t, st, shChat)
	advanceFrames(ttChat, 600*time.Millisecond)

	tapByLabel(t, ttChat, "Host Docker")
	if shChat.DraftHostID != "" {
		t.Fatal("browsing Docker changed the composer before choosing a project")
	}
	tapByLabel(t, ttChat, "capy-swarm, /srv/repos/capy-swarm")
	ttChat.Frame()
	if shChat.DraftHostID != "cloud:docker" {
		t.Fatalf("expected DraftHostID=cloud:docker, got %q", shChat.DraftHostID)
	}
	if shChat.DraftProviderID != "antigravity" || shChat.DraftModelID != "gemini-2.5-pro" {
		t.Fatalf("expected Docker mobile chat draft to preserve antigravity/gemini-2.5-pro, got %q/%q", shChat.DraftProviderID, shChat.DraftModelID)
	}
	shChat.ProjectSheetOpen = false
	shChat.ModelSheetOpen = true
	shChat.Sync()
	advanceFrames(ttChat, 600*time.Millisecond)
	for lab, model := range map[string]string{"Antigravity": "Gemini 2.5 Pro", "Anthropic": "Claude Opus 4.6", "OpenAI": "GPT-5.4"} {
		tapByLabel(t, ttChat, lab)
		ttChat.Frame()
		if !ttChat.HasText(model) {
			t.Fatalf("expected %q of %s in Docker mobile Model sheet; texts=%q", model, lab, ttChat.Texts())
		}
	}
	if ttChat.HasText("Gemini (Antigravity) is available on Local Mac only.") {
		t.Fatalf("expected no local-only Gemini note in mobile Model sheet; texts=%q", ttChat.Texts())
	}
}

func TestMobileChatRendersErrorMessagesVisibly(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)
	const tid = "th-mobile-err"
	st.Threads = append(st.Threads, protocol.Thread{
		ID: tid, Title: "Mobile Error Thread", Status: protocol.ThreadStatusIdle, UpdatedAt: now,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID: "m-mob-err-1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "error",
			Text: "Provider binary agy not available in sandbox", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "m-mob-err-2", ThreadID: tid, Role: protocol.RoleAssistant, Status: "error",
			CreatedAt: now, UpdatedAt: now,
		},
	}
	be.messages = map[string][]protocol.Message{tid: st.ActiveMessages[tid]}

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ActiveThreadID = tid
	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	for _, want := range []string{
		"Run ended with an error.",
		"Provider binary agy not available in sandbox",
		"An unexpected error occurred during this run.",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q rendered visibly in mobile chat; texts=%q", want, tt.Texts())
		}
	}
}

func TestMobileCaptainErrorRowAndActionableChatBanner(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)

	const capID = "cap-mob-err-1"
	capTh := protocol.Thread{
		ID:        capID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Cloud Captain",
		Status:    protocol.ThreadStatusError,
		UpdatedAt: now,
	}
	st.UpsertThread(capTh)
	st.ThreadErrors[capID] = "boat sandbox healthz unreachable"
	st.ActiveMessages[capID] = []protocol.Message{
		{ID: "mob-u-1", ThreadID: capID, Role: protocol.RoleUser, Status: "complete", Text: "Deploy fix", CreatedAt: now, UpdatedAt: now},
	}
	be.messages = map[string][]protocol.Message{capID: st.ActiveMessages[capID]}

	// 1. Mobile Agents tab shows errored Captain with "Error · <detail>" subtitle.
	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	if !tt.HasText("Error · boat sandbox healthz unreachable") {
		t.Fatalf("expected mobile Captain row to show error detail subtitle; texts=%q", tt.Texts())
	}

	// 2. Opening the errored Captain renders actionable error banner with Retry and Delete Captain.
	tapByLabel(t, tt, "Cloud Captain, Error · boat sandbox healthz unreachable, Remote hub · Prod VPS")
	tt.Frame()
	if sh.ActiveThreadID != capID {
		t.Fatalf("expected tapping errored Captain row to open %s, got %q", capID, sh.ActiveThreadID)
	}
	for _, want := range []string{
		"Captain failed",
		"boat sandbox healthz unreachable",
		"Sandbox or host could not be reached.",
		"Retry",
		"Delete Captain",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile chat error banner; texts=%q", want, tt.Texts())
		}
	}

	// 3. Tapping Retry invokes MethodMessageRetry.
	tapByLabel(t, tt, "Retry")
	tt.Frame()
	var retried bool
	for _, call := range be.rpcCalls {
		if call.Method == protocol.MethodMessageRetry {
			if p, ok := call.Params.(protocol.MessageRetryParams); ok && p.ThreadID == capID && p.MessageID == "mob-u-1" {
				retried = true
			}
		}
	}
	if !retried {
		t.Fatalf("expected MethodMessageRetry called on mobile Retry tap, got %+v", be.rpcCalls)
	}

	// 4. Restore error status and tap Delete Captain -> invokes MethodThreadDelete and removes Captain.
	st.SetThreadStatus(capID, protocol.ThreadStatusError)
	st.ThreadErrors[capID] = "boat sandbox healthz unreachable"
	tt.Frame()

	tapByLabel(t, tt, "Delete Captain")
	tt.Frame()
	var deleted bool
	for _, call := range be.rpcCalls {
		if call.Method == protocol.MethodThreadDelete {
			if p, ok := call.Params.(protocol.ThreadDeleteParams); ok && p.ID == capID {
				deleted = true
			}
		}
	}
	if !deleted {
		t.Fatalf("expected MethodThreadDelete called on mobile Delete Captain tap, got %+v", be.rpcCalls)
	}
	if sh.ActiveThreadID != "" {
		t.Fatalf("expected mobile ActiveThreadID cleared after Delete Captain, got %q", sh.ActiveThreadID)
	}
	if _, ok := st.FindThread(capID); ok {
		t.Fatal("expected deleted Captain removed from AppState")
	}
}

func TestMobileSetupProgressCardAndImmediatePendingLaunch(t *testing.T) {
	be := &mockMobileBackend{}
	st := state.NewAppState(be)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{
			ID:            "proj-1",
			Name:          "glitched-nova",
			RootPath:      "/tmp/glitched-nova",
			RepoIdentity:  "https://github.com/acme/glitched-nova.git",
			DefaultBranch: "main",
		},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
		},
	})

	// 1. Mobile ChatView renders Setup Progress Card with live steps, detail, and skips ListMessages.
	pendingID := st.NextPendingLaunchID()
	now := time.Now()
	retried := 0
	st.StartPendingLaunch(&state.PendingLaunch{
		ID:            pendingID,
		Kind:          protocol.ThreadKindCaptain,
		Title:         "Mobile Cloud Captain",
		HostID:        "cloud:boat",
		HostLabel:     "Cloud · boat.dev",
		ProjectID:     "proj-1",
		ProjectName:   "glitched-nova",
		Branch:        "main",
		ProviderID:    "claude",
		ModelID:       "claude-opus-4-6",
		InitialPrompt: "Audit deployment health",
		StartedAt:     now.Add(-4 * time.Second),
		Steps: []state.LaunchStep{
			{Key: "sandbox", Label: "Setting up boat.dev sandbox", Detail: "Booting VM", Status: state.LaunchStepRunning, StartedAt: now.Add(-4 * time.Second)},
			{Key: "create_thread", Label: "Starting Captain", Status: state.LaunchStepPending},
		},
		RetryFn: func() {
			retried++
		},
	})

	sh := NewShell()
	sh.ActiveTab = TabAgents
	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	// Agents tab shows active step subtitle on pending Captain row.
	if !tt.HasText("Setting up boat.dev sandbox") {
		t.Fatalf("expected mobile Captain row to display active step subtitle; texts=%q", tt.Texts())
	}

	// Open the pending Captain chat.
	sh.openThread(st, pendingID)
	tt.Frame()

	for _, want := range []string{
		"Audit deployment health",
		"Setting up Cloud · boat.dev…",
		"Setting up boat.dev sandbox",
		"Booting VM",
		"Starting Captain",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile Setup Progress Card; texts=%q", want, tt.Texts())
		}
	}

	// Verify send button is disabled while pending and composer shows setup placeholder.
	if _, ok := tt.Find("Message"); !ok {
		t.Fatal("expected mobile composer input present")
	}

	// Fail pending launch -> shows error, recovery hint, Retry, and Dismiss.
	st.FailPendingLaunch(pendingID, "boat sandbox healthz unreachable")
	tt.Frame()
	for _, want := range []string{
		"Setup failed",
		"boat sandbox healthz unreachable",
		"Sandbox or host could not be reached.",
		"Retry",
		"Dismiss",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in failed mobile Setup Progress Card; texts=%q", want, tt.Texts())
		}
	}

	tapByLabel(t, tt, "Retry")
	if retried != 1 {
		t.Fatalf("expected mobile RetryFn invoked once, got %d", retried)
	}

	tapByLabel(t, tt, "Dismiss")
	tt.Frame()
	if st.PendingLaunch(pendingID) != nil {
		t.Fatal("expected pending launch removed on mobile Dismiss")
	}
	if sh.ActiveThreadID != "" {
		t.Fatalf("expected mobile ActiveThreadID cleared after Dismiss, got %q", sh.ActiveThreadID)
	}

	// 2. Starting a new thread from mobile Chat opens pending launch and swaps cleanly to the real created thread ID.
	sh.startNewThread(st)
	sh.DraftText = "Fix flaky tests"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Send message")
	tt.Frame()

	if sh.ActiveThreadID == "" || state.IsPendingLaunchID(sh.ActiveThreadID) {
		t.Fatalf("expected mobile new thread launch to complete and swap to real ID, got %q", sh.ActiveThreadID)
	}
	if len(st.MessagesFor(sh.ActiveThreadID)) != 1 || st.MessagesFor(sh.ActiveThreadID)[0].Text != "Fix flaky tests" {
		t.Fatalf("expected initial prompt migrated cleanly without duplicates, got %+v", st.MessagesFor(sh.ActiveThreadID))
	}
}

func TestMobileNeedsYouNotificationVisualAndCaptainAskTitle(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "canary.html")
	if err := os.WriteFile(file, []byte("<p>visual"), 0o644); err != nil {
		t.Fatal(err)
	}
	fileURL := "file://" + file

	capThread := protocol.Thread{
		ID:             "cap-mob-ask",
		Kind:           protocol.ThreadKindCaptain,
		Title:          "Deploy Captain",
		WorktreePath:   root,
		Status:         protocol.ThreadStatusWaiting,
		NeedsAttention: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	crewThread := protocol.Thread{
		ID:        "thr-mob-crew",
		Kind:      protocol.ThreadKindThread,
		Title:     "Build Worker",
		CaptainID: capThread.ID,
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	}
	st.Captains = append(st.Captains, capThread)
	st.Threads = append(st.Threads, capThread, crewThread)
	st.ActiveRequests[capThread.ID] = []protocol.RuntimeRequest{
		{
			ID:          "req-mob-1",
			ThreadID:    capThread.ID,
			Kind:        protocol.RequestKindClarify,
			Status:      protocol.RequestStatusPending,
			Title:       "Approve canary rollout",
			Description: "Choose rollout percentage for canary fleet.",
			CreatedAt:   now.Add(-10 * time.Minute),
			Questions: []protocol.ClarifyQuestion{
				{
					ID:         "q-canary",
					AllowOther: true,
					Options: []protocol.ClarifyOption{
						{ID: "p10", Label: "10% traffic", Recommended: true},
						{ID: "p50", Label: "50% traffic"},
					},
				},
			},
		},
		{
			ID:        "req-mob-2",
			ThreadID:  capThread.ID,
			Kind:      protocol.RequestKindClarify,
			Status:    protocol.RequestStatusPending,
			Title:     "Confirm alert channel",
			CreatedAt: now,
			Questions: []protocol.ClarifyQuestion{
				{ID: "q-chan", AllowOther: true, Options: []protocol.ClarifyOption{{ID: "ops", Label: "#ops"}}},
			},
		},
	}
	st.ActiveTurnItems[capThread.ID] = []protocol.TurnItem{
		{
			ID:            "ntf-mob-1",
			ThreadID:      capThread.ID,
			Kind:          protocol.TurnItemKindNotification,
			Phase:         protocol.TurnPhaseDone,
			Title:         "Agent completed: Build Worker",
			InputSummary:  `{"fromThreadId":"thr-mob-crew","status":"completed","summary":"Built release APK and verified checksums."}`,
			OutputPreview: "Built release APK.",
			CreatedAt:     now,
		},
		{
			ID:            "vis-mob-1",
			ThreadID:      capThread.ID,
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "html_render",
			OutputPreview: `{"kind":"html_visual","title":"Canary Metrics","description":"Latency and error rate chart","fileUrl":"` + fileURL + `"}`,
			CreatedAt:     now,
		},
	}

	sh := NewShell()
	sh.ActiveTab = TabAgents
	messagesLoaded(st, sh, capThread.ID)
	tt := newPhoneTester(t, st, sh)

	// 1. Mobile Agents tab Captain row displays the active pending request title.
	if !tt.HasText("Deploy Captain") || !tt.HasText("Approve canary rollout") {
		t.Fatalf("expected mobile Captain row to display pending request title; texts=%q", tt.Texts())
	}

	// Open Captain thread chat.
	sh.openThread(st, capThread.ID)
	tt.Frame()

	// 2. Devin-style Needs you 1/2 card renders lettered options, Recommended, Other, Dismiss, Confirm.
	for _, want := range []string{
		"Needs you", "1/2", "Approve canary rollout", "10m ago",
		"A", "10% traffic", "· Recommended", "B", "50% traffic", "C", "Other",
		"Dismiss", "Confirm",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in mobile Needs you card; texts=%q", want, tt.Texts())
		}
	}

	// Dismiss first request -> sends Decision="dismiss".
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Dismiss")
	be.mu.Lock()
	resolved := append([]protocol.RequestResolveParams(nil), be.resolved...)
	be.mu.Unlock()
	if len(resolved) != 1 || resolved[0].ID != "req-mob-1" || resolved[0].Resolution.Decision != "dismiss" {
		t.Fatalf("expected req-mob-1 dismissed, got %+v", resolved)
	}

	// Confirm second request -> sends Decision="confirm".
	tapByLabel(t, tt, "#ops")
	advanceFrames(tt, stopGuard+50*time.Millisecond)
	tapByLabel(t, tt, "Confirm")
	be.mu.Lock()
	resolved = append([]protocol.RequestResolveParams(nil), be.resolved...)
	be.mu.Unlock()
	if len(resolved) != 2 || resolved[1].ID != "req-mob-2" || resolved[1].Resolution.Decision != "confirm" {
		t.Fatalf("expected req-mob-2 confirmed, got %+v", resolved)
	}

	// 3. Collapsible notification card and inline HTML Visual Card render in mobile timeline.
	if !tt.HasText("Agent completed: Build Worker") || !tt.HasText("Completed") || !tt.HasText("Built release APK.") {
		t.Fatalf("expected mobile notification card; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Agent completed: Build Worker")
	if !tt.HasText("Built release APK and verified checksums.") || !tt.HasText("Open crew thread") {
		t.Fatalf("expected expanded mobile notification card; texts=%q", tt.Texts())
	}

	if !tt.HasText("Interactive Visual") || !tt.HasText("Canary Metrics") || !tt.HasText("Open Visual") {
		t.Fatalf("expected mobile HTML Visual Card; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Open Visual")
	if sh.VisualSheetURL != fileURL {
		t.Fatalf("expected the visual sheet on mobile Open Visual, got %q", sh.VisualSheetURL)
	}
	// The file is on the hub's machine, not on this one.
	if got := st.PreviewURLs[capThread.ID]; got != "" {
		t.Fatalf("a file of the hub's machine must not open from this one, got %q", got)
	}
}

func TestMobileNotificationCardRendersMarkdownSummary(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)

	capThread := protocol.Thread{ID: "cap-mob-md", Kind: protocol.ThreadKindCaptain, Title: "Docs Captain", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now}
	st.Captains = append(st.Captains, capThread)
	st.Threads = append(st.Threads, capThread)
	st.ActiveTurnItems[capThread.ID] = []protocol.TurnItem{{
		ID:           "ntf-mob-md",
		ThreadID:     capThread.ID,
		Kind:         protocol.TurnItemKindNotification,
		Phase:        protocol.TurnPhaseDone,
		Title:        "Subagent completed: Docs Worker",
		InputSummary: `{"fromThreadId":"thr-mob-docs","status":"completed","summary":"Moved ` + "`docs/`" + ` to **site**:\n\n- first page\n- second page"}`,
		CreatedAt:    now,
	}, {
		ID:        "ntf-mob-quiet",
		ThreadID:  capThread.ID,
		Kind:      protocol.TurnItemKindNotification,
		Phase:     protocol.TurnPhaseDone,
		Title:     "Crew completed: Quiet Worker",
		CreatedAt: now,
	}, {
		ID:        "ntf-mob-routine",
		ThreadID:  capThread.ID,
		Kind:      protocol.TurnItemKindNotification,
		Phase:     protocol.TurnPhaseDone,
		Title:     "Agent update (working): Quiet Worker",
		CreatedAt: now,
	}, {
		ID:        "ntf-mob-asks-captain",
		ThreadID:  capThread.ID,
		Kind:      protocol.TurnItemKindNotification,
		Phase:     protocol.TurnPhaseDone,
		Title:     "Agent update (needs_you): Quiet Worker",
		CreatedAt: now,
	}}

	sh := NewShell()
	sh.ActiveTab = TabAgents
	messagesLoaded(st, sh, capThread.ID)
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, capThread.ID)
	tt.Frame()

	noMarkers := func(phase string) {
		t.Helper()
		for _, txt := range tt.Texts() {
			if strings.ContainsAny(txt, "`*") {
				t.Fatalf("%s mobile notification card shows raw Markdown marker in %q; texts=%q", phase, txt, tt.Texts())
			}
		}
	}

	if !tt.HasText("Moved docs/ to site: first page second page") {
		t.Fatalf("expected plain-text collapsed mobile preview; texts=%q", tt.Texts())
	}
	if tt.HasText("Crew completed: Quiet Worker") || tt.HasText("Agent update (working): Quiet Worker") || tt.HasText("Agent update (needs_you): Quiet Worker") {
		t.Fatalf("crew reports to the Captain must show no card; texts=%q", tt.Texts())
	}
	noMarkers("collapsed")

	tapByLabel(t, tt, "Subagent completed: Docs Worker")
	joined := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"docs/", "site", "first page", "second page", "Open crew thread"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in expanded mobile notification card; texts=%q", want, tt.Texts())
		}
	}
	noMarkers("expanded")
}

func TestMobileProjectSheetGitHubSearchDuplicateAndCloneWithBaseDir(t *testing.T) {
	be := &mockMobileBackend{
		searchGHFunc: func(p protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error) {
			if p.Query == "acme/widget" {
				return protocol.ProjectSearchGitHubResult{
					GHAvailable:     true,
					GHAuthenticated: true,
					Account:         "octocat",
					Repos: []protocol.GitHubRepo{
						{
							FullName:      "acme/widget",
							Name:          "widget",
							Owner:         "acme",
							Description:   "Core widget service",
							URL:           "https://github.com/acme/widget",
							CloneURL:      "https://github.com/acme/widget.git",
							DefaultBranch: "main",
							Language:      "Go",
							Private:       true,
							Stars:         42,
						},
					},
				}, nil
			}
			return protocol.ProjectSearchGitHubResult{
				GHAvailable:     true,
				GHAuthenticated: true,
				Account:         "octocat",
				Repos: []protocol.GitHubRepo{
					{
						FullName:      "acme/capy-swarm",
						Name:          "capy-swarm",
						Owner:         "acme",
						Description:   "Already linked swarm repo",
						URL:           "https://github.com/acme/capy-swarm",
						CloneURL:      "https://github.com/acme/capy-swarm.git",
						DefaultBranch: "main",
						Language:      "Go",
						Private:       true,
						Stars:         128,
					},
					{
						FullName:      "acme/nova-cli",
						Name:          "nova-cli",
						Owner:         "acme",
						Description:   "Fast CLI companion",
						URL:           "https://github.com/acme/nova-cli",
						CloneURL:      "https://github.com/acme/nova-cli.git",
						DefaultBranch: "main",
						Language:      "Rust",
						Stars:         15,
					},
				},
			}, nil
		},
	}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.Projects[0].RepoIdentity = "https://github.com/acme/capy-swarm.git"

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ComposingNew = true
	sh.ProjectSheetOpen = true
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, 600*time.Millisecond)

	// 1. Switch to GitHub tab -> auto-loads recent repos (Query="", Limit=25).
	tapByLabel(t, tt, "GitHub")
	tt.Frame()

	for _, want := range []string{"acme/capy-swarm", "Private", "Go", "★ 128", "Added", "acme/nova-cli", "Clone"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in GitHub recent repo list; texts=%q", want, tt.Texts())
		}
	}

	be.mu.Lock()
	var ghCalls []protocol.ProjectSearchGitHubParams
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodProjectSearchGitHub {
			if p, ok := c.Params.(protocol.ProjectSearchGitHubParams); ok {
				ghCalls = append(ghCalls, p)
			}
		}
	}
	be.mu.Unlock()
	if len(ghCalls) != 1 || ghCalls[0].Query != "" || ghCalls[0].Limit != 25 {
		t.Fatalf("expected initial GitHub search with Query=\"\" Limit=25, got %+v", ghCalls)
	}

	// 2. Tapping an already-added repo selects the existing project without cloning or creating.
	tapByLabel(t, tt, "Added acme/capy-swarm")
	if sh.DraftProjectID != "proj-1" || sh.ProjectSheetOpen {
		t.Fatalf("expected duplicate repo tap to select proj-1 and close sheet, got draft=%q open=%v", sh.DraftProjectID, sh.ProjectSheetOpen)
	}
	be.mu.Lock()
	createdAfterDup := len(be.createdProjects)
	be.mu.Unlock()
	if createdAfterDup != 0 {
		t.Fatalf("expected 0 CreateProject calls for duplicate repo, got %d", createdAfterDup)
	}

	// 3. Re-open sheet on GitHub tab, search "acme/widget", set optional BaseDir, and Clone.
	sh.ProjectSheetOpen = true
	sh.ProjectSheetMode = 1
	sh.Sync()
	tt.Frame()
	advanceFrames(tt, 500*time.Millisecond)

	sh.ProjectGHQuery = "acme/widget"
	sh.ProjectGHCloneBaseDir = "/srv/dev"
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Search")
	tt.Frame()

	if !tt.HasText("acme/widget") || !tt.HasText("Core widget service") || !tt.HasText("★ 42") {
		t.Fatalf("expected searched repo acme/widget rendered; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Clone acme/widget")
	advanceFrames(tt, 300*time.Millisecond)

	be.mu.Lock()
	var cloneCalls []protocol.ProjectCloneParams
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodProjectClone {
			if p, ok := c.Params.(protocol.ProjectCloneParams); ok {
				cloneCalls = append(cloneCalls, p)
			}
		}
	}
	created := append([]protocol.ProjectCreateParams(nil), be.createdProjects...)
	be.mu.Unlock()

	if len(cloneCalls) != 1 || cloneCalls[0].RemoteURL != "https://github.com/acme/widget.git" || cloneCalls[0].BaseDir != "/srv/dev" || cloneCalls[0].Branch != "main" {
		t.Fatalf("unexpected project.clone call: %+v", cloneCalls)
	}
	if len(created) != 1 || created[0].RootPath != "/srv/dev/widget" || created[0].RepoURL != "https://github.com/acme/widget.git" || created[0].DefaultBranch != "main" {
		t.Fatalf("unexpected CreateProject call after GitHub clone: %+v", created)
	}
	if sh.DraftProjectID != "proj-remote-1" || sh.ProjectSheetOpen {
		t.Fatalf("expected newly cloned project selected and sheet closed, got draft=%q open=%v", sh.DraftProjectID, sh.ProjectSheetOpen)
	}
}

func TestMobileProjectSheetGitHubUnauthenticatedAndCloudAdd(t *testing.T) {
	unauth := true
	be := &mockMobileBackend{
		searchGHFunc: func(p protocol.ProjectSearchGitHubParams) (protocol.ProjectSearchGitHubResult, error) {
			if unauth {
				return protocol.ProjectSearchGitHubResult{
					GHAvailable:     true,
					GHAuthenticated: false,
					Error:           "Run `gh auth login` on this host to browse GitHub repositories.",
				}, nil
			}
			return protocol.ProjectSearchGitHubResult{
				GHAvailable:     true,
				GHAuthenticated: true,
				Repos: []protocol.GitHubRepo{
					{
						FullName:      "acme/cloud-svc",
						Name:          "cloud-svc",
						CloneURL:      "https://github.com/acme/cloud-svc.git",
						DefaultBranch: "main",
						Language:      "TypeScript",
						Stars:         7,
					},
				},
			}, nil
		},
	}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ComposingNew = true
	sh.ProjectSheetOpen = true
	sh.ProjectSheetMode = 1
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, 600*time.Millisecond)

	// 1. Unauthenticated gh shows friendly error hint and button jumping to Clone URL tab.
	if !tt.HasText("Run `gh auth login` on this host to browse GitHub repositories.") {
		t.Fatalf("expected unauthenticated gh hint; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Use Clone URL")
	if sh.ProjectSheetMode != 3 {
		t.Fatalf("expected jumping to Clone URL tab (mode 3), got %d", sh.ProjectSheetMode)
	}

	// 2. Cloud host 1-tap Add creates a hub Cloud project directly without project.clone.
	unauth = false
	sh.resetProjectSheetCache()
	sh.DraftHostID = state.CloudProviderHostID(protocol.SandboxProviderBoat)
	sh.ProjectSheetMode = 1
	sh.Sync()
	tt.Frame()
	tt.Frame()

	if !tt.HasText("acme/cloud-svc") || !tt.HasText("Add") {
		t.Fatalf("expected Cloud GitHub row with Add action; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Add acme/cloud-svc")
	advanceFrames(tt, 300*time.Millisecond)

	be.mu.Lock()
	var cloneCount int
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodProjectClone {
			cloneCount++
		}
	}
	created := append([]protocol.ProjectCreateParams(nil), be.createdProjects...)
	be.mu.Unlock()

	if cloneCount != 0 {
		t.Fatalf("expected 0 project.clone calls for Cloud 1-tap Add, got %d", cloneCount)
	}
	if len(created) != 1 || created[0].HostID != "" || created[0].RootPath != "" || created[0].RepoURL != "https://github.com/acme/cloud-svc.git" || created[0].DefaultBranch != "main" {
		t.Fatalf("unexpected Cloud CreateProject params: %+v", created)
	}
	if sh.ProjectSheetOpen || sh.DraftProjectID != "proj-remote-1" {
		t.Fatalf("expected Cloud project selected and sheet closed, got draft=%q open=%v", sh.DraftProjectID, sh.ProjectSheetOpen)
	}
}

func TestMobileProjectSheetBrowseDiscoverDirsInspectAndInitGit(t *testing.T) {
	be := &mockMobileBackend{
		findCheckouts: []protocol.CheckoutInfo{
			// Already linked in seededAppState -> must be filtered out.
			{Path: "/srv/repos/capy-swarm", RepoFullName: "acme/capy-swarm", Branch: "main"},
			// Unlinked -> must appear as 1-tap card.
			{Path: "/srv/repos/nova-api", RepoFullName: "acme/nova-api", RemoteURL: "https://github.com/acme/nova-api.git", Branch: "develop", DefaultBranch: "main"},
		},
		browseDirsFunc: func(p protocol.ProjectBrowseDirsParams) (protocol.ProjectBrowseDirsResult, error) {
			switch p.Path {
			case "/srv/repos":
				return protocol.ProjectBrowseDirsResult{
					Path:       "/srv/repos",
					ParentPath: "/srv",
					HomePath:   "/home/dev",
					QuickRoots: []string{"/home/dev/Projects", "/srv/repos"},
					Entries: []protocol.ProjectDirEntry{
						{Name: "fresh-app", Path: "/srv/repos/fresh-app", IsGitRepo: false},
						{Name: "nova-api", Path: "/srv/repos/nova-api", IsGitRepo: true},
					},
				}, nil
			case "/srv/repos/fresh-app":
				return protocol.ProjectBrowseDirsResult{
					Path:       "/srv/repos/fresh-app",
					ParentPath: "/srv/repos",
					HomePath:   "/home/dev",
					QuickRoots: []string{"/home/dev/Projects", "/srv/repos"},
					Entries:    nil,
				}, nil
			default:
				return protocol.ProjectBrowseDirsResult{
					Path:       "/home/dev",
					ParentPath: "/home",
					HomePath:   "/home/dev",
					QuickRoots: []string{"/home/dev/Projects", "/srv/repos"},
					Entries: []protocol.ProjectDirEntry{
						{Name: "Projects", Path: "/home/dev/Projects", IsGitRepo: false},
					},
				}, nil
			}
		},
		inspectDirFunc: func(p protocol.ProjectInspectDirParams) (protocol.ProjectInspectDirResult, error) {
			return protocol.ProjectInspectDirResult{
				Path:          p.Path,
				Exists:        true,
				IsDir:         true,
				IsGitRepo:     false,
				SuggestedName: "fresh-app",
				DetectedStack: []string{"Go", "Docker"},
			}, nil
		},
	}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ComposingNew = true
	sh.ProjectSheetOpen = true
	sh.ProjectSheetMode = 2
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, 600*time.Millisecond)

	// 1. Discovered repositories shows unlinked nova-api and hides already-linked capy-swarm.
	if !tt.HasText("Discovered repositories") || !tt.HasText("acme/nova-api") {
		t.Fatalf("expected unlinked discovered repo acme/nova-api; texts=%q", tt.Texts())
	}
	if _, found := tt.Find("Attach acme/capy-swarm"); found {
		t.Fatalf("expected already-linked capy-swarm excluded from discovered repositories")
	}

	// 2. Folder browser: tap quick root "repos" -> click "fresh-app" -> tap "Up" -> back into "fresh-app" -> "Use this folder".
	tapByLabel(t, tt, "repos")
	tt.Frame()
	if sh.ProjectBrowsePath != "/srv/repos" {
		t.Fatalf("expected browse path /srv/repos after quick root tap, got %q", sh.ProjectBrowsePath)
	}
	if !tt.HasText("fresh-app") || !tt.HasText("Git") {
		t.Fatalf("expected directory entries and Git badge; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Folder fresh-app")
	tt.Frame()
	if sh.ProjectBrowsePath != "/srv/repos/fresh-app" {
		t.Fatalf("expected browse path /srv/repos/fresh-app, got %q", sh.ProjectBrowsePath)
	}

	tapByLabel(t, tt, "Up")
	tt.Frame()
	if sh.ProjectBrowsePath != "/srv/repos" {
		t.Fatalf("expected Up to return to /srv/repos, got %q", sh.ProjectBrowsePath)
	}

	tapByLabel(t, tt, "Folder fresh-app")
	tt.Frame()
	tapByLabel(t, tt, "Use this folder")
	tt.Frame()
	if sh.RemotePathInput != "/srv/repos/fresh-app" {
		t.Fatalf("expected RemotePathInput=/srv/repos/fresh-app after Use this folder, got %q", sh.RemotePathInput)
	}
	if sh.ProjectInspectResult == nil || !sh.ProjectInspectResult.IsDir || sh.ProjectInspectResult.SuggestedName != "fresh-app" {
		t.Fatalf("expected project.inspectDir populated on Use this folder, got %+v", sh.ProjectInspectResult)
	}

	// 3. Scroll to manual form, toggle "Initialize Git repository", and attach with InitGit=true.
	sh.ProjectBrowseScroll.ScrollTo(0, 380)
	tt.Frame()
	tt.Frame()
	tapByLabel(t, tt, "Toggle Initialize Git repository")
	if !sh.ProjectInitGit {
		t.Fatalf("expected ProjectInitGit=true after toggling switch")
	}
	tapByLabel(t, tt, "Attach project")
	advanceFrames(tt, 300*time.Millisecond)

	be.mu.Lock()
	created := append([]protocol.ProjectCreateParams(nil), be.createdProjects...)
	be.mu.Unlock()
	if len(created) != 1 || created[0].RootPath != "/srv/repos/fresh-app" || created[0].Name != "fresh-app" || !created[0].InitGit {
		t.Fatalf("expected CreateProject with InitGit=true for /srv/repos/fresh-app, got %+v", created)
	}
	if sh.ProjectSheetOpen || sh.ProjectInitGit {
		t.Fatalf("expected sheet closed and ProjectInitGit reset after create, open=%v initGit=%v", sh.ProjectSheetOpen, sh.ProjectInitGit)
	}

	// 4. Re-open Browse tab and 1-tap attach discovered checkout acme/nova-api.
	sh.ProjectSheetOpen = true
	sh.ProjectSheetMode = 2
	sh.ProjectBrowseScroll.ScrollTo(0, 380)
	sh.Sync()
	tt.Frame()
	advanceFrames(tt, 500*time.Millisecond)

	tapByLabel(t, tt, "Attach acme/nova-api")
	advanceFrames(tt, 300*time.Millisecond)

	be.mu.Lock()
	created = append([]protocol.ProjectCreateParams(nil), be.createdProjects...)
	be.mu.Unlock()
	if len(created) != 2 || created[1].RootPath != "/srv/repos/nova-api" || created[1].RepoURL != "https://github.com/acme/nova-api.git" || created[1].DefaultBranch != "main" {
		t.Fatalf("expected 1-tap discovered checkout attach, got %+v", created)
	}
}

func TestMobileProjectSheetCloneURLShorthandAndDuplicateGuard(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.Projects[0].RepoIdentity = "https://github.com/org/existing-app.git"

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ComposingNew = true
	sh.ProjectSheetOpen = true
	sh.ProjectSheetMode = 3
	tt := newPhoneTester(t, st, sh)
	advanceFrames(tt, 600*time.Millisecond)

	// 1. Duplicate owner/repo shorthand detects already-linked project and selects it without cloning.
	sh.CloneURLInput = "org/existing-app"
	sh.Sync()
	tt.Frame()
	if !tt.HasText("Already linked as capy-swarm") {
		t.Fatalf("expected duplicate notice for org/existing-app; texts=%q", tt.Texts())
	}
	tapByLabel(t, tt, "Select existing project")
	if sh.DraftProjectID != "proj-1" || sh.ProjectSheetOpen {
		t.Fatalf("expected duplicate shorthand to select proj-1 and close sheet, draft=%q open=%v", sh.DraftProjectID, sh.ProjectSheetOpen)
	}

	// 2. Fresh owner/repo shorthand with optional BaseDir clones via project.clone and creates project.
	sh.ProjectSheetOpen = true
	sh.ProjectSheetMode = 3
	sh.CloneURLInput = "org/fresh-repo"
	sh.CloneBaseDirInput = "/srv/work"
	sh.Sync()
	tt.Frame()
	advanceFrames(tt, 500*time.Millisecond)

	tapByLabel(t, tt, "Clone on host")
	advanceFrames(tt, 300*time.Millisecond)

	be.mu.Lock()
	var cloneCalls []protocol.ProjectCloneParams
	for _, c := range be.rpcCalls {
		if c.Method == protocol.MethodProjectClone {
			if p, ok := c.Params.(protocol.ProjectCloneParams); ok {
				cloneCalls = append(cloneCalls, p)
			}
		}
	}
	created := append([]protocol.ProjectCreateParams(nil), be.createdProjects...)
	be.mu.Unlock()

	if len(cloneCalls) != 1 || cloneCalls[0].RemoteURL != "org/fresh-repo" || cloneCalls[0].BaseDir != "/srv/work" {
		t.Fatalf("expected project.clone with owner/repo shorthand and BaseDir, got %+v", cloneCalls)
	}
	if len(created) != 1 || created[0].RootPath != "/srv/work/fresh-repo" || created[0].RepoURL != "https://github.com/org/fresh-repo.git" {
		t.Fatalf("unexpected CreateProject after shorthand clone: %+v", created)
	}
	if sh.DraftProjectID != "proj-remote-1" || sh.ProjectSheetOpen || sh.CloneURLInput != "" || sh.CloneBaseDirInput != "" {
		t.Fatalf("expected clean state after clone, draft=%q open=%v url=%q base=%q", sh.DraftProjectID, sh.ProjectSheetOpen, sh.CloneURLInput, sh.CloneBaseDirInput)
	}
}

func TestMobilePromptSuggestionPillRegularThreadAndCaptain(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	// Make seeded Captain idle so it can display a suggestion too.
	st.Captains[0].Status = protocol.ThreadStatusIdle
	st.Captains[0].ActiveRunID = ""

	st.SetPromptSuggestion("th-1", &protocol.PromptSuggestionDelta{
		ThreadID: "th-1",
		RunID:    "run-1",
		Text:     "Run the unit tests",
	})
	st.SetPromptSuggestion("cap-1", &protocol.PromptSuggestionDelta{
		ThreadID: "cap-1",
		RunID:    "cap-run-1",
		Text:     "Summarize crew blockers",
	})

	sh := NewShell()
	sh.ActiveThreadID = "th-1"
	messagesLoaded(st, sh, "th-1")
	messagesLoaded(st, sh, "cap-1")
	tt := newPhoneTester(t, st, sh)

	// 1. Regular idle thread shows 1-tap suggestion pill with >=44px touch targets.
	acceptLabel := "Use suggested prompt: Run the unit tests"
	acceptNode, ok := tt.Find(acceptLabel)
	if !ok {
		t.Fatalf("expected regular thread suggestion pill %q; texts=%q", acceptLabel, tt.Texts())
	}
	if acceptNode.H < 44 {
		t.Fatalf("expected suggestion accept target height >= 44, got %v", acceptNode.H)
	}
	dismissNode, ok := tt.Find("Dismiss suggested prompt")
	if !ok {
		t.Fatalf("expected dismiss button on suggestion pill")
	}
	if dismissNode.H < 44 || dismissNode.W < 44 {
		t.Fatalf("expected dismiss touch target >= 44x44, got %vx%v", dismissNode.W, dismissNode.H)
	}

	// 2. Tapping the pill fills DraftText without sending and hides the pill.
	tapByLabel(t, tt, acceptLabel)
	tt.Frame()
	if sh.DraftText != "Run the unit tests" {
		t.Fatalf("expected DraftText filled from suggestion, got %q", sh.DraftText)
	}
	be.mu.Lock()
	sentCount := len(be.sent)
	be.mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("expected tapping suggestion pill not to auto-send, got %d sends", sentCount)
	}
	if _, found := tt.Find(acceptLabel); found {
		t.Fatalf("expected suggestion pill hidden while DraftText is non-empty")
	}

	// 3. Clearing DraftText restores the pill; tapping × dismisses it for this run.
	sh.DraftText = ""
	sh.Sync()
	tt.Frame()
	if _, found := tt.Find(acceptLabel); !found {
		t.Fatalf("expected suggestion pill to reappear when DraftText cleared")
	}
	tapByLabel(t, tt, "Dismiss suggested prompt")
	tt.Frame()
	tt.Frame()
	if _, found := tt.Find(acceptLabel); found {
		t.Fatalf("expected suggestion pill hidden after tapping dismiss")
	}

	// 4. A newer run suggestion reappears after previous run was dismissed.
	st.SetPromptSuggestion("th-1", &protocol.PromptSuggestionDelta{
		ThreadID: "th-1",
		RunID:    "run-2",
		Text:     "Open a draft PR",
	})
	st.Notify()
	tt.Frame()
	if _, found := tt.Find("Use suggested prompt: Open a draft PR"); !found {
		t.Fatalf("expected newer run suggestion pill to appear; texts=%q", tt.Texts())
	}

	// 5. Captain thread also displays 1-tap suggestion pill, fills DraftText without sending, and dismisses cleanly.
	sh.ActiveThreadID = "cap-1"
	sh.DraftText = ""
	sh.Sync()
	tt.Frame()
	capLabel := "Use suggested prompt: Summarize crew blockers"
	if _, found := tt.Find(capLabel); !found {
		t.Fatalf("expected Captain suggestion pill %q; texts=%q", capLabel, tt.Texts())
	}
	tapByLabel(t, tt, capLabel)
	tt.Frame()
	if sh.DraftText != "Summarize crew blockers" {
		t.Fatalf("expected Captain DraftText populated from suggestion, got %q", sh.DraftText)
	}
	be.mu.Lock()
	sentCount = len(be.sent)
	be.mu.Unlock()
	if sentCount != 0 {
		t.Fatalf("expected Captain suggestion tap not to auto-send, got %d sends", sentCount)
	}
	sh.DraftText = ""
	sh.Sync()
	tt.Frame()
	tapByLabel(t, tt, "Dismiss suggested prompt")
	tt.Frame()
	if _, found := tt.Find(capLabel); found {
		t.Fatalf("expected Captain suggestion pill hidden after dismiss")
	}
}

func TestMobilePromptSuggestionPillGuards(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.SetPromptSuggestion("th-1", &protocol.PromptSuggestionDelta{
		ThreadID: "th-1",
		RunID:    "run-1",
		Text:     "Check CI logs",
	})

	sh := NewShell()
	sh.ActiveThreadID = "th-1"
	messagesLoaded(st, sh, "th-1")
	tt := newPhoneTester(t, st, sh)

	pillLabel := "Use suggested prompt: Check CI logs"
	if _, found := tt.Find(pillLabel); !found {
		t.Fatalf("expected baseline suggestion pill visible")
	}

	// Guard 1: Non-empty DraftText hides pill.
	sh.DraftText = "hello"
	sh.Sync()
	tt.Frame()
	if _, found := tt.Find(pillLabel); found {
		t.Fatalf("expected pill hidden when DraftText != \"\"")
	}
	sh.DraftText = ""
	sh.Sync()
	tt.Frame()
	if _, found := tt.Find(pillLabel); !found {
		t.Fatalf("expected pill visible again when DraftText cleared")
	}

	// Guard 2: Pending Needs-you request hides pill.
	st.ActiveRequests["th-1"] = []protocol.RuntimeRequest{
		{
			ID:       "req-clarify-1",
			ThreadID: "th-1",
			Kind:     protocol.RequestKindClarify,
			Status:   protocol.RequestStatusPending,
			Title:    "Which environment?",
		},
	}
	st.Notify()
	tt.Frame()
	if _, found := tt.Find(pillLabel); found {
		t.Fatalf("expected pill hidden while Needs you pending request exists")
	}
	delete(st.ActiveRequests, "th-1")
	st.Notify()
	tt.Frame()
	if _, found := tt.Find(pillLabel); !found {
		t.Fatalf("expected pill visible once pending request is cleared")
	}

	// Guard 3: Running thread hides pill.
	st.Threads[0].Status = protocol.ThreadStatusWorking
	st.Threads[0].ActiveRunID = "run-active"
	st.Notify()
	tt.Frame()
	if _, found := tt.Find(pillLabel); found {
		t.Fatalf("expected pill hidden while thread is running")
	}
	st.Threads[0].Status = protocol.ThreadStatusIdle
	st.Threads[0].ActiveRunID = ""
	st.Notify()
	tt.Frame()
	if _, found := tt.Find(pillLabel); !found {
		t.Fatalf("expected pill visible once thread returns to idle")
	}

	// Guard 4: PromptSuggestions preference == false hides pill.
	off := false
	st.Preferences.PromptSuggestions = &off
	st.Notify()
	tt.Frame()
	if _, found := tt.Find(pillLabel); found {
		t.Fatalf("expected pill hidden when PromptSuggestions preference is false")
	}
	on := true
	st.Preferences.PromptSuggestions = &on
	st.Notify()
	tt.Frame()
	if _, found := tt.Find(pillLabel); !found {
		t.Fatalf("expected pill visible when PromptSuggestions preference is re-enabled")
	}

	// Guard 5: New-thread composer (threadID == "") never shows pill.
	sh.ActiveThreadID = ""
	sh.ComposingNew = true
	sh.Sync()
	tt.Frame()
	if _, found := tt.Find(pillLabel); found {
		t.Fatalf("expected pill hidden when composing a new thread")
	}
}

func TestMobilePromptSuggestionLazyHydrationOnOpen(t *testing.T) {
	be := &mockMobileBackend{
		promptSuggestions: map[string]*protocol.PromptSuggestionDelta{
			"th-1": {
				ThreadID: "th-1",
				RunID:    "run-hydr-1",
				Text:     "Verify Android build",
			},
			"cap-1": {
				ThreadID: "cap-1",
				RunID:    "cap-hydr-1",
				Text:     "Check nightly crew status",
			},
		},
	}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	st.Captains[0].Status = protocol.ThreadStatusIdle
	st.Captains[0].ActiveRunID = ""

	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	messagesLoaded(st, sh, "cap-1")
	sh.ActiveThreadID = "th-1"
	tt := newPhoneTester(t, st, sh)
	tt.Frame()
	tt.Frame()

	// 1. Opening idle regular thread hydrates suggestion once and renders the pill.
	if _, found := tt.Find("Use suggested prompt: Verify Android build"); !found {
		t.Fatalf("expected hydrated suggestion pill for th-1; texts=%q", tt.Texts())
	}
	countHydrationCalls := func(tid string) int {
		be.mu.Lock()
		defer be.mu.Unlock()
		n := 0
		for _, c := range be.rpcCalls {
			if c.Method == protocol.MethodThreadPromptSuggestion {
				if p, ok := c.Params.(protocol.IDParams); ok && p.ID == tid {
					n++
				}
			}
		}
		return n
	}
	if got := countHydrationCalls("th-1"); got != 1 {
		t.Fatalf("expected exactly 1 thread.promptSuggestion call for th-1, got %d", got)
	}

	// 2. Opening idle Captain hydrates once and renders Captain suggestion pill.
	sh.ActiveThreadID = "cap-1"
	sh.Sync()
	tt.Frame()
	tt.Frame()
	if _, found := tt.Find("Use suggested prompt: Check nightly crew status"); !found {
		t.Fatalf("expected hydrated suggestion pill for cap-1; texts=%q", tt.Texts())
	}
	if got := countHydrationCalls("cap-1"); got != 1 {
		t.Fatalf("expected exactly 1 thread.promptSuggestion call for cap-1, got %d", got)
	}

	// 3. Disabled preference skips hydration RPC.
	st.Threads = append(st.Threads, protocol.Thread{
		ID:     "th-pref-off",
		Title:  "Pref off thread",
		Status: protocol.ThreadStatusIdle,
	})
	messagesLoaded(st, sh, "th-pref-off")
	off := false
	st.Preferences.PromptSuggestions = &off
	sh.ActiveThreadID = "th-pref-off"
	st.Notify()
	sh.Sync()
	tt.Frame()
	if got := countHydrationCalls("th-pref-off"); got != 0 {
		t.Fatalf("expected 0 hydration calls when PromptSuggestions preference is false, got %d", got)
	}

	// 4. ErrBackendUnavailable is silently ignored and does not re-trigger every frame.
	on := true
	st.Preferences.PromptSuggestions = &on
	st.Threads = append(st.Threads, protocol.Thread{
		ID:     "th-unavail",
		Title:  "Unavailable thread",
		Status: protocol.ThreadStatusIdle,
	})
	messagesLoaded(st, sh, "th-unavail")
	be.mu.Lock()
	be.promptSugErr = state.ErrBackendUnavailable
	be.mu.Unlock()
	sh.ActiveThreadID = "th-unavail"
	st.Notify()
	sh.Sync()
	tt.Frame()
	tt.Frame()
	tt.Frame()
	if got := countHydrationCalls("th-unavail"); got != 1 {
		t.Fatalf("expected single best-effort call on ErrBackendUnavailable, got %d", got)
	}
	if len(st.Toasts) != 0 {
		t.Fatalf("expected no error toast on ErrBackendUnavailable, got %+v", st.Toasts)
	}
}

func TestMobileCaptainTimelineCollapsesBootstrapPrompt(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)

	const capID = "cap-mob-boot-1"
	const bootText = "You have been launched as a Nova Captain. Monitor your crew and report status."
	st.UpsertThread(protocol.Thread{
		ID:        capID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Ops Captain",
		Status:    protocol.ThreadStatusIdle,
		UpdatedAt: now,
	})
	st.ActiveMessages[capID] = []protocol.Message{
		{
			ID:        "msg-mob-boot-1",
			ThreadID:  capID,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      bootText,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "msg-mob-reply-1",
			ThreadID:  capID,
			Role:      protocol.RoleAssistant,
			Status:    "complete",
			Text:      "Standing by for orders.",
			CreatedAt: now.Add(time.Second),
			UpdatedAt: now.Add(time.Second),
		},
	}

	sh := NewShell()
	sh.ActiveTab = TabChat
	sh.ActiveThreadID = capID
	messagesLoaded(st, sh, capID)
	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	// Collapsed by default.
	if !tt.HasText("Captain initialized") || !tt.HasText("Show instructions") {
		t.Fatalf("expected collapsed mobile Captain bootstrap pill; texts=%q", tt.Texts())
	}
	if tt.HasText("You have been launched as a Nova Captain") {
		t.Fatalf("expected mobile Captain bootstrap text hidden while collapsed; texts=%q", tt.Texts())
	}

	// Expands on tap.
	tapByLabel(t, tt, "✦ Captain initialized · Show instructions ▸")
	tt.Frame()
	if !tt.HasText("Hide instructions") || !tt.HasText(bootText) {
		t.Fatalf("expected expanded mobile Captain bootstrap instructions; texts=%q", tt.Texts())
	}

	// Collapses on second tap.
	tapByLabel(t, tt, "✦ Captain initialized · Hide instructions ▾")
	tt.Frame()
	if tt.HasText(bootText) || !tt.HasText("Show instructions") {
		t.Fatalf("expected mobile Captain bootstrap collapsed again; texts=%q", tt.Texts())
	}
}

func TestMobileSandboxesLinkedCaptainRow(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)

	const linkedHostID = "sbx_boat_cap-1"
	const capID = "cap-mob-sbx-1"
	st.Threads = append(st.Threads, protocol.Thread{
		ID:        capID,
		Kind:      protocol.ThreadKindCaptain,
		HostID:    linkedHostID,
		Title:     "Atlas Captain",
		Status:    protocol.ThreadStatusIdle,
		UpdatedAt: time.Now(),
	})
	st.Sandboxes = []protocol.SandboxInstance{
		{
			ID:         "sb-cap-1",
			ProviderID: protocol.SandboxProviderBoat,
			HostID:     linkedHostID,
			Name:       "atlas-sandbox",
			Size:       "small",
			State:      "running",
		},
		{
			ID:         "sb-free-1",
			ProviderID: protocol.SandboxProviderBoat,
			HostID:     "sbx_boat_free-1",
			Name:       "free-sandbox",
			Size:       "small",
			State:      "running",
		},
	}

	sh := NewShell()
	sh.OpenMachines()
	sh.MachinesFetched = true
	sh.HubsFetched = true
	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	if !tt.HasText("Linked to Captain Atlas Captain") {
		t.Fatalf("expected Linked to Captain subtitle on mobile sandbox row; texts=%q", tt.Texts())
	}
	if !tt.HasText("Open Captain") {
		t.Fatalf("expected Open Captain trailing action on linked mobile sandbox row; texts=%q", tt.Texts())
	}
	if tt.HasText("Delete") {
		t.Fatalf("expected no standalone Delete action exposed for linked mobile sandbox; texts=%q", tt.Texts())
	}
	if err := tt.Click("Stop atlas-sandbox"); err == nil {
		t.Fatalf("expected no Stop toggle button on linked sandbox row")
	}

	// Tapping the linked sandbox row opens the Captain thread.
	if err := tt.Click("atlas-sandbox"); err != nil {
		t.Fatalf("tap linked mobile sandbox row: %v", err)
	}
	tt.Frame()
	if sh.ActiveThreadID != capID {
		t.Fatalf("expected tapping linked mobile sandbox to open Captain %s, got thread=%q", capID, sh.ActiveThreadID)
	}
	if !tt.HasText("Atlas Captain") {
		t.Fatalf("expected Captain chat view rendered after tapping linked sandbox; texts=%q", tt.Texts())
	}
}

func TestMobileChatMarkdownThreadLinks(t *testing.T) {
	be := &mockMobileBackend{}
	hubs := &mockMobileHubs{}
	st := seededAppState(be, hubs)
	now := time.Unix(1_000_000, 0)

	st.Threads = append(st.Threads, protocol.Thread{
		ID:        "th-2",
		Code:      "THR-2",
		Title:     "Crew Worker Two",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.Captains[0].Code = "CAP-1"
	capID := st.Captains[0].ID

	st.ActiveMessages["th-1"] = []protocol.Message{
		{
			ID:        "m-link-1",
			ThreadID:  "th-1",
			Role:      protocol.RoleAssistant,
			Status:    "complete",
			Text:      "Check [Crew Worker](nova://thread/th-2), inline `th-2`, captain `CAP-1`, and `notAThread`.",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	messagesLoaded(st, sh, "th-2")
	messagesLoaded(st, sh, capID)
	sh.openThread(st, "th-1")

	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	// 1. Tapping [Crew Worker](nova://thread/th-2) opens th-2 in mobile chat.
	if a, ok := tt.AccessByRole(ui.RoleLink, "Crew Worker"); !ok {
		t.Fatalf("missing RoleLink Crew Worker; access=%+v", tt.AccessAll())
	} else {
		tt.ClickAt(a.Bounds.Center())
		tt.Frame()
	}
	if sh.ActiveThreadID != "th-2" || sh.LastThreadID != "th-2" {
		t.Fatalf("expected mobile shell on th-2 after tapping Markdown thread link, got active=%q last=%q", sh.ActiveThreadID, sh.LastThreadID)
	}

	// 2. Tapping inline code `th-2` opens th-2.
	sh.openThread(st, "th-1")
	tt.Frame()
	if a, ok := tt.AccessByRole(ui.RoleLink, "th-2"); !ok {
		t.Fatalf("missing RoleLink th-2; access=%+v", tt.AccessAll())
	} else {
		tt.ClickAt(a.Bounds.Center())
		tt.Frame()
	}
	if sh.ActiveThreadID != "th-2" {
		t.Fatalf("expected mobile shell on th-2 after tapping inline code, got %q", sh.ActiveThreadID)
	}

	// 3. Tapping inline Captain code `CAP-1` opens canonical Captain ID.
	sh.openThread(st, "th-1")
	tt.Frame()
	if a, ok := tt.AccessByRole(ui.RoleLink, "CAP-1"); !ok {
		t.Fatalf("missing RoleLink CAP-1; access=%+v", tt.AccessAll())
	} else {
		tt.ClickAt(a.Bounds.Center())
		tt.Frame()
	}
	if sh.ActiveThreadID != capID {
		t.Fatalf("expected mobile shell on %q after tapping CAP-1, got %q", capID, sh.ActiveThreadID)
	}

	// 4. Unknown inline code `notAThread` is not linkified.
	sh.openThread(st, "th-1")
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleLink, "notAThread"); ok {
		t.Fatalf("expected notAThread not to be a link")
	}
	if sh.ActiveThreadID != "th-1" {
		t.Fatalf("expected mobile shell to remain on th-1, got %q", sh.ActiveThreadID)
	}
}

func TestMobileUserMessageRendersMarkdown(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()

	th := protocol.Thread{ID: "thr-mob-user-md", Title: "Markdown user", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now}
	st.UpsertThread(th)
	raw := "> quoted line\n\n- item one\n- item two\n\nRun `go vet` or see [the docs](https://example.com/docs).\n\n```\nfmt.Println(42)\n```"
	st.ActiveMessages[th.ID] = []protocol.Message{
		{ID: "mob-u-md", ThreadID: th.ID, Role: protocol.RoleUser, Status: "complete", Text: raw, CreatedAt: now, UpdatedAt: now},
	}

	sh := NewShell()
	sh.ActiveTab = TabAgents
	messagesLoaded(st, sh, th.ID)
	tt := newPhoneTester(t, st, sh)
	sh.openThread(st, th.ID)
	tt.Frame()

	joined := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"quoted line", "item one", "item two", "go vet", "the docs", "fmt.Println(42)"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in rendered mobile user message; texts=%q", want, tt.Texts())
		}
	}
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, ">") || strings.HasPrefix(txt, "- item") || strings.Contains(txt, "`") || strings.Contains(txt, "](") {
			t.Fatalf("mobile user message shows raw Markdown marker in %q; texts=%q", txt, tt.Texts())
		}
	}
	if st.ActiveMessages[th.ID][0].Text != raw {
		t.Fatalf("rendering must not alter the stored raw text")
	}

	st.ActiveMessages[th.ID][0].Text = "first line\nsecond line"
	st.Notify()
	tt.Frame()
	if !tt.HasText("first line\nsecond line") {
		t.Fatalf("expected a single newline to render as a line break in the mobile bubble; texts=%q", tt.Texts())
	}
}

func TestMobileEnsureThreadMessagesErrorBackoff(t *testing.T) {
	be := &mockMobileBackend{
		listMessagesErr: errors.New("thread not found"),
	}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Now()
	const tid = "th-mob-list-err"
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Title:     "Missing mobile thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	delete(st.ActiveMessages, tid)

	sh := NewShell()
	sh.ActiveThreadID = tid
	tt := newPhoneTester(t, st, sh)

	for range 10 {
		tt.Frame()
	}

	be.mu.Lock()
	calls := be.listMessagesCalls
	be.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected ListMessages called exactly 1 time across 10 frames on error, got %d", calls)
	}

	// Explicit force=true resets backoff and invokes ListMessages once more.
	sh.history(st, tid).Reload()
	for range 5 {
		tt.Frame()
	}

	be.mu.Lock()
	callsAfterForce := be.listMessagesCalls
	be.mu.Unlock()
	if callsAfterForce != 2 {
		t.Fatalf("expected force=true to trigger 1 additional ListMessages call (total 2), got %d", callsAfterForce)
	}

	// ErrBackendUnavailable marks the thread loaded immediately without storming.
	const tidUnavail = "th-mob-unavail"
	st.UpsertThread(protocol.Thread{
		ID:        tidUnavail,
		Title:     "Unavailable thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	be.mu.Lock()
	be.listMessagesErr = state.ErrBackendUnavailable
	be.listMessagesCalls = 0
	be.mu.Unlock()

	sh.ActiveThreadID = tidUnavail
	sh.Sync()
	for range 10 {
		tt.Frame()
	}
	be.mu.Lock()
	unavailCalls := be.listMessagesCalls
	be.mu.Unlock()
	if unavailCalls != 1 {
		t.Fatalf("expected ErrBackendUnavailable to call ListMessages 1 time, got %d", unavailCalls)
	}
	if sh.history(st, tidUnavail).Loading() {
		t.Fatalf("the chat %q still loads after ErrBackendUnavailable", tidUnavail)
	}
}

func TestShortModelLabelFallsBackToHubModels(t *testing.T) {
	st := state.NewAppState(nil)
	st.Providers = []protocol.ProviderInfo{{
		ID: "claude", Available: true,
		Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
	}}
	// A remote host that has not reported its models yet.
	st.Hosts = []protocol.Host{{ID: "host-vps", Name: "Nova VPS"}}

	if got := shortModelLabel(st, "host-vps", "claude-opus-4-6"); got != "Claude Opus 4.6" {
		t.Fatalf("shortModelLabel on a remote host without models = %q, want the hub's name %q", got, "Claude Opus 4.6")
	}
}

func TestMobileReactiveHygieneAndComposerScrollPreservation(t *testing.T) {
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	now := time.Unix(1_000_000, 0)
	var msgs []protocol.Message
	for i := range 24 {
		msgs = append(msgs, protocol.Message{
			ID:        fmt.Sprintf("msg-%d", i),
			ThreadID:  "th-1",
			Role:      protocol.RoleAssistant,
			Status:    "complete",
			Text:      fmt.Sprintf("Turn message %d with enough text to allow scrolling inside the chat timeline.", i),
			CreatedAt: now.Add(time.Duration(i) * time.Minute),
			UpdatedAt: now.Add(time.Duration(i) * time.Minute),
		})
	}
	st.ActiveMessages["th-1"] = msgs

	sh := NewShell()
	messagesLoaded(st, sh, "th-1")
	sh.MachinesFetched = true
	sh.HubsFetched = true
	tt := newPhoneTester(t, st, sh)

	// Walk through main tabs so all major sections are exercised for reactive hygiene.
	for _, tab := range []string{"Chat", "Agents", "More", "Inbox"} {
		tapByLabel(t, tt, tab)
		tt.Frame()
	}

	// Open th-1 chat, scroll partway, focus composer, and type.
	sh.openThread(st, "th-1")
	tt.Frame()
	sh.ChatScroll.ScrollTo(0, 120)
	tt.Frame()
	if err := tt.Focus("Message"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("draft in progress")
	tt.Frame()
	composerBefore := sh.ComposerEl
	scrollBefore := sh.ChatScroll.Y()
	if !tt.Focused("Message") {
		t.Fatal("expected Message composer to hold focus")
	}
	if scrollBefore <= 0 {
		t.Fatalf("expected non-zero ChatScroll.Y before message update, got %v", scrollBefore)
	}

	// Stream an update to an assistant message: composer element, focus, draft, and scroll must survive.
	st.Dispatch(func() {
		st.ActiveMessages["th-1"] = append(st.ActiveMessages["th-1"], protocol.Message{
			ID:        "msg-stream-24",
			ThreadID:  "th-1",
			Role:      protocol.RoleAssistant,
			Status:    "streaming",
			Text:      "Streaming reply chunk…",
			CreatedAt: now.Add(25 * time.Minute),
			UpdatedAt: now.Add(25 * time.Minute),
		})
		st.Touch(state.DomainMessages, state.DomainData)
	})
	tt.Frame()

	if sh.ComposerEl != composerBefore {
		t.Fatal("expected composer element instance to be preserved across message updates")
	}
	if !tt.Focused("Message") {
		t.Fatal("expected composer focus preserved across message updates")
	}
	if sh.DraftText != "draft in progress" {
		t.Fatalf("expected DraftText preserved, got %q", sh.DraftText)
	}
	if gotScroll := sh.ChatScroll.Y(); gotScroll != scrollBefore {
		t.Fatalf("expected ChatScroll.Y preserved (%v), got %v", scrollBefore, gotScroll)
	}

	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked reactive reads detected: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned writes detected: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static effects detected: %v", got)
	}
}

func TestMobileMachinesUnifiedListDedupesAndSwitchesHub(t *testing.T) {
	be := &mockMobileBackend{}
	vps := state.HubProfileView{ID: "hub-vps-1", Name: "Prod VPS", Kind: "remote", Address: "https://vps.tailnet:3773", Platform: "linux", Arch: "amd64"}
	box := state.HubProfileView{ID: "hub-box", Name: "Build box", Kind: "remote", Address: "http://box.lan:28480"}
	hubs := &mockMobileHubs{saved: []state.HubProfileView{vps, box}, activeID: vps.ID}
	st := seededAppState(be, hubs)
	st.ApplyHubProfiles(hubs.saved, hubs.activeID)
	st.Hosts = append(st.Hosts,
		protocol.Host{ID: "peer-box", Name: "box peer", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, HTTPURL: "http://BOX.lan:28480/"},
		protocol.Host{ID: "peer-direct", Name: "tail-peer", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportTailscale, Status: protocol.HostStatusOnline, HTTPURL: "http://tail-peer.ts.net:28480"},
		protocol.Host{ID: "peer-ssh", Name: "ssh-runner", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH, Status: protocol.HostStatusError},
	)
	sh := NewShell()
	sh.OpenMachines()
	sh.MachinesFetched = true
	sh.HubsFetched = true
	tt := newPhoneTester(t, st, sh)

	for _, want := range []string{"Machines", "Prod VPS", "Hub · Connected", "Build box", "tail-peer", "ssh-runner", "Error", "Add machine"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in unified mobile Machines section; texts=%q", want, tt.Texts())
		}
	}
	for _, absent := range []string{"Active hub", "Remote machines", "box peer", "Local machine"} {
		if tt.HasExactText(absent) {
			t.Fatalf("expected %q absent (legacy section, merged peer, or synthesized local); texts=%q", absent, tt.Texts())
		}
	}
	if _, ok := tt.Find("Use ssh-runner as Hub"); ok {
		t.Fatalf("SSH-only peer must not be switchable")
	}

	sh.HubToken = "stale-secret-token"
	sh.HubPairingCode = "NOVA-OLD1-2222"
	sh.HubTokenHeader = "X-Old-Token"
	tapByLabel(t, tt, "Use tail-peer as Hub")
	if !sh.HubPairSheetOpen || sh.HubURL != "http://tail-peer.ts.net:28480" || sh.HubName != "tail-peer" {
		t.Fatalf("tapping Use as Hub on unsaved peer must prefill pair sheet: open=%v url=%q name=%q", sh.HubPairSheetOpen, sh.HubURL, sh.HubName)
	}
	if sh.HubToken != "" || sh.HubPairingCode != "" || sh.HubTokenHeader != "" {
		t.Fatalf("tapping Use as Hub must clear stale credentials: tok=%q code=%q hdr=%q", sh.HubToken, sh.HubPairingCode, sh.HubTokenHeader)
	}

	sh2 := NewShell()
	sh2.OpenMachines()
	sh2.MachinesFetched = true
	sh2.HubsFetched = true
	tt2 := newPhoneTester(t, st, sh2)
	tapByLabel(t, tt2, "Use Build box as Hub")
	if len(hubs.switched) != 1 || hubs.switched[0] != "hub-box" {
		t.Fatalf("expected SwitchHub(hub-box), got %+v", hubs.switched)
	}
	if st.ActiveHub.ID != "hub-box" {
		t.Fatalf("expected Build box active after switch, got %+v", st.ActiveHub)
	}
}

type mockDiscoverMobileHubs struct {
	*mockMobileHubs
	mu          sync.Mutex
	discoverRes state.HubDiscoverResult
	tsAPIKey    string
	clearErr    error
	scanCount   int
}

func (m *mockDiscoverMobileHubs) DiscoverHubs(_ context.Context) (state.HubDiscoverResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scanCount++
	res := m.discoverRes
	res.HasTailscaleKey = m.tsAPIKey != ""
	return res, nil
}

func (m *mockDiscoverMobileHubs) HasTailscaleAPIKey() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tsAPIKey != ""
}

func (m *mockDiscoverMobileHubs) SetTailscaleAPIKey(token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(token) == "" && m.clearErr != nil {
		return m.clearErr
	}
	m.tsAPIKey = strings.TrimSpace(token)
	return nil
}

func TestMobileOnboardingAutoDiscoversTailscaleHubs(t *testing.T) {
	hubs := &mockDiscoverMobileHubs{
		mockMobileHubs: &mockMobileHubs{
			saved: []state.HubProfileView{
				{ID: "hub-vps-lan", Name: "Prod VPS", Kind: "remote", Address: "http://192.168.1.90:3773", HostID: "host-vps"},
			},
		},
		discoverRes: state.HubDiscoverResult{
			TailscaleActive: true,
			TailnetName:     "tail1f7c6.ts.net",
			Hubs: []state.DiscoveredHubView{
				{
					Name:        "Praetor",
					Address:     "http://praetor.tail1f7c6.ts.net:28480",
					HostID:      "host-praetor",
					Hostname:    "Praetor",
					Platform:    "darwin",
					Arch:        "arm64",
					Source:      "mdns",
					LatencyMs:   8,
					PairingMode: true,
				},
				{
					Name:       "Prod VPS",
					Address:    "https://vps.tail1f7c6.ts.net",
					HostID:     "host-vps",
					Hostname:   "vps",
					Platform:   "linux",
					Arch:       "amd64",
					Source:     "tailscale-api",
					LatencyMs:  24,
					SavedHubID: "hub-vps-lan",
				},
			},
		},
	}

	st := state.NewAppState(nil)
	st.Hubs = hubs
	st.SavedHubs = hubs.saved
	st.ActiveHub = state.HubProfileView{}
	st.Connection = state.ConnDisconnected
	sh := NewShell()
	sh.HubsFetched = true
	tt := newPhoneTester(t, st, sh)
	tt.Frame()

	if hubs.scanCount != 1 {
		t.Fatalf("expected automatic discovery scan on onboarding mount, got scanCount=%d", hubs.scanCount)
	}
	for _, want := range []string{"Found on Tailscale", "Praetor", "Pairing ready", "Prod VPS", "New address", "Scan all Tailscale devices"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q on onboarding discovery list; texts=%q", want, tt.Texts())
		}
	}
	// Untrusted mDNS hub ("Praetor") must NOT auto-fill credentials; only trusted tailscale-api ("Prod VPS") auto-fills.
	if sh.HubURL != "https://vps.tail1f7c6.ts.net" || sh.HubName != "Prod VPS" {
		t.Fatalf("expected trusted tailscale-api hub auto-filled (not untrusted mDNS), got url=%q name=%q", sh.HubURL, sh.HubName)
	}

	// Explicitly tapping the mDNS hub selects it.
	tapByLabel(t, tt, "Praetor")
	if sh.HubURL != "http://praetor.tail1f7c6.ts.net:28480" || sh.HubName != "Praetor" {
		t.Fatalf("expected explicit tap on Praetor to select it, got url=%q name=%q", sh.HubURL, sh.HubName)
	}

	// Tapping a saved hub discovered at a DIFFERENT address (LAN -> Tailscale) must prefill the new address instead of switching to the old LAN URL.
	tapByLabel(t, tt, "Prod VPS")
	if len(hubs.switched) != 0 {
		t.Fatalf("saved hub at changed address must not call SwitchHub with stale URL, got switched=%+v", hubs.switched)
	}
	if sh.HubURL != "https://vps.tail1f7c6.ts.net" {
		t.Fatalf("expected tapping Prod VPS at new address to fill new URL, got %q", sh.HubURL)
	}

	// Expand Tailscale API key box, type key, and Save & Scan.
	tapByLabel(t, tt, "Scan all Tailscale devices")
	if !sh.HubTailscaleKeyOpen {
		t.Fatal("expected Tailscale API key form open")
	}
	fieldNode, ok := tt.AccessByRole(ui.RoleTextField, "Tailscale API key")
	if !ok {
		t.Fatalf("expected Tailscale API key TextField; access=%+v", tt.AccessAll())
	}
	tt.ClickAt(ui.Point{X: fieldNode.Bounds.X + fieldNode.Bounds.W/2, Y: fieldNode.Bounds.Y + fieldNode.Bounds.H/2})
	tt.Type("tskey-api-demo-123")
	tt.Frame()
	if sh.HubTailscaleAPIKey != "tskey-api-demo-123" {
		t.Fatalf("expected Tailscale API key typed without focus drop, got %q", sh.HubTailscaleAPIKey)
	}
	tapByLabel(t, tt, "Save & Scan")
	if hubs.tsAPIKey != "tskey-api-demo-123" || !sh.HubDiscoverHasTSKey || hubs.scanCount < 2 {
		t.Fatalf("expected saved Tailscale API key & rescan, key=%q has=%v scans=%d", hubs.tsAPIKey, sh.HubDiscoverHasTSKey, hubs.scanCount)
	}

	// Removal failure must surface the error and keep HubDiscoverHasTSKey == true.
	hubs.clearErr = errors.New("keystore delete failed")
	tapByLabel(t, tt, "Scan all Tailscale devices")
	tapByLabel(t, tt, "Remove key")
	if !sh.HubDiscoverHasTSKey || !strings.Contains(sh.HubDiscoverWarning, "keystore delete failed") {
		t.Fatalf("expected failed key removal to keep state & show warning, has=%v warn=%q", sh.HubDiscoverHasTSKey, sh.HubDiscoverWarning)
	}

	// Scheme changes (http vs https on the same host) must never compare equal.
	if sameHubEndpoint("http://vps.tail1f7c6.ts.net", "https://vps.tail1f7c6.ts.net") {
		t.Fatal("expected http:// and https:// endpoints not to match")
	}
	if !sameHubEndpoint("https://VPS.tail1f7c6.ts.net:443/", "https://vps.tail1f7c6.ts.net") {
		t.Fatal("expected canonical equivalent https endpoints to match")
	}

	// Light and Dark switches render cleanly without reactive warnings.
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected static effects: %v", se)
	}
}

func TestMobileMachinesBoatClientlessSignIn(t *testing.T) {
	be := &mockMobileBackend{
		boatOAuthStartRes: &protocol.SandboxOAuthStatusResult{
			ProviderID:      protocol.SandboxProviderBoat,
			Pending:         true,
			FlowID:          2,
			Mode:            "claim",
			VerificationURI: "https://boat.dev/api/boat/agent/identity/claim?claim_attempt_token=mob-1",
			UserCode:        "482910",
			IntervalSeconds: 2,
		},
	}

	hub := state.HubProfileView{ID: "hub-1", Name: "Praetor", Kind: "remote", Address: "http://praetor.ts.net:28480"}
	hubs := &mockMobileHubs{saved: []state.HubProfileView{hub}, activeID: hub.ID}
	st := seededAppState(be, hubs)
	st.ApplyHubProfiles(hubs.saved, hubs.activeID)
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{
			ID:        protocol.SandboxProviderBoat,
			Name:      "boat.dev",
			Available: true,
		},
	}

	sh := NewShell()
	sh.OpenMachines()
	sh.MachinesFetched = true
	sh.HubsFetched = true
	tt := newPhoneTester(t, st, sh)
	tt.Resize(390, 3000) // the providers are at the end of the page
	tt.Frame()

	if !tt.HasText("boat.dev") {
		t.Fatalf("expected boat.dev row on Machines tab; texts=%q", tt.Texts())
	}
	settings := func() *pages.Pages { return perHub(sh, pages.NewPages) }
	open := func() bool { return sh.Page == (PageRef{machinesPage, boatItem}) }
	code := func() string {
		if ch := settings().Settings.BoatChallenge.Peek(); ch != nil {
			return ch.Code
		}
		return ""
	}
	tapByLabel(t, tt, "Sign in to boat.dev")
	tt.Advance(400 * time.Millisecond)
	if !open() {
		t.Fatal("expected Boat auth form expanded")
	}

	// Provider hydration can finish after the sheet opens.
	st.SandboxProviders[0].Credentials.Configured = true
	st.Touch(state.DomainData)
	tt.Advance(400 * time.Millisecond)
	if open() {
		t.Fatal("an existing connection should dismiss the email form")
	}
	st.SandboxProviders[0].Credentials.Configured = false
	st.Touch(state.DomainData)
	tt.Frame()
	tapByLabel(t, tt, "Sign in to boat.dev")
	tt.Advance(400 * time.Millisecond)

	emailNode, ok := tt.AccessByRole(ui.RoleTextField, "Boat.dev email")
	if !ok {
		t.Fatalf("expected Boat.dev email TextField; access=%+v", tt.AccessAll())
	}
	tt.ClickAt(ui.Point{X: emailNode.Bounds.X + emailNode.Bounds.W/2, Y: emailNode.Bounds.Y + emailNode.Bounds.H/2})
	tt.Type("user@boat.test")
	tt.Frame()
	if got := settings().Settings.BoatOAuthEmail.Peek(); got != "user@boat.test" {
		t.Fatalf("expected the email typed without focus drop, got %q", got)
	}

	tapByLabel(t, tt, "Get code")
	be.mu.Lock()
	var startParams *protocol.SandboxOAuthStartParams
	for _, rc := range be.rpcCalls {
		if rc.Method == protocol.MethodSandboxOAuthStart {
			p := rc.Params.(protocol.SandboxOAuthStartParams)
			startParams = &p
		}
	}
	be.mu.Unlock()
	if startParams == nil || startParams.Email != "user@boat.test" || startParams.ClientID != "" {
		t.Fatalf("expected clientless sandbox.oauthStart with email, got %+v", startParams)
	}
	if len(tt.OpenedURLs()) != 0 || tt.HasText("Get code") || tt.HasText("Boat.dev email") {
		t.Fatalf("expected only the code step before opening the browser; texts=%q", tt.Texts())
	}
	for _, want := range []string{"482 910", "Copy code & open browser"} {
		if !tt.HasText(want) {
			t.Fatalf("expected pending mobile Boat UI text %q; texts=%q", want, tt.Texts())
		}
	}

	tapByLabel(t, tt, "Copy code & open browser")
	tt.Frame()
	tt.Frame()
	if tt.Clipboard() != "482910" || len(tt.OpenedURLs()) != 1 || tt.OpenedURLs()[0] != be.boatOAuthStartRes.VerificationURI {
		t.Fatalf("expected unformatted code and Boat URL, got %q and %v", tt.Clipboard(), tt.OpenedURLs())
	}

	// S8: A stale OAuthError from an earlier attempt (OAuthFlowID=1 != FlowID=2)
	// or a stored revoked error must not discard the active code card.
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{
		Configured:   false,
		Revoked:      true,
		OAuthPending: false,
		OAuthFlowID:  1,
		OAuthError:   "previous attempt expired",
		Error:        "Boat OAuth connection was revoked. Sign in again in Settings.",
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if code() != "482910" || !tt.HasText("Waiting for approval on boat.dev…") {
		t.Fatalf("stale OAuthError from earlier flow must not discard mobile code; code=%q", code())
	}

	// R4-1: A newer flow ID (OAuthFlowID=3 > FlowID=2) supersedes this code and notifies the user.
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{
		Configured:   false,
		OAuthPending: false,
		OAuthFlowID:  3,
		OAuthError:   "expired",
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if code() != "" || !strings.Contains(settings().Settings.BoatOAuthStatusErr.Peek(), "newer Boat sign-in") {
		t.Fatalf("expected newer flow ID to supersede code; code=%q err=%q", code(), settings().Settings.BoatOAuthStatusErr.Peek())
	}

	// Restart on epoch 0, then verify hub switch from initial epoch 0 clears pending claim state.
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{}
	st.Touch(state.DomainData)
	tt.Frame()
	tapByLabel(t, tt, "Get code")
	if code() != "482910" {
		t.Fatalf("expected pending mobile Boat code before hub switch, got %q", code())
	}

	// S4: Switching hubs from initial epoch 0 must clear pending claim state.
	last := settings().Settings
	st.ResetForHubSwitch()
	tt.Frame()
	if code() != "" || last.BoatChallenge.Peek() != nil {
		t.Fatalf("expected hub switch from epoch 0 to clear pending mobile Boat code, got %q", code())
	}

	if open() || settings().Settings.BoatOAuthEmail.Peek() != "" {
		t.Fatal("hub switch should dismiss the old form and clear its email")
	}
	tt.Advance(400 * time.Millisecond)
	// Start again on new hub epoch and complete connection.
	st.SandboxProviders = []protocol.SandboxProviderInfo{{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Available: true}}
	st.Touch(state.DomainData)
	tt.Frame()
	tapByLabel(t, tt, "Sign in to boat.dev")
	tt.Advance(400 * time.Millisecond)
	emailNode, ok = tt.AccessByRole(ui.RoleTextField, "Boat.dev email")
	if !ok {
		t.Fatal("missing email input after hub switch")
	}
	tapRect(tt, emailNode.Bounds)
	tt.Type("user@boat.test")
	tapByLabel(t, tt, "Get code")
	if code() != "482910" {
		t.Fatalf("expected pending mobile Boat code after restart, got %q", code())
	}

	// Hub pushes TableSandboxes hint with connected Boat credentials.
	st.SandboxProviders[0].Credentials = protocol.SandboxCredentialStatus{
		Configured:   true,
		Source:       "oauth",
		AuthMethod:   "oauth",
		AccountEmail: "user@boat.test",
		MaskedHint:   "user@boat.test",
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if code() != "" || open() {
		t.Fatalf("expected pending Boat state to clear on connect, code=%q open=%v", code(), open())
	}
	tt.Advance(400 * time.Millisecond)
	if !tt.HasText("Connected") || !tt.HasText("user@boat.test") {
		t.Fatalf("expected connected boat.dev row; texts=%q", tt.Texts())
	}

	tapByLabel(t, tt, "Manage boat.dev")
	tt.Advance(400 * time.Millisecond)
	tapByLabel(t, tt, "Disconnect Boat")
	be.mu.Lock()
	disconnected := false
	for _, rc := range be.rpcCalls {
		if rc.Method == protocol.MethodSandboxOAuthDisconnect {
			disconnected = true
		}
	}
	be.mu.Unlock()
	if !disconnected {
		t.Fatal("expected sandbox.oauthDisconnect RPC call")
	}

	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		tt.Frame()
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked reads: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected owned writes: %v", w)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected static effects: %v", se)
	}
}
