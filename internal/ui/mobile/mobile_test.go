package mobile

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type mockMobileBackend struct {
	state.BaseBackend

	mu           sync.Mutex
	sent         []protocol.MessageSendParams
	created      []protocol.ThreadCreateParams
	updated      []protocol.ThreadUpdateParams
	resolved     []protocol.RequestResolveParams
	archived     []string
	stopped      []string
	rpcCalls     []rpcCallRecord
	prefsUpdated []protocol.AppPreferences
	threads      []protocol.Thread
	projects     []protocol.Project
	providers    []protocol.ProviderInfo
	hosts        []protocol.Host
	sandboxes    []protocol.SandboxInstance
}

type rpcCallRecord struct {
	Method string
	Params any
}

func (m *mockMobileBackend) Call(_ context.Context, method string, params any, result any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rpcCalls = append(m.rpcCalls, rpcCallRecord{Method: method, Params: params})
	switch method {
	case protocol.MethodHostList:
		return copyJSON(protocol.HostListResult{Hosts: m.hosts}, result)
	case protocol.MethodSandboxList:
		return copyJSON(protocol.SandboxListResult{Sandboxes: m.sandboxes}, result)
	case protocol.MethodSandboxProviders:
		return copyJSON(protocol.SandboxProvidersResult{}, result)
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

func (m *mockMobileBackend) ListMessages(_ context.Context, _ protocol.MessageListParams) (protocol.MessageListResult, error) {
	return protocol.MessageListResult{}, nil
}

func (m *mockMobileBackend) CreateThread(_ context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.created = append(m.created, p)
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
	}, nil
}

func (m *mockMobileBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updated = append(m.updated, p)
	return protocol.Thread{ID: p.ID}, nil
}

func (m *mockMobileBackend) ArchiveThread(_ context.Context, id string, _ bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.archived = append(m.archived, id)
	return nil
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

type mockMobileHubs struct {
	mu       sync.Mutex
	added    []state.HubConnectParams
	switched []string
	saved    []state.HubProfileView
	activeID string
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
	h.activeID = hubID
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
	h.activeID = prof.ID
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
	tt.FingerDown(x, y)
	tt.Frame()
	tt.FingerUp(x, y)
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

func newPhoneTester(st *state.AppState, s *Shell) *ui.Tester {
	tt := ui.NewTester(func(c *ui.Context) {
		RootView(c, st, s)
	}, 390, 844)
	tt.SetInsets(47, 0, 34, 0)
	tt.Frame()
	tt.Frame()
	return tt
}

func seededAppState(be *mockMobileBackend, hubs *mockMobileHubs) *state.AppState {
	st := state.NewAppState(be)
	st.Hubs = hubs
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
		{ID: "proj-1", Name: "capy-swarm", RootPath: "/srv/repos/capy-swarm"},
	}
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Prod VPS", Kind: protocol.HostKindLocal, Status: protocol.HostStatusOnline, IsLocal: true, Platform: "linux", Arch: "amd64"},
		{ID: "host-boat-1", Name: "boat-worker", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64"},
	}
	st.Sandboxes = []protocol.SandboxInstance{
		{ID: "sb-1", ProviderID: protocol.SandboxProviderBoat, HostID: "host-boat-1", Name: "boat-worker", State: "running", Size: "default"},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:   "claude",
			Name: "Claude Code",
			Models: []protocol.ModelInfo{
				{ID: "claude-sonnet-4-5", ProviderID: "claude", Name: "Claude Sonnet 4.5", Enabled: true},
			},
		},
		{
			ID:   "codex",
			Name: "Codex",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5-codex", ProviderID: "codex", Name: "GPT-5 Codex", Enabled: true},
			},
		},
		{
			ID:   "antigravity",
			Name: "Antigravity",
			Models: []protocol.ModelInfo{
				{ID: "gemini-2.5-pro", ProviderID: "antigravity", Name: "Gemini 2.5 Pro", Enabled: true},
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
	st.Hubs = hubs
	st.ActiveHub = state.DefaultLocalHubProfile()
	st.Connection = state.ConnDisconnected

	sh := NewShell()
	tt := newPhoneTester(st, sh)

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
	tt := newPhoneTester(st, sh)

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
	if _, ok := tt.Find("Release Captain, Coordinates nightly builds · 1 crew · Prod VPS"); !ok {
		t.Fatalf("expected Captain row visible in Agents tab")
	}

	tapByLabel(t, tt, "Machines")
	if sh.ActiveTab != TabMachines {
		t.Fatalf("expected TabMachines after tapping Machines, got %d", sh.ActiveTab)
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
	tt := newPhoneTester(st, sh)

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
	tapByLabel(t, tt, "Model Claude Sonnet 4.5")
	if !sh.ModelSheetOpen {
		t.Fatalf("expected ModelSheetOpen=true")
	}
	advanceFrames(tt, 1*time.Second)

	tapByLabel(t, tt, "High")
	if sh.DraftEffort != protocol.EffortHigh {
		t.Fatalf("expected DraftEffort=high, got %q", sh.DraftEffort)
	}

	tapByLabel(t, tt, "GPT-5 Codex, Codex")
	advanceFrames(tt, 1*time.Second)
	if sh.DraftModelID != "gpt-5-codex" || sh.DraftProviderID != "codex" {
		t.Fatalf("expected codex/gpt-5-codex selected, got %q/%q", sh.DraftProviderID, sh.DraftModelID)
	}
	if sh.ModelSheetOpen {
		t.Fatalf("expected ModelSheetOpen=false after selecting model")
	}

	// Open Access bottom sheet, pick Full access.
	tapByLabel(t, tt, "Access Ask")
	if !sh.AccessSheetOpen {
		t.Fatalf("expected AccessSheetOpen=true")
	}
	advanceFrames(tt, 1*time.Second)

	tapByLabel(t, tt, "Full, Run commands and edit files without asking")
	advanceFrames(tt, 1*time.Second)
	if sh.DraftPermission != protocol.PermissionFullAccess {
		t.Fatalf("expected PermissionFullAccess, got %q", sh.DraftPermission)
	}

	// Send a message.
	sh.DraftText = "Ship Android APK build"
	tt.Frame()
	tapByLabel(t, tt, "Send message")

	be.mu.Lock()
	sent := append([]protocol.MessageSendParams(nil), be.sent...)
	be.mu.Unlock()
	if len(sent) != 1 {
		t.Fatalf("expected 1 SendMessage call, got %d", len(sent))
	}
	if sent[0].ThreadID != "th-1" || sent[0].Text != "Ship Android APK build" ||
		sent[0].ModelID != "gpt-5-codex" || sent[0].Effort != protocol.EffortHigh ||
		sent[0].PermissionMode != protocol.PermissionFullAccess {
		t.Fatalf("unexpected SendMessage params: %+v", sent[0])
	}

	// Tap Back button to return cleanly to Inbox.
	tapByLabel(t, tt, "Back")
	if sh.ActiveThreadID != "" || sh.ActiveTab != TabInbox {
		t.Fatalf("expected return to Inbox, got thread=%q tab=%d", sh.ActiveThreadID, sh.ActiveTab)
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
	sh.MessagesLoaded["th-1"] = true

	tt := newPhoneTester(st, sh)

	// 1. Resolve Permission takeover card with "Allow once".
	tapByLabel(t, tt, "Allow once")

	// 2. Toggle reveal on masked EnvRequest input, populate secret, and tap "Save secrets".
	tapByLabel(t, tt, "Show OPENAI_API_KEY")
	if !sh.EnvRevealed["req-env-1:OPENAI_API_KEY"] {
		t.Fatalf("expected EnvRevealed toggled to true")
	}
	tapByLabel(t, tt, "Hide OPENAI_API_KEY")
	if sh.EnvRevealed["req-env-1:OPENAI_API_KEY"] {
		t.Fatalf("expected EnvRevealed toggled back to false")
	}

	*sh.envDraftPtr("req-env-1:OPENAI_API_KEY", "") = "sk-mobile-secret"
	tt.Frame()
	tapByLabel(t, tt, "Save secrets")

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
		resolved[1].Resolution.EnvValues["OPENAI_API_KEY"] != "sk-mobile-secret" {
		t.Fatalf("unexpected env resolution: %+v", resolved[1])
	}
	if _, leaked := sh.EnvDrafts["req-env-1:OPENAI_API_KEY"]; leaked {
		t.Fatalf("expected plaintext secret draft cleared after Save secrets")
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
	sh.ActiveTab = TabMachines
	sh.MachinesFetched = true
	sh.HubsFetched = true

	tt := newPhoneTester(st, sh)

	// Tap Stop on running boat.dev sandbox.
	tapByLabel(t, tt, "Stop boat-worker")
	if len(st.Sandboxes) == 0 || st.Sandboxes[0].State != "stopped" {
		t.Fatalf("expected sandbox stopped after tapping Stop, got %+v", st.Sandboxes)
	}

	// Scroll down to Appearance section on 390x844 phone screen.
	tt.FingerDown(195, 700)
	tt.Frame()
	for y := float32(660); y >= 180; y -= 40 {
		tt.FingerMove(195, y)
		tt.Frame()
		tt.Advance(16 * time.Millisecond)
	}
	tt.FingerUp(195, 180)
	advanceFrames(tt, 600*time.Millisecond)

	// Toggle Dark theme mode and Teal accent swatch.
	tapByLabel(t, tt, "Dark")
	if st.ThemeMode != "dark" || !st.DarkMode {
		t.Fatalf("expected dark mode enabled, got mode=%q dark=%v", st.ThemeMode, st.DarkMode)
	}

	tapByLabel(t, tt, "Accent Teal")
	if st.Accent != "Teal" {
		t.Fatalf("expected st.Accent=Teal, got %q", st.Accent)
	}
	if st.ResolvedAccentColor() != theme.AccentByName("Teal") {
		t.Fatalf("expected resolved accent color to match Teal")
	}
	be.mu.Lock()
	prefsCount := len(be.prefsUpdated)
	be.mu.Unlock()
	if prefsCount < 2 {
		t.Fatalf("expected UpdateSettings called for theme and accent changes, got %d", prefsCount)
	}
}

func (m *mockMobileBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	proj := protocol.Project{
		ID:       "proj-remote-1",
		HostID:   p.HostID,
		Name:     p.Name,
		RootPath: p.RootPath,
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
	sh.MessagesLoaded["th-1"] = true

	tt := newPhoneTester(st, sh)

	// Select "Android" option and submit clarifying answer.
	tapByLabel(t, tt, "Android")
	tapByLabel(t, tt, "Send answer")

	be.mu.Lock()
	resolved := append([]protocol.RequestResolveParams(nil), be.resolved...)
	be.mu.Unlock()
	if len(resolved) != 1 || resolved[0].ID != "req-clarify-1" ||
		len(resolved[0].Resolution.Answers["q1"]) != 1 ||
		resolved[0].Resolution.Answers["q1"][0] != "android" {
		t.Fatalf("unexpected clarify resolution: %+v", resolved)
	}

	// Open Project & Host sheet, switch to Remote path, and attach a path on VPS.
	tapByLabel(t, tt, "Project and host Prod VPS · capy-swarm")
	if !sh.ProjectSheetOpen {
		t.Fatalf("expected ProjectSheetOpen=true")
	}
	advanceFrames(tt, 1*time.Second)

	tapByLabel(t, tt, "Remote path")
	sh.RemotePathInput = "/srv/repos/nova-mobile"
	tt.Frame()
	tapByLabel(t, tt, "Attach remote path")
	advanceFrames(tt, 500*time.Millisecond)

	if sh.DraftProjectID != "proj-remote-1" {
		t.Fatalf("expected DraftProjectID=proj-remote-1, got %q", sh.DraftProjectID)
	}
	if sh.ProjectSheetOpen {
		t.Fatalf("expected ProjectSheetOpen=false after attaching path")
	}
}
