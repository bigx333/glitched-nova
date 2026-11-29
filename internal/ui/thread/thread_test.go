package thread_test

import (
	"context"
	"image"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
	"capy/internal/ui/thread"
)

type mockBackend struct {
	state.BaseBackend
	mu               sync.Mutex
	createdProjects  []protocol.ProjectCreateParams
	createdThreads   []protocol.ThreadCreateParams
	sentMessages     []protocol.MessageSendParams
	resolvedRequests []protocol.RequestResolveParams
	stoppedThreads   []protocol.ThreadStopParams
	calledMethods    []string
	fullToolOutput   string
}

func (m *mockBackend) Call(_ context.Context, method string, _ any, result any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calledMethods = append(m.calledMethods, method)
	if method == protocol.MethodThreadReadToolOutput {
		if out, ok := result.(*protocol.ThreadReadToolOutputResult); ok {
			out.Content = m.fullToolOutput
			out.EOF = true
		}
	}
	return nil
}

func (m *mockBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createdProjects = append(m.createdProjects, p)
	return protocol.Project{
		ID:            "proj-created",
		Name:          p.Name,
		RootPath:      p.RootPath,
		DefaultBranch: p.DefaultBranch,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}, nil
}

func (m *mockBackend) CreateThread(_ context.Context, p protocol.ThreadCreateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.createdThreads = append(m.createdThreads, p)
	return protocol.Thread{
		ID:           "th-new-1",
		Kind:         protocol.ThreadKindThread,
		ProjectID:    p.ProjectID,
		Title:        p.Title,
		Status:       protocol.ThreadStatusWorking,
		ProviderID:   p.ProviderID,
		ModelID:      p.ModelID,
		Effort:       p.Effort,
		WorktreeMode: p.WorktreeMode,
		Branch:       p.BaseBranch,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}, nil
}

func (m *mockBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sentMessages = append(m.sentMessages, p)
	return protocol.MessageSendResult{}, nil
}

func (m *mockBackend) ResolveRequest(_ context.Context, p protocol.RequestResolveParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolvedRequests = append(m.resolvedRequests, p)
	return nil
}

func (m *mockBackend) StopThread(_ context.Context, p protocol.ThreadStopParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stoppedThreads = append(m.stoppedThreads, p)
	return nil
}

func assertValidRGBA(t *testing.T, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("expected non-empty RGBA image, got %v", img)
	}
	b := img.Bounds()
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	diff := 0
	for y := b.Min.Y; y < b.Max.Y; y += 8 {
		for x := b.Min.X; x < b.Max.X; x += 8 {
			if img.RGBAAt(x, y) != first {
				diff++
			}
		}
	}
	if diff < 10 {
		t.Fatalf("rendered image looks blank or uniform (diff=%d)", diff)
	}
}

func TestHomeViewEmptyProjectPickerModelAndSubmit(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Providers = []protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", ContextWindow: 200000, Enabled: true},
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", ContextWindow: 200000, Enabled: true},
			},
		},
		{
			ID:            "codex",
			Name:          "Codex",
			Available:     true,
			Authenticated: true,
			Models: []protocol.ModelInfo{
				{ID: "gpt-5.3-codex", ProviderID: "codex", Name: "GPT-5.3 Codex", ContextWindow: 256000, Enabled: true},
			},
		},
	}

	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.HomeView(c, st)
	}

	tt := ui.NewTester(view, 1280, 840)

	// 1. Empty project welcome picker should appear.
	if !tt.HasText("Link your first local repository") || !tt.HasText("Start a new thread") {
		t.Fatalf("expected HomeWelcome empty project card; texts=%q", tt.Texts())
	}
	lightImg := tt.Image()
	assertValidRGBA(t, lightImg)

	// Add a project via the welcome card.
	if err := tt.Click("Add Project"); err != nil {
		t.Fatalf("click Add Project failed: %v", err)
	}
	if len(st.Projects) != 1 || len(mb.createdProjects) != 1 {
		t.Fatalf("expected 1 created project, got state=%d backend=%d", len(st.Projects), len(mb.createdProjects))
	}
	// Welcome card should dismiss once projects exist.
	if tt.HasText("Link your first local repository") {
		t.Fatalf("expected welcome card hidden after adding project")
	}

	// 2. Open ModelPicker and switch to Codex model.
	if err := tt.Click("Claude Opus 4.6"); err != nil {
		t.Fatalf("click model picker failed: %v", err)
	}
	if err := tt.ChooseMenuItem("GPT-5.3 Codex"); err != nil {
		t.Fatalf("choose Codex model failed: %v", err)
	}
	if !tt.HasText("GPT-5.3 Codex") {
		t.Fatalf("expected GPT-5.3 Codex selected; texts=%q", tt.Texts())
	}

	// 3. Test starter chip fills draft, and @ mention trigger shows popup.
	if err := tt.Click("Review uncommitted diff"); err != nil {
		t.Fatalf("click starter chip failed: %v", err)
	}
	// Submit using Start button.
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start failed: %v", err)
	}
	if len(mb.createdThreads) != 1 {
		t.Fatalf("expected 1 created thread on submit, got %d", len(mb.createdThreads))
	}
	if mb.createdThreads[0].ProviderID != "codex" || mb.createdThreads[0].ModelID != "gpt-5.3-codex" {
		t.Fatalf("expected codex/gpt-5.3-codex on created thread, got %+v", mb.createdThreads[0])
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != "th-new-1" {
		t.Fatalf("expected navigation to created thread, got %+v", st.ActiveRoute())
	}

	// 4. Verify Dark mode render and distinct pixel contrast.
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertValidRGBA(t, darkImg)
	if lightImg.RGBAAt(12, 12) == darkImg.RGBAAt(12, 12) {
		t.Fatal("expected distinct Light and Dark background pixels in HomeView")
	}
}

func TestChatViewTimelineToolsVersionsCopyAndDiffs(t *testing.T) {
	mb := &mockBackend{
		fullToolOutput: "PASS\nok capy/internal/ui/thread 0.42s\nFULL_JOURNAL_LINE",
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-chat-1"
	now := time.Now()
	exitZero := 0

	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "capy-swarm", RootPath: "/Users/dev/capy-swarm", DefaultBranch: "main"},
	}
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		ProjectID:    "proj-1",
		Title:        "Build thread chat UI",
		Status:       protocol.ThreadStatusIdle,
		ProviderID:   "claude",
		ModelID:      "claude-sonnet-4-6",
		Effort:       protocol.EffortHigh,
		WorktreeMode: "worktree",
		WorktreePath: "/tmp/wt/capy-chat",
		Branch:       "feat/chat-ui",
		DiffStat:     &protocol.DiffStat{FilesChanged: 3, Additions: 128, Deletions: 14},
		ContextUsage: &protocol.ContextUsage{
			UsedTokens:  42000,
			LimitTokens: 200000,
			PercentUsed: 21,
			Segments: []protocol.ContextSegment{
				{Label: "system", Tokens: 4000},
				{Label: "messages", Tokens: 38000},
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	})

	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID:            "m-user-1",
			ThreadID:      tid,
			Role:          protocol.RoleUser,
			Status:        "complete",
			Text:          "Implement version one prompt",
			ActiveVersion: 1,
			VersionCount:  2,
			Versions: []protocol.MessageVersion{
				{VersionID: "v1", Index: 1, Text: "Implement version one prompt", CreatedAt: now},
				{VersionID: "v2", Index: 2, Text: "Implement version two prompt", CreatedAt: now},
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "m-asst-1",
			ThreadID:  tid,
			RunID:     "run-1",
			Role:      protocol.RoleAssistant,
			Status:    "streaming",
			ModelID:   "claude-sonnet-4-6",
			Reasoning: "Checking layout geometry and virtualized list bindings.",
			Text:      "## Summary\n\n> [!NOTE]\n> Streaming markdown works with GFM alerts, inline math $E=mc^2$, and `internal/ui/thread/timeline.go`.\n\n```go\nfmt.Println(\"hello capy\")\n```\n",
			Parts: []protocol.ContentPart{
				{Type: "diff_ref", Path: "internal/ui/thread/timeline.go"},
			},
			Usage:     &protocol.TokenUsage{TotalTokens: 1450},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "m-compact-1",
			ThreadID:  tid,
			Role:      protocol.RoleSystem,
			Status:    "complete",
			Text:      "Compacted 12 earlier messages.",
			Parts:     []protocol.ContentPart{{Type: "compact"}},
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "m-err-1",
			ThreadID:  tid,
			Role:      protocol.RoleAssistant,
			Status:    "error",
			Text:      "Provider rate limit exceeded",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "ti-1",
			ThreadID:      tid,
			RunID:         "run-1",
			MessageID:     "m-asst-1",
			Kind:          protocol.TurnItemCommand,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "bash",
			Title:         "go test ./internal/ui/thread",
			OutputPreview: "ok capy/internal/ui/thread",
			ExitCode:      &exitZero,
			DurationMs:    420,
			JournalLength: 1024,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		{
			ID:           "ti-2",
			ThreadID:     tid,
			RunID:        "run-1",
			MessageID:    "m-asst-1",
			Kind:         protocol.TurnItemFileEdit,
			Phase:        protocol.TurnPhaseRunning,
			ToolName:     "edit_file",
			Title:        "Update timeline.go",
			TouchedPaths: []string{"internal/ui/thread/timeline.go"},
			CreatedAt:    now,
			UpdatedAt:    now,
		},
	}
	st.CommandOutputs["ti-1"] = "ok capy/internal/ui/thread (tail)"

	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.ChatView(c, st, tid)
	}

	tt := ui.NewTester(view, 920, 860)

	// 1. Verify streaming markdown, tool cluster, diff card, version switcher, footer diffstat.
	if !tt.HasText("Implement version one prompt") || !tt.HasText("1/2") {
		t.Fatalf("expected UserMessage with 1/2 version switcher; texts=%q", tt.Texts())
	}
	if !tt.HasText("go test ./internal/ui/thread") {
		t.Fatalf("expected expanded running ActivityCluster with ToolRow; texts=%q", tt.Texts())
	}
	if !tt.HasText("Context compacted") || !tt.HasText("Provider rate limit exceeded") {
		t.Fatalf("expected SummaryCard and ErrorRow; texts=%q", tt.Texts())
	}
	if !tt.HasText("+128") || !tt.HasText("-14") || !tt.HasText("feat/chat-ui") {
		t.Fatalf("expected ComposerFooter branch and DiffStat; texts=%q", tt.Texts())
	}

	lightImg := tt.Image()
	assertValidRGBA(t, lightImg)

	// 2. Switch user message branch version from 1/2 to 2/2.
	if err := tt.Click("Next version"); err != nil {
		t.Fatalf("click Next version failed: %v", err)
	}
	if !tt.HasText("Implement version two prompt") || !tt.HasText("2/2") {
		t.Fatalf("expected switched message version 2/2; texts=%q", tt.Texts())
	}

	// 3. Expand tool output tail and click "Load full output".
	if err := tt.Click("Output go test ./internal/ui/thread"); err != nil {
		t.Fatalf("click Output toggle failed: %v", err)
	}
	if !tt.HasText("ok capy/internal/ui/thread (tail)") {
		t.Fatalf("expected live output tail; texts=%q", tt.Texts())
	}
	if err := tt.Click("Load full output"); err != nil {
		t.Fatalf("click Load full output failed: %v", err)
	}
	if !strings.Contains(st.CommandOutputs["ti-1"], "FULL_JOURNAL_LINE") {
		t.Fatalf("expected full tool output loaded, got %q", st.CommandOutputs["ti-1"])
	}

	// 4. Click Copy on assistant message and verify clipboard populated.
	if err := tt.Click("Copy message"); err != nil {
		t.Fatalf("click Copy failed: %v", err)
	}
	if !strings.Contains(tt.Clipboard(), "Streaming markdown works") {
		t.Fatalf("expected clipboard to contain assistant markdown, got %q", tt.Clipboard())
	}

	// 5. Click footer DiffStat chip to open Diffs pane.
	if err := tt.Click("Diff stat +128 -14"); err != nil {
		t.Fatalf("click DiffStat chip failed: %v", err)
	}
	layout := st.LayoutForThread(tid)
	side := layout.Root.LastLeaf()
	if side == nil || side.ActiveTab() == nil || side.ActiveTab().Kind != state.PaneDiffs {
		t.Fatalf("expected Diffs pane focused after clicking DiffStat chip")
	}

	// 6. Verify settled markdown.View transition + Dark mode render.
	st.ActiveMessages[tid][1].Status = "complete"
	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertValidRGBA(t, darkImg)
	if lightImg.RGBAAt(12, 12) == darkImg.RGBAAt(12, 12) {
		t.Fatal("expected distinct Light and Dark background pixels in ChatView")
	}
}

func TestTakeoversClarifyHotkeyPermissionEnvAndMessageQueue(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-takeover-1"
	now := time.Now()

	st.UpsertThread(protocol.Thread{
		ID:             tid,
		Title:          "Interactive takeovers",
		Status:         protocol.ThreadStatusWorking,
		ActiveRunID:    "run-99",
		NeedsAttention: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	})

	st.ActiveRequests[tid] = []protocol.RuntimeRequest{
		{
			ID:       "req-clarify-1",
			ThreadID: tid,
			RunID:    "run-99",
			Kind:     protocol.RequestKindClarify,
			Status:   protocol.RequestStatusPending,
			Title:    "Choose deployment target",
			Questions: []protocol.ClarifyQuestion{
				{
					ID:         "q1",
					Prompt:     "Which database engine should we target?",
					AllowOther: true,
					Options: []protocol.ClarifyOption{
						{ID: "sqlite", Label: "SQLite (local)", Recommended: true},
						{ID: "postgres", Label: "PostgreSQL"},
					},
				},
			},
			CreatedAt: now,
		},
		{
			ID:          "req-perm-1",
			ThreadID:    tid,
			RunID:       "run-99",
			Kind:        protocol.RequestKindPermission,
			Status:      protocol.RequestStatusPending,
			Title:       "Allow shell command",
			ToolName:    "bash",
			Command:     "git push origin feat/chat-ui",
			Description: "Push branch to remote origin",
			CreatedAt:   now,
		},
		{
			ID:       "req-env-1",
			ThreadID: tid,
			RunID:    "run-99",
			Kind:     protocol.RequestKindEnvRequest,
			Status:   protocol.RequestStatusPending,
			Title:    "Missing API credentials",
			EnvFields: []protocol.EnvRequestField{
				{Key: "ANTHROPIC_API_KEY", Description: "Claude API key", Secret: true, Required: true, DefaultVal: "sk-test-123"},
			},
			CreatedAt: now,
		},
	}

	st.QueuedMessages[tid] = []protocol.QueuedMessage{
		{ID: "qm-1", ThreadID: tid, Text: "Follow-up: add dark mode test", Position: 0, CreatedAt: now},
		{ID: "qm-2", ThreadID: tid, Text: "Follow-up: update changelog", Position: 1, CreatedAt: now},
	}

	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.ChatView(c, st, tid)
	}

	tt := ui.NewTester(view, 980, 900)

	// 1. ClarifyTakeover should be active first; press hotkey '2' to select PostgreSQL, then click Submit.
	if !tt.HasText("Choose deployment target") || !tt.HasText("PostgreSQL") {
		t.Fatalf("expected ClarifyTakeover visible; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.Key2)
	if err := tt.Click("Submit"); err != nil {
		t.Fatalf("click Clarify Submit failed: %v", err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "req-clarify-1" {
		t.Fatalf("expected Clarify request resolved, got %+v", mb.resolvedRequests)
	}
	gotAns := mb.resolvedRequests[0].Resolution.Answers["q1"]
	if len(gotAns) != 1 || gotAns[0] != "postgres" {
		t.Fatalf("expected hotkey '2' to answer 'postgres', got %+v", gotAns)
	}

	// 2. PermissionRequestTakeover should now be active; press Cmd+Enter to Allow.
	if !tt.HasText("Allow shell command") || !tt.HasText("$ git push origin feat/chat-ui") {
		t.Fatalf("expected PermissionRequestTakeover visible next; texts=%q", tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 2 || mb.resolvedRequests[1].ID != "req-perm-1" || mb.resolvedRequests[1].Resolution.Decision != "allow" {
		t.Fatalf("expected Cmd+Enter to resolve permission request with allow, got %+v", mb.resolvedRequests)
	}

	// 3. EnvironmentRequestTakeover should now be active; click Save to Project.
	if !tt.HasText("Missing API credentials") || !tt.HasText("ANTHROPIC_API_KEY *") {
		t.Fatalf("expected EnvironmentRequestTakeover visible next; texts=%q", tt.Texts())
	}
	if err := tt.Click("Save to Project"); err != nil {
		t.Fatalf("click Save to Project failed: %v", err)
	}
	if len(mb.resolvedRequests) != 3 || mb.resolvedRequests[2].Resolution.EnvScope != protocol.EnvScopeProject {
		t.Fatalf("expected EnvRequest saved to project, got %+v", mb.resolvedRequests)
	}
	if mb.resolvedRequests[2].Resolution.EnvValues["ANTHROPIC_API_KEY"] != "sk-test-123" {
		t.Fatalf("expected default env value preserved, got %+v", mb.resolvedRequests[2].Resolution.EnvValues)
	}

	// 4. MessageQueue: steer first item with "Send now" and cancel second item.
	if !tt.HasText("Queued follow-ups (2)") {
		t.Fatalf("expected MessageQueue with 2 items; texts=%q", tt.Texts())
	}
	if err := tt.Click("Send now"); err != nil {
		t.Fatalf("click Send now failed: %v", err)
	}
	if len(st.QueuedMessages[tid]) != 1 {
		t.Fatalf("expected 1 queued message after Send now, got %d", len(st.QueuedMessages[tid]))
	}
	if err := tt.Click("Cancel queued message"); err != nil {
		t.Fatalf("click Cancel queued message failed: %v", err)
	}
	if len(st.QueuedMessages[tid]) != 0 {
		t.Fatalf("expected 0 queued messages after Cancel, got %d", len(st.QueuedMessages[tid]))
	}

	// 5. Stop running thread via Cmd+. shortcut.
	tt.Key(ui.Cmd, ui.KeyPeriod)
	if len(mb.stoppedThreads) != 1 || mb.stoppedThreads[0].ThreadID != tid {
		t.Fatalf("expected Cmd+. to stop active thread, got %+v", mb.stoppedThreads)
	}

	assertValidRGBA(t, tt.Image())
	tt.SetDark(true)
	tt.Frame()
	assertValidRGBA(t, tt.Image())
}

func TestThreadWorkspaceViewRendersChatInsideTileSurface(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "th-ws-1"
	st.UpsertThread(protocol.Thread{
		ID:     tid,
		Title:  "Workspace integration",
		Status: protocol.ThreadStatusIdle,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Hello tiled workspace"},
	}

	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.ThreadWorkspaceView(c, st, tid, nil)
	}

	tt := ui.NewTester(view, 1280, 800)
	if !tt.HasText("Hello tiled workspace") || !tt.HasText("Overview") {
		t.Fatalf("expected ChatView inside TileSurface alongside Overview; texts=%q", tt.Texts())
	}
	assertValidRGBA(t, tt.Image())
}

func TestComposerMentionsSlashCommandsContextMeterAndEnterNewline(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-comp-1"
	st.UpsertThread(protocol.Thread{
		ID:     tid,
		Title:  "Composer interactions",
		Status: protocol.ThreadStatusIdle,
		ContextUsage: &protocol.ContextUsage{
			UsedTokens:  84000,
			LimitTokens: 200000,
			PercentUsed: 42,
			Segments: []protocol.ContextSegment{
				{Label: "system", Tokens: 4000},
				{Label: "messages", Tokens: 80000},
			},
		},
	})

	view := func(c *ui.Context) {
		theme.ApplyTheme(c, c.Theme().Dark, ui.Color{})
		thread.ChatView(c, st, tid)
	}

	tt := ui.NewTester(view, 920, 800)

	// 1. Focus composer TextArea and trigger @ mention popup.
	if err := tt.Click("Ask Capy to build, review, or debug... (@ mention, / commands)"); err != nil {
		t.Fatalf("focus composer textarea failed: %v", err)
	}
	tt.Type("Inspect @README")
	if !tt.HasText("Mention file or symbol") || !tt.HasText("README.md") {
		t.Fatalf("expected @ mention popup with README.md; texts=%q", tt.Texts())
	}
	if err := tt.Click("Mention README.md"); err != nil {
		t.Fatalf("click mention candidate failed: %v", err)
	}
	tt.Key(0, ui.KeyEnd)

	// Shift+Enter inserts a newline without submitting; Enter submits.
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("second line")
	if len(mb.sentMessages) != 0 {
		t.Fatalf("expected Shift+Enter not to submit, got %d sent messages", len(mb.sentMessages))
	}
	tt.Key(0, ui.KeyEnter)
	if len(mb.sentMessages) != 1 {
		t.Fatalf("expected Enter to submit message, got %d sent messages", len(mb.sentMessages))
	}
	if !strings.Contains(mb.sentMessages[0].Text, "@README.md") || !strings.Contains(mb.sentMessages[0].Text, "\nsecond line") {
		t.Fatalf("unexpected submitted multiline text: %q", mb.sentMessages[0].Text)
	}

	// 2. Trigger / slash command picker and execute /diff.
	if err := tt.Click("Queue a follow-up message... (@ mention, / commands)"); err != nil {
		t.Fatalf("re-focus composer failed: %v", err)
	}
	tt.Type("/di")
	if !tt.HasText("Slash commands") || !tt.HasText("/diff") {
		t.Fatalf("expected slash command picker with /diff; texts=%q", tt.Texts())
	}
	if err := tt.Click("/diff Open diffs"); err != nil {
		t.Fatalf("click /diff command failed: %v", err)
	}
	side := st.LayoutForThread(tid).Root.LastLeaf()
	if side == nil || side.ActiveTab() == nil || side.ActiveTab().Kind != state.PaneDiffs {
		t.Fatalf("expected /diff slash command to open Diffs pane")
	}

	// 3. Open ContextMeter popover and click Compact.
	if err := tt.Click("42%"); err != nil {
		t.Fatalf("click ContextMeter pill failed: %v", err)
	}
	if !tt.HasText("Context Window") || !tt.HasText("Compact") {
		t.Fatalf("expected ContextMeter popover with Compact button; texts=%q", tt.Texts())
	}
	if err := tt.Click("Compact"); err != nil {
		t.Fatalf("click Compact failed: %v", err)
	}
	if !tt.HasText("Context compacted") {
		t.Fatalf("expected compaction marker after Compact; texts=%q", tt.Texts())
	}
}
