package thread_test

import (
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/state/launchtest"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

type mockBackend struct {
	state.BaseBackend
	mu               sync.Mutex
	createdProjects  []protocol.ProjectCreateParams
	createdThreads   []protocol.ThreadCreateParams
	launched         protocol.LaunchStartParams
	updatedThreads   []protocol.ThreadUpdateParams
	sentMessages     []protocol.MessageSendParams
	resolvedRequests []protocol.RequestResolveParams
	stoppedThreads   []protocol.ThreadStopParams
	calledMethods    []string
	searchCalls      []protocol.SearchFilesParams
	branchCalls      []protocol.GitStatusParams
	checkoutCalls    []protocol.GitCheckoutParams
	forkCalls        []protocol.ThreadForkParams
	rollbackCalls    []protocol.ThreadRollbackParams
	moveHostCalls    []protocol.ThreadMoveHostParams
	moveHostResult   protocol.ThreadMoveHostResult

	fullToolOutput    string
	searchFiles       []string
	searchErr         error
	branchesRes       protocol.GitBranchesResult
	branchesFor       map[string]protocol.GitBranchesResult // by HostID+"|"+WorktreePath; falls back to branchesRes
	branchesErr       error
	checkoutErr       error
	checkpoints       []protocol.Checkpoint
	forkedThread      protocol.Thread
	probedProviders   []protocol.ProviderInfo
	worktrees         []protocol.Worktree
	createThreadErr   error
	updateThreadErr   error
	updateThreadFn    func(protocol.ThreadUpdateParams) (protocol.Thread, error)
	listMessagesCalls int
	listMessagesErr   error
	sendMessageErr    error
	retryMessageErr   error
	editMessageErr    error
	switchVersionErr  error
}

func (m *mockBackend) Call(_ context.Context, method string, params any, result any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calledMethods = append(m.calledMethods, method)
	switch method {
	case protocol.MethodLaunchStart, protocol.MethodLaunchRetry:
		if p, ok := params.(protocol.LaunchStartParams); ok {
			m.launched = p
		}
		th, err := m.createThreadLocked(*m.launched.Thread)
		return launchtest.Finish(m.launched, result, th, err)
	case protocol.MethodThreadReadToolOutput:
		if out, ok := result.(*protocol.ThreadReadToolOutputResult); ok {
			out.Content = m.fullToolOutput
			out.EOF = true
		}
	case protocol.MethodSearchFiles:
		if p, ok := params.(protocol.SearchFilesParams); ok {
			m.searchCalls = append(m.searchCalls, p)
			if m.searchErr != nil {
				return m.searchErr
			}
			if out, ok := result.(*protocol.SearchResult); ok {
				q := strings.ToLower(strings.TrimSpace(p.Query))
				for _, f := range m.searchFiles {
					if q == "" || strings.Contains(strings.ToLower(f), q) {
						out.Files = append(out.Files, f)
					}
				}
			}
		}
	case protocol.MethodGitBranches:
		if p, ok := params.(protocol.GitStatusParams); ok {
			m.branchCalls = append(m.branchCalls, p)
		}
		if m.branchesErr != nil {
			return m.branchesErr
		}
		if out, ok := result.(*protocol.GitBranchesResult); ok {
			*out = m.branchesRes
			if p, ok := params.(protocol.GitStatusParams); ok {
				if res, ok := m.branchesFor[p.HostID+"|"+p.WorktreePath]; ok {
					*out = res
				}
			}
		}
	case protocol.MethodGitCheckout:
		if p, ok := params.(protocol.GitCheckoutParams); ok {
			m.checkoutCalls = append(m.checkoutCalls, p)
		}
		return m.checkoutErr
	case protocol.MethodThreadFork:
		if p, ok := params.(protocol.ThreadForkParams); ok {
			m.forkCalls = append(m.forkCalls, p)
		}
		if out, ok := result.(*protocol.Thread); ok {
			if m.forkedThread.ID != "" {
				*out = m.forkedThread
			} else {
				*out = protocol.Thread{
					ID:     "th-forked-1",
					Kind:   protocol.ThreadKindThread,
					Title:  "Forked thread",
					Status: protocol.ThreadStatusIdle,
				}
			}
		}
	case protocol.MethodProviderProbe:
		if out, ok := result.(*protocol.ProviderListResult); ok {
			out.Providers = slices.Clone(m.probedProviders)
		}
	case protocol.MethodGitCheckpoints:
		if out, ok := result.(*protocol.GitCheckpointsResult); ok {
			out.Checkpoints = slices.Clone(m.checkpoints)
		}
	case protocol.MethodThreadRollback:
		if p, ok := params.(protocol.ThreadRollbackParams); ok {
			m.rollbackCalls = append(m.rollbackCalls, p)
		}
		if out, ok := result.(*protocol.ThreadRollbackResult); ok {
			*out = protocol.ThreadRollbackResult{OK: true, Undo: &protocol.RollbackUndo{ID: "undo-1", Files: 1}}
		}
	case protocol.MethodThreadRollbackPreview:
		// The machine takes the latest one if none is named.
		if out, ok := result.(*protocol.ThreadRollbackPreview); ok && len(m.checkpoints) > 0 {
			latest := slices.MaxFunc(m.checkpoints, func(a, b protocol.Checkpoint) int { return a.TurnIndex - b.TurnIndex })
			*out = protocol.ThreadRollbackPreview{CheckpointID: latest.ID, State: "seen", CopyLimit: 1 << 30, Files: []protocol.RollbackFile{{Path: "main.go", Action: protocol.RollbackChanges, Uncommitted: true}}}
		}
	case protocol.MethodWorktreeList:
		if out, ok := result.(*protocol.WorktreeListResult); ok {
			out.Worktrees = slices.Clone(m.worktrees)
		}
	case protocol.MethodThreadMoveHost:
		if p, ok := params.(protocol.ThreadMoveHostParams); ok {
			m.moveHostCalls = append(m.moveHostCalls, p)
		}
		if out, ok := result.(*protocol.ThreadMoveHostResult); ok {
			*out = m.moveHostResult
		}
	case protocol.MethodMessageRetry:
		if m.retryMessageErr != nil {
			return m.retryMessageErr
		}
	case protocol.MethodMessageEdit:
		if m.editMessageErr != nil {
			return m.editMessageErr
		}
	case protocol.MethodMessageSwitchVer:
		if m.switchVersionErr != nil {
			return m.switchVersionErr
		}
	}
	return nil
}

func (m *mockBackend) UpdateThread(_ context.Context, p protocol.ThreadUpdateParams) (protocol.Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updatedThreads = append(m.updatedThreads, p)
	if m.updateThreadErr != nil {
		return protocol.Thread{}, m.updateThreadErr
	}
	if m.updateThreadFn != nil {
		return m.updateThreadFn(p)
	}
	out := protocol.Thread{ID: p.ID}
	if p.ProjectID != nil {
		out.ProjectID = *p.ProjectID
	}
	if p.WorktreeMode != nil {
		out.WorktreeMode = *p.WorktreeMode
	}
	if p.WorktreePath != nil {
		out.WorktreePath = *p.WorktreePath
	}
	if p.BaseBranch != nil {
		out.Branch = *p.BaseBranch
	}
	if p.Branch != nil {
		out.Branch = *p.Branch
	}
	return out, nil
}

type uploadCall struct {
	ThreadID string
	Filename string
	MimeType string
	Data     []byte
}

type mockUploadBackend struct {
	mockBackend
	uploads   []uploadCall
	uploadErr error
	uploadAtt protocol.Attachment
}

func (m *mockUploadBackend) UploadAttachment(_ context.Context, threadID, filename, mimeType string, data []byte) (protocol.Attachment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := append([]byte(nil), data...)
	m.uploads = append(m.uploads, uploadCall{
		ThreadID: threadID,
		Filename: filename,
		MimeType: mimeType,
		Data:     cp,
	})
	if m.uploadErr != nil {
		return protocol.Attachment{}, m.uploadErr
	}
	att := m.uploadAtt
	if att.ID == "" {
		att.ID = fmt.Sprintf("att-uploaded-%d", 41+len(m.uploads))
	}
	if att.Filename == "" {
		att.Filename = filename
	}
	if att.MimeType == "" {
		att.MimeType = mimeType
	}
	if att.Size == 0 {
		att.Size = int64(len(data))
	}
	return att, nil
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

func (m *mockBackend) createThreadLocked(p protocol.ThreadCreateParams) (protocol.Thread, error) {
	m.createdThreads = append(m.createdThreads, p)
	if m.createThreadErr != nil {
		return protocol.Thread{}, m.createThreadErr
	}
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
		WorktreePath: p.WorktreePath,
		Branch:       p.BaseBranch,
		CreatedAt:    time.Now(),
		UpdatedAt:    time.Now(),
	}, nil
}

func (m *mockBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	m.mu.Lock()
	m.listMessagesCalls++
	err := m.listMessagesErr
	m.mu.Unlock()
	if err != nil {
		return protocol.MessageListResult{}, err
	}
	return m.BaseBackend.ListMessages(ctx, p)
}

func (m *mockBackend) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sentMessages = append(m.sentMessages, p)
	if m.sendMessageErr != nil {
		return protocol.MessageSendResult{}, m.sendMessageErr
	}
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

func menuLabels(tt *ui.Tester) []string {
	if m := tt.Menu(); len(m) > 0 {
		return m
	}
	var out []string
	for _, a := range tt.AccessAll() {
		switch a.Role {
		case ui.RoleMenuItem, ui.RoleMenuItemCheckBox, ui.RoleMenuItemRadio:
			out = append(out, a.Name)
		}
	}
	return out
}

func chooseMenuItem(tt *ui.Tester, path ...string) error {
	if len(tt.Menu()) > 0 {
		return tt.ChooseMenuItem(path...)
	}
	for i, label := range path {
		if i < len(path)-1 {
			if err := tt.Hover(label); err != nil {
				return err
			}
			continue
		}
		if err := tt.Click(label); err != nil {
			return err
		}
	}
	return nil
}

func clickMarkdownLink(tt *ui.Tester, label string) error {
	if a, ok := tt.AccessByRole(ui.RoleLink, label); ok {
		tt.ClickAt(ui.Point{X: a.Bounds.X + a.Bounds.W/2, Y: a.Bounds.Y + a.Bounds.H/2})
		return nil
	}
	return fmt.Errorf("ui: no link labeled %q among %q", label, tt.Texts())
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
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", ContextWindow: 200000, Enabled: true, SupportsEffort: true},
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", ContextWindow: 200000, Enabled: true},
			},
		},
		{
			ID:            "codex",
			Name:          "Codex",
			Available:     true,
			Authenticated: true,
			Models: []protocol.ModelInfo{
				{ID: "gpt-5.3-codex", ProviderID: "codex", Name: "GPT-5.3 Codex", ContextWindow: 256000, Enabled: true, SupportsEffort: true},
			},
		},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.HomeView(st)
	}

	tt := ui.NewTester(view, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Even with 0 projects, HomeView stays uncluttered: no standalone welcome card.
	if tt.HasText("Link your first local repository") {
		t.Fatalf("expected standalone HomeWelcome card removed; texts=%q", tt.Texts())
	}
	if !tt.HasText("What should we build?") {
		t.Fatalf("expected Glitched hero greeting 'What should we build?'; texts=%q", tt.Texts())
	}
	if tt.HasText("Start a new thread") {
		t.Fatalf("expected no legacy hero greeting on /new; texts=%q", tt.Texts())
	}
	lightImg := tt.Image()
	assertValidRGBA(t, lightImg)

	// Add a project via the folded "+ Add project…" option inside the Project picker,
	// which opens the unified global Add Project modal and selects the created project via OnCreated.
	if err := tt.Click("Project: No project (Scratch)"); err != nil {
		t.Fatalf("click Project picker failed: %v", err)
	}
	if err := chooseMenuItem(tt, "+ Add project…"); err != nil {
		t.Fatalf("choose + Add project… failed: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open || st.AddProjectModal.HostID != "" || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal open for local host with OnCreated callback, got %+v", st.AddProjectModal)
	}
	createdProj := protocol.Project{ID: "proj-nova", Name: "nova", RootPath: "/Users/dev/nova", DefaultBranch: "main"}
	st.UpsertProject(createdProj)
	onCreated := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	onCreated(createdProj)
	tt.Frame()
	if len(st.Projects) != 1 || st.Projects[0].RootPath != "/Users/dev/nova" {
		t.Fatalf("expected 1 project for /Users/dev/nova, got state=%+v", st.Projects)
	}
	if _, ok := tt.Find("Project: nova"); !ok {
		t.Fatalf("expected created project selected ('Project: nova'); texts=%q", tt.Texts())
	}

	// 2. Open two-pane ModelPicker, switch lab family to OpenAI, and pick GPT-5.3 Codex.
	if err := tt.Click("Claude Opus 4.6"); err != nil {
		t.Fatalf("click model picker failed: %v", err)
	}
	if err := tt.Click("OpenAI"); err != nil {
		t.Fatalf("click OpenAI family failed: %v", err)
	}
	if err := tt.Click("GPT-5.3 Codex"); err != nil {
		t.Fatalf("click Codex model failed: %v", err)
	}
	if !tt.HasText("GPT-5.3 Codex") || !tt.HasText("Effort") {
		t.Fatalf("expected GPT-5.3 Codex selected with model popover staying open; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// 3. Type a prompt directly into the hero composer and submit using Start button.
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus hero composer failed: %v", err)
	}
	tt.Type("Review my uncommitted changes for bugs, edge cases, and test gaps.")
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
		fullToolOutput: "PASS\nok glitched-nova/internal/ui/thread 0.42s\nFULL_JOURNAL_LINE",
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-chat-1"
	now := time.Now()
	exitZero := 0

	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/Users/dev/glitched-nova", DefaultBranch: "main"},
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
		WorktreePath: "/tmp/wt/nova-chat",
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
			Text:      "## Summary\n\n> [!NOTE]\n> Streaming markdown works with GFM alerts, inline math $E=mc^2$, and `internal/ui/thread/timeline.go`.\n\n```go\nfmt.Println(\"hello nova\")\n```\n",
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
			OutputPreview: "=== RUN TestOne...",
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
	out := state.ItemKey{ThreadID: tid, ItemID: "ti-1"}
	st.CommandOutputs[out] = state.CommandOutput{Text: "ok glitched-nova/internal/ui/thread (tail)"}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}

	tt := ui.NewTester(view, 920, 1100)
	t.Cleanup(tt.Close)

	// 1. Verify streaming markdown, tool cluster, diff card, version switcher, footer diffstat.
	if !tt.HasText("Implement version one prompt") || !tt.HasText("1/2") {
		t.Fatalf("expected UserMessage with 1/2 version switcher; texts=%q", tt.Texts())
	}
	// ActivityCluster defaults to collapsed even while a tool is running (no expanded flash).
	if !tt.HasText("Ran a command, edited a file · 1 running") {
		t.Fatalf("expected collapsed running ActivityCluster summary; texts=%q", tt.Texts())
	}
	if tt.HasText("go test ./internal/ui/thread") {
		t.Fatalf("expected running ActivityCluster collapsed by default; texts=%q", tt.Texts())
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

	// 3. Explicitly expand the ActivityCluster, then expand tool output tail and click "Load full output".
	if err := tt.Click("Ran a command, edited a file · 1 running"); err != nil {
		t.Fatalf("click ActivityCluster header failed: %v", err)
	}
	if !tt.HasText("go test ./internal/ui/thread") {
		t.Fatalf("expected ToolRow visible after explicitly expanding ActivityCluster; texts=%q", tt.Texts())
	}
	if err := tt.Click("go test ./internal/ui/thread"); err != nil {
		t.Fatalf("click Output toggle failed: %v", err)
	}
	if !tt.HasText("ok glitched-nova/internal/ui/thread (tail)") {
		t.Fatalf("expected live output tail; texts=%q", tt.Texts())
	}
	if err := tt.Click("Load full output"); err != nil {
		t.Fatalf("click Load full output failed: %v", err)
	}
	if !strings.Contains(st.CommandOutputs[out].Text, "FULL_JOURNAL_LINE") {
		t.Fatalf("expected full tool output loaded, got %q", st.CommandOutputs[out].Text)
	}

	// 4. Click Copy on assistant message and verify clipboard populated.
	msgs := st.ActiveMessages[tid]
	msgs[slices.IndexFunc(msgs, func(m protocol.Message) bool { return m.ID == "m-asst-1" })].Status = "complete"
	st.Touch(state.DomainMessages)
	tt.Frame()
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
	st.Touch(state.DomainMessages)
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
				{Key: "REGION", Required: true},
			},
			CreatedAt: now,
		},
	}

	st.QueuedMessages[tid] = []protocol.QueuedMessage{
		{ID: "qm-1", ThreadID: tid, Text: "Follow-up: add dark mode test", Position: 0, CreatedAt: now},
		{ID: "qm-notif", ThreadID: tid, Text: "[Crew completion notification]\nCrew finished.", Mode: protocol.QueuedMessageModeNotification, Position: 1, CreatedAt: now},
		{ID: "qm-2", ThreadID: tid, Text: "Follow-up: update changelog", Position: 2, CreatedAt: now},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}

	tt := ui.NewTester(view, 980, 900)
	t.Cleanup(tt.Close)

	// 1. ClarifyTakeover should be active first; press hotkey '2' to select PostgreSQL, then click Confirm.
	if !tt.HasText("Choose deployment target") || !tt.HasText("PostgreSQL") {
		t.Fatalf("expected ClarifyTakeover visible; texts=%q", tt.Texts())
	}
	readCard(tt)
	tt.Key(0, ui.Key2)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatalf("click Clarify Confirm failed: %v", err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "req-clarify-1" {
		t.Fatalf("expected Clarify request resolved, got %+v", mb.resolvedRequests)
	}
	if mb.resolvedRequests[0].Resolution.Decision != "confirm" {
		t.Fatalf("expected Clarify decision 'confirm', got %+v", mb.resolvedRequests[0].Resolution)
	}
	gotAns := mb.resolvedRequests[0].Resolution.Answers["q1"]
	if len(gotAns) != 1 || gotAns[0] != "postgres" {
		t.Fatalf("expected hotkey '2' to answer 'postgres', got %+v", gotAns)
	}

	// 2. PermissionRequestTakeover should now be active; press Cmd+Enter to Allow.
	if !tt.HasText("Allow shell command") || !tt.HasText("$ git push origin feat/chat-ui") {
		t.Fatalf("expected PermissionRequestTakeover visible next; texts=%q", tt.Texts())
	}
	readCard(tt)
	tt.Key(ui.Cmd, ui.KeyEnter)
	if len(mb.resolvedRequests) != 2 || mb.resolvedRequests[1].ID != "req-perm-1" || mb.resolvedRequests[1].Resolution.Decision != "allow" {
		t.Fatalf("expected Cmd+Enter to resolve permission request with allow, got %+v", mb.resolvedRequests)
	}

	// 3. EnvironmentRequestTakeover should now be active; click Save to Project.
	if !tt.HasText("Missing API credentials") || !tt.HasText("ANTHROPIC_API_KEY *") {
		t.Fatalf("expected EnvironmentRequestTakeover visible next; texts=%q", tt.Texts())
	}
	readCard(tt)
	if err := tt.Click("Enter REGION"); err != nil {
		t.Fatal(err)
	}
	tt.Compose("東京", 2)
	if err := tt.Click("Save to Project"); err != nil {
		t.Fatalf("click Save to Project failed: %v", err)
	}
	if len(mb.resolvedRequests) != 3 || mb.resolvedRequests[2].Resolution.EnvScope != protocol.EnvScopeProject {
		t.Fatalf("expected EnvRequest saved to project, got %+v", mb.resolvedRequests)
	}
	if mb.resolvedRequests[2].Resolution.EnvValues["REGION"] != "東京" {
		t.Fatal("composed value missing")
	}
	if mb.resolvedRequests[2].Resolution.EnvValues["ANTHROPIC_API_KEY"] != "sk-test-123" {
		t.Fatalf("expected default env value preserved, got %+v", mb.resolvedRequests[2].Resolution.EnvValues)
	}

	// 4. MessageQueue: hides internal notifications, steers first user item with "Send now", and cancels second user item.
	if !tt.HasText("Queued follow-ups (2)") {
		t.Fatalf("expected MessageQueue with 2 user items; texts=%q", tt.Texts())
	}
	if tt.HasText("[Crew completion notification]") {
		t.Fatalf("did not expect internal notification shown in Queued follow-ups; texts=%q", tt.Texts())
	}
	if err := tt.Click("Send now"); err != nil {
		t.Fatalf("click Send now failed: %v", err)
	}
	if len(st.QueuedMessages[tid]) != 2 {
		t.Fatalf("expected 2 remaining queued records (1 user + 1 notification) after Send now, got %d", len(st.QueuedMessages[tid]))
	}
	if !tt.HasText("Queued follow-ups (1)") {
		t.Fatalf("expected MessageQueue with 1 remaining user item; texts=%q", tt.Texts())
	}
	if err := tt.Click("Cancel queued message"); err != nil {
		t.Fatalf("click Cancel queued message failed: %v", err)
	}
	if len(st.QueuedMessages[tid]) != 1 || st.QueuedMessages[tid][0].Mode != protocol.QueuedMessageModeNotification {
		t.Fatalf("expected only internal notification left after Cancel, got %+v", st.QueuedMessages[tid])
	}
	if tt.HasText("Queued follow-ups") {
		t.Fatalf("expected Queued follow-ups hidden when only internal notification remains; texts=%q", tt.Texts())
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

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ThreadWorkspaceView(st, tid, nil)
	}

	tt := ui.NewTester(view, 1280, 800)
	t.Cleanup(tt.Close)
	if !tt.HasText("Hello tiled workspace") || !tt.HasText("Overview") {
		t.Fatalf("expected ChatView inside TileSurface alongside Overview; texts=%q", tt.Texts())
	}
	assertValidRGBA(t, tt.Image())
}

func TestComposerMentionsSlashCommandsContextMeterAndEnterNewline(t *testing.T) {
	mb := &mockBackend{
		searchFiles: []string{"README.md", "docs/readme-guide.md", "internal/ui/thread/composer.go"},
		branchesRes: protocol.GitBranchesResult{
			Current:  "feat/real-branches",
			Branches: []string{"feat/real-branches", "release/v0.10"},
		},
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-comp-1"
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		Title:        "Composer interactions",
		Status:       protocol.ThreadStatusIdle,
		WorktreePath: "/tmp/wt/nova-comp",
		Branch:       "feat/real-branches",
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

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}

	tt := ui.NewTester(view, 920, 800)
	t.Cleanup(tt.Close)

	// 1. Focus composer TextArea and trigger @ mention popup (backed by search.files RPC).
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer textarea failed: %v", err)
	}
	tt.Type("Inspect @README")
	if len(mb.searchCalls) == 0 {
		t.Fatal("expected search.files RPC call for @ mention")
	}
	lastSearch := mb.searchCalls[len(mb.searchCalls)-1]
	if lastSearch.RootPath != "/tmp/wt/nova-comp" || lastSearch.Query != "README" || lastSearch.Limit != 12 {
		t.Fatalf("unexpected search.files params: %+v", lastSearch)
	}
	if !tt.HasText("Mention file or symbol") || !tt.HasText("README.md") || !tt.HasText("docs/readme-guide.md") {
		t.Fatalf("expected @ mention popup with search.files results; texts=%q", tt.Texts())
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
	if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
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
	if !tt.HasText("Context") || !tt.HasText("Compact") {
		t.Fatalf("expected ContextMeter popover with Compact button; texts=%q", tt.Texts())
	}
	if err := tt.Click("Compact"); err != nil {
		t.Fatalf("click Compact failed: %v", err)
	}
	// The hub's own note comes with the messages; nothing here makes one up.
	if !slices.Contains(mb.calledMethods, protocol.MethodThreadCompact) {
		t.Fatalf("Compact called %v; texts=%q", mb.calledMethods, tt.Texts())
	}
	for _, m := range st.ActiveMessages[tid] {
		if strings.HasPrefix(m.ID, "msg-compact-") {
			t.Fatalf("the app says itself that it was compacted: %+v", m)
		}
	}

}

func TestMentionFallbackOnlyTouchedPathsWhenOffline(t *testing.T) {
	mb := &mockBackend{
		searchErr: state.ErrBackendUnavailable,
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-offline-mention"
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		Title:        "Offline mentions",
		Status:       protocol.ThreadStatusIdle,
		WorktreePath: "/tmp/wt/offline",
	})
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:           "ti-touch-1",
			ThreadID:     tid,
			Kind:         protocol.TurnItemFileEdit,
			TouchedPaths: []string{"pkg/custom/touched.go"},
		},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}

	tt := ui.NewTester(view, 920, 800)
	t.Cleanup(tt.Close)
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer failed: %v", err)
	}
	tt.Type("@")
	if !tt.HasText("pkg/custom/touched.go") {
		t.Fatalf("expected TouchedPaths fallback when backend unavailable; texts=%q", tt.Texts())
	}
	if tt.HasText("cmd/nova/main.go") || tt.HasText("go.mod") {
		t.Fatalf("expected hardcoded fallback paths removed; texts=%q", tt.Texts())
	}
}

func TestRealGitBranchesInHomeAndComposerFooter(t *testing.T) {
	mb := &mockBackend{
		branchesRes: protocol.GitBranchesResult{
			Current:  "feat/parity-wave-1",
			Branches: []string{"feat/parity-wave-1", "release/v0.10", "hotfix/auth"},
		},
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/workspace/glitched-nova"},
	}

	// 1. HomeView branch picker fetches real branches via git.branches RPC.
	homeView := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.HomeView(st)
	}
	ttHome := ui.NewTester(homeView, 1100, 760)
	t.Cleanup(ttHome.Close)
	if len(mb.branchCalls) == 0 || mb.branchCalls[0].WorktreePath != "/workspace/glitched-nova" {
		t.Fatalf("expected HomeView git.branches RPC call for project root, got %+v", mb.branchCalls)
	}
	if !ttHome.HasText("feat/parity-wave-1") {
		t.Fatalf("expected current branch from git.branches in HomeView; texts=%q", ttHome.Texts())
	}
	if err := ttHome.Click("Base branch: feat/parity-wave-1"); err != nil {
		t.Fatalf("click HomeView branch select failed: %v", err)
	}
	if err := chooseMenuItem(ttHome, "release/v0.10"); err != nil {
		t.Fatalf("choose fetched branch release/v0.10 failed: %v", err)
	}
	if !ttHome.HasText("release/v0.10") {
		t.Fatalf("expected HomeView branch updated to release/v0.10; texts=%q", ttHome.Texts())
	}

	// 2. ChatView ComposerFooter fetches real branches and checks out via git.checkout.
	tid := "th-br-1"
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		ProjectID:    "proj-1",
		Title:        "Branch switch test",
		Status:       protocol.ThreadStatusIdle,
		WorktreePath: "/tmp/wt/branch-test",
		Branch:       "feat/parity-wave-1",
	})
	chatView := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}
	ttChat := ui.NewTester(chatView, 920, 760)
	t.Cleanup(ttChat.Close)
	foundWTCall := false
	for _, bc := range mb.branchCalls {
		if bc.WorktreePath == "/tmp/wt/branch-test" {
			foundWTCall = true
		}
	}
	if !foundWTCall {
		t.Fatalf("expected ComposerFooter git.branches RPC call for worktree, got %+v", mb.branchCalls)
	}
	if err := ttChat.Click("Branch feat/parity-wave-1"); err != nil {
		t.Fatalf("click footer branch picker failed: %v", err)
	}
	if err := chooseMenuItem(ttChat, "hotfix/auth"); err != nil {
		t.Fatalf("choose hotfix/auth failed: %v", err)
	}
	if len(mb.checkoutCalls) != 1 || mb.checkoutCalls[0].Branch != "hotfix/auth" || mb.checkoutCalls[0].WorktreePath != "/tmp/wt/branch-test" {
		t.Fatalf("expected git.checkout RPC with hotfix/auth, got %+v", mb.checkoutCalls)
	}

	// 3. A branch git refuses goes back to the one the thread is on, with
	// git's reason (24).
	mb.checkoutErr = errors.New("local changes would be overwritten")
	if err := ttChat.Click("Branch hotfix/auth"); err != nil {
		t.Fatalf("open the branch menu again: %v", err)
	}
	if err := chooseMenuItem(ttChat, "release/v0.10"); err != nil {
		t.Fatalf("choose release/v0.10: %v", err)
	}
	ttChat.Frame()
	if th, _ := st.FindThread(tid); th.Branch != "hotfix/auth" {
		t.Fatalf("the thread shows %q, which git refused", th.Branch)
	}
	if len(st.Toasts) == 0 || !strings.Contains(st.Toasts[len(st.Toasts)-1].Body, "would be overwritten") {
		t.Fatalf("nothing says why: %+v", st.Toasts)
	}
}

func TestAttachmentUploaderRealBytesAndErrorHandling(t *testing.T) {
	tmpDir := t.TempDir()
	samplePath := filepath.Join(tmpDir, "spec.txt")
	sampleContent := []byte("real attachment payload bytes")
	if err := os.WriteFile(samplePath, sampleContent, 0o644); err != nil {
		t.Fatalf("write temp attachment: %v", err)
	}

	ub := &mockUploadBackend{
		uploadAtt: protocol.Attachment{
			ID:       "att-daemon-777",
			Filename: "spec.txt",
			MimeType: "text/plain",
			Size:     int64(len(sampleContent)),
		},
	}
	st := state.NewAppState(ub)
	st.Sound.SetMuted(true)
	tid := "th-att-1"
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		Title:        "Attachment upload test",
		Status:       protocol.ThreadStatusIdle,
		WorktreePath: tmpDir,
	})

	prevPicker := thread.OnPickAttachmentFiles
	defer func() { thread.OnPickAttachmentFiles = prevPicker }()
	thread.OnPickAttachmentFiles = func(cb func(paths []string)) {
		cb([]string{samplePath})
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}

	tt := ui.NewTester(view, 920, 760)
	t.Cleanup(tt.Close)

	// Paperclip opens the native picker.
	if err := tt.Click("Attach files"); err != nil {
		t.Fatalf("click paperclip attach button failed: %v", err)
	}

	if len(ub.uploads) != 1 {
		t.Fatalf("expected 1 UploadAttachment call, got %d", len(ub.uploads))
	}
	up := ub.uploads[0]
	if up.ThreadID != tid || up.Filename != "spec.txt" || !strings.HasPrefix(up.MimeType, "text/plain") || string(up.Data) != string(sampleContent) {
		t.Fatalf("unexpected upload call: %+v", up)
	}
	if !tt.HasText("spec.txt") {
		t.Fatalf("expected attached chip spec.txt; texts=%q", tt.Texts())
	}

	// Send message and verify real uploaded ID is sent in MessageSendParams.AttachmentIDs.
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send failed: %v", err)
	}
	if len(ub.sentMessages) != 1 {
		t.Fatalf("expected 1 sent message, got %d", len(ub.sentMessages))
	}
	if !slices.Equal(ub.sentMessages[0].AttachmentIDs, []string{"att-daemon-777"}) {
		t.Fatalf("expected real uploaded attachment ID [att-daemon-777], got %+v", ub.sentMessages[0].AttachmentIDs)
	}

	// Verify upload error shows toast and never invents fake att-N IDs.
	ub.uploadErr = errors.New("disk full")
	if err := tt.Click("Attach files"); err != nil {
		t.Fatalf("re-open paperclip picker failed: %v", err)
	}
	hasErrToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastError && strings.Contains(toast.Body, "disk full") {
			hasErrToast = true
		}
	}
	if !hasErrToast {
		t.Fatalf("expected error toast on upload failure, got %+v", st.Toasts)
	}
	if tt.HasText("Remove spec.txt") {
		t.Fatalf("failed upload should not stage attachment chip; texts=%q", tt.Texts())
	}
}

func TestHomeViewConsumesRouteNewQueryAndComposeDraft(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/tmp/nova"},
	}

	// 1. Simulate Issues "Start Thread" navigating with RouteNew{Query: ...}.
	st.Navigate(state.Route{Kind: state.RouteThreads})
	st.Navigate(state.Route{Kind: state.RouteNew, Query: "CAP-42: Fix CSV sorting"})

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.HomeView(st)
	}
	tt := ui.NewTester(view, 1100, 760)
	t.Cleanup(tt.Close)
	if st.ActiveRoute().Query != "" {
		t.Fatalf("expected RouteNew.Query cleared after hydration, got %q", st.ActiveRoute().Query)
	}
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start with hydrated RouteNew.Query failed: %v", err)
	}
	if len(mb.createdThreads) != 1 || mb.createdThreads[0].InitialPrompt != "CAP-42: Fix CSV sorting" {
		t.Fatalf("expected created thread with hydrated query prompt, got %+v", mb.createdThreads)
	}

	// 2. Simulate Cmd+K quick-compose setting CommandPalette.ComposeDraft.
	st.CommandPalette.ComposeDraft = "Audit daemon reconnect backoff"
	st.Navigate(state.Route{Kind: state.RouteNew, Query: "Audit daemon reconnect backoff"})
	tt.Frame()
	if st.CommandPalette.ComposeDraft != "" {
		t.Fatalf("expected CommandPalette.ComposeDraft cleared after hydration, got %q", st.CommandPalette.ComposeDraft)
	}
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start with hydrated ComposeDraft failed: %v", err)
	}
	if len(mb.createdThreads) != 2 || mb.createdThreads[1].InitialPrompt != "Audit daemon reconnect backoff" {
		t.Fatalf("expected second thread with hydrated ComposeDraft, got %+v", mb.createdThreads)
	}
}

// A new thread from an issue is for the issue's project if the hub has that,
// whether the New thread page is open already or not.
func TestHomeViewTakesTheProjectOfItsRoute(t *testing.T) {
	for _, tc := range []struct{ project, wantHost, wantProject string }{
		{"near", "", "near"}, {"far", "box", "far"}, {"gone", "", "first"}, {"nowhere", "", "first"}, {"", "", "first"},
	} {
		for _, open := range []bool{false, true} {
			mb := &mockBackend{}
			st := state.NewAppState(mb)
			st.Sound.SetMuted(true)
			st.Hosts = append(st.Hosts, protocol.Host{ID: "box", Name: "workshop", Kind: protocol.HostKindMachine, Enabled: true, Status: protocol.HostStatusOnline})
			st.Projects = []protocol.Project{{ID: "first", Name: "First", RootPath: "/first"}, {ID: "near", Name: "Near", RootPath: "/near"}, {ID: "far", Name: "Far", HostID: "box", RootPath: "/far"}, {ID: "nowhere", Name: "Nowhere", HostID: "box"}}
			start := func() { st.Navigate(state.Route{Kind: state.RouteNew, Query: "CAP-42", Project: tc.project}) }
			if !open {
				start()
			}
			tt := ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				thread.HomeView(st)
			}, 1100, 760)
			t.Cleanup(tt.Close)
			if open {
				start()
				tt.Frame()
			}
			if r := st.ActiveRoute(); r.Query != "" || r.Project != "" {
				t.Errorf("the route keeps %+v", r)
			}
			if err := tt.Click("Start"); err != nil {
				t.Fatalf("%q, open %v: %v; texts %q", tc.project, open, err, tt.Texts())
			}
			if len(mb.createdThreads) != 1 || mb.createdThreads[0].ProjectID != tc.wantProject || mb.createdThreads[0].HostID != tc.wantHost {
				t.Errorf("%q, open %v: created %+v, want %q on %q", tc.project, open, mb.createdThreads, tc.wantProject, tc.wantHost)
			}
		}
	}
}

func TestSlashPlanSkillForkAndRollbackActions(t *testing.T) {
	mb := &mockBackend{
		forkedThread: protocol.Thread{
			ID:     "th-fork-99",
			Kind:   protocol.ThreadKindThread,
			Title:  "Forked exploration",
			Status: protocol.ThreadStatusIdle,
		},
		checkpoints: []protocol.Checkpoint{
			{ID: "cp-1", ThreadID: "th-act-1", TurnIndex: 1},
			{ID: "cp-2", ThreadID: "th-act-1", TurnIndex: 2},
		},
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-act-1"
	st.UpsertThread(protocol.Thread{
		ID:             tid,
		Title:          "Slash & fork actions",
		Status:         protocol.ThreadStatusIdle,
		PermissionMode: protocol.PermissionSupervised,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m-u-1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Initial request"},
	}
	st.Skills = []protocol.Skill{
		{
			ID:          "sk-1",
			Name:        "audit-sql",
			Description: "Audit SQL migrations",
			Content:     "Inspect all SQLite migrations for locks and regressions.",
			Enabled:     true,
		},
		{
			ID:          "sk-2",
			Name:        "disabled-skill",
			Description: "Should not appear",
			Content:     "Hidden",
			Enabled:     false,
		},
	}
	st.OpenOrFocusThread(tid)

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 960, 820)
	t.Cleanup(tt.Close)

	// 1. Dynamic skill slash command discovery & execution.
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer failed: %v", err)
	}
	tt.Type("/au")
	if !tt.HasText("/audit-sql") || tt.HasText("/disabled-skill") {
		t.Fatalf("expected enabled skill /audit-sql in slash popup; texts=%q", tt.Texts())
	}
	if err := tt.Click("/audit-sql audit-sql"); err != nil {
		t.Fatalf("click skill slash item failed: %v", err)
	}
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("send inserted skill instructions failed: %v", err)
	}
	if len(mb.sentMessages) != 1 || !strings.Contains(mb.sentMessages[0].Text, "Inspect all SQLite migrations") {
		t.Fatalf("expected skill instructions submitted, got %+v", mb.sentMessages)
	}

	// 2. /plan toggles PermissionPlan and persists via UpdateThread.
	if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
		t.Fatalf("re-focus composer failed: %v", err)
	}
	tt.Type("/plan")
	tt.Key(0, ui.KeyEnter)
	if len(mb.updatedThreads) != 1 || mb.updatedThreads[0].PermissionMode == nil || *mb.updatedThreads[0].PermissionMode != protocol.PermissionPlan {
		t.Fatalf("expected /plan to persist PermissionPlan via UpdateThread, got %+v", mb.updatedThreads)
	}
	if !tt.HasText("Plan mode") {
		t.Fatalf("expected Plan mode badge after /plan; texts=%q", tt.Texts())
	}
	// Toggle /plan off again.
	tt.Type("/plan")
	tt.Key(0, ui.KeyEnter)
	if len(mb.updatedThreads) != 2 || mb.updatedThreads[1].PermissionMode == nil || *mb.updatedThreads[1].PermissionMode != protocol.PermissionSupervised {
		t.Fatalf("expected second /plan to toggle back to PermissionSupervised, got %+v", mb.updatedThreads)
	}

	// 3. Rollback button asks first, then calls thread.rollback with latest checkpoint cp-2, and offers its undo.
	if err := tt.Click("Rollback"); err != nil {
		t.Fatalf("click Rollback button failed: %v", err)
	}
	if len(mb.rollbackCalls) != 0 || st.Modal == nil || !strings.Contains(st.Modal.Body, "main.go: changes, has uncommitted edits") {
		t.Fatalf("Rollback doesn't ask first: %+v, %+v", mb.rollbackCalls, st.Modal)
	}
	if tt.HasText("Undo rollback") {
		t.Fatal("there is no rollback to undo yet")
	}
	yes := st.Modal.OnConfirm
	st.Modal = nil
	yes()
	tt.Frame()
	if len(mb.rollbackCalls) != 1 || mb.rollbackCalls[0].ThreadID != tid || mb.rollbackCalls[0].CheckpointID != "cp-2" || mb.rollbackCalls[0].State != "seen" {
		t.Fatalf("expected thread.rollback for latest checkpoint cp-2, got %+v", mb.rollbackCalls)
	}
	if !tt.HasText("Undo rollback") {
		t.Fatalf("the undo isn't offered; texts=%q", tt.Texts())
	}
	if err := tt.Click("Undo rollback"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !slices.Contains(mb.calledMethods, protocol.MethodThreadRollbackUndo) || tt.HasText("Undo rollback") {
		t.Fatalf("after the undo, calls=%q texts=%q", mb.calledMethods, tt.Texts())
	}

	// 4. /fork command calls thread.fork and navigates to the forked thread.
	if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
		t.Fatalf("re-focus composer before /fork failed: %v", err)
	}
	tt.Type("/fork")
	tt.Key(0, ui.KeyEnter)
	if len(mb.forkCalls) != 1 || mb.forkCalls[0].ThreadID != tid {
		t.Fatalf("expected thread.fork call from /fork, got %+v", mb.forkCalls)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != "th-fork-99" {
		t.Fatalf("expected navigation to forked thread th-fork-99, got %+v", st.ActiveRoute())
	}

	// 5. Per-message "Fork here" passes FromMessageID.
	// The message sent above went to the top of the view, and this one over it.
	tt.Scroll(ui.Point{X: 480, Y: 300}, 0, -400)
	tt.Advance(time.Second)
	if err := tt.Click("Fork from m-u-1"); err != nil {
		t.Fatalf("click per-message Fork here failed: %v", err)
	}
	if len(mb.forkCalls) != 2 || mb.forkCalls[1].FromMessageID != "m-u-1" {
		t.Fatalf("expected thread.fork with FromMessageID=m-u-1, got %+v", mb.forkCalls)
	}
}

func TestHomeViewHydratedModelsAutoSelectAndNoGenericCLIDefault(t *testing.T) {
	mb := &mockBackend{
		probedProviders: []protocol.ProviderInfo{
			{
				ID:            "claude",
				Name:          "Claude Code",
				Available:     true,
				Authenticated: true,
				DefaultModel:  "claude-fable-5-2",
				Models: []protocol.ModelInfo{
					{ID: "claude-fable-5-2", ProviderID: "claude", Name: "Fable 5.2", Enabled: true, SupportsEffort: true, Tags: []string{"default"}},
					{ID: "claude-opus-5-5", ProviderID: "claude", Name: "Opus 5.5", Enabled: true, SupportsEffort: true},
				},
			},
			{
				ID:            "codex",
				Name:          "Codex",
				Available:     true,
				Authenticated: true,
				DefaultModel:  "gpt-6.2-sol",
				Models: []protocol.ModelInfo{
					{ID: "gpt-6.2-sol", ProviderID: "codex", Name: "GPT-6.2-Sol", Enabled: true, SupportsEffort: true, Tags: []string{"default"}},
				},
			},
		},
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	// Simulate an upgraded user DB that still had a stale legacy default model ID.
	st.Preferences.DefaultModelID = "claude-opus-4-6"

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.HomeView(st)
	}
	tt := ui.NewTester(view, 1280, 840)
	t.Cleanup(tt.Close)

	// Before models load, never display generic "CLI Default" or fabricated hardcoded models.
	if tt.HasText("CLI Default") || tt.HasText("Claude Opus 4.6") || tt.HasText("GPT-5.3 Codex") {
		t.Fatalf("unexpected generic CLI Default or hardcoded model before hydration; texts=%q", tt.Texts())
	}

	// Open two-pane model popover and refresh live models.
	if err := tt.Click("Model: claude-opus-4-6"); err != nil {
		t.Fatalf("click model picker failed: %v", err)
	}
	if err := tt.Click("Refresh models"); err != nil {
		t.Fatalf("click Refresh models failed: %v", err)
	}
	if len(st.Models) != 3 || st.Models[0].ID != "claude-fable-5-2" || st.Models[2].ID != "gpt-6.2-sol" {
		t.Fatalf("expected refreshed live models in AppState, got %+v", st.Models)
	}

	// Close popover and let HomeView auto-select the real default model
	// (replacing stale legacy preferences) and display "Fable 5.2".
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if !tt.HasText("Fable 5.2") {
		t.Fatalf("expected auto-selected live default model Fable 5.2 after hydration; texts=%q", tt.Texts())
	}

	// Open two-pane ModelPicker again: verify generic "CLI Default" is absent and switching to OpenAI sets both provider & model.
	if err := tt.Click("Fable 5.2"); err != nil {
		t.Fatalf("click Fable 5.2 model picker failed: %v", err)
	}
	if tt.HasText("CLI Default") {
		t.Fatalf("generic CLI Default must not appear in multi-provider ModelPicker; texts=%q", tt.Texts())
	}
	if !tt.HasText("Default") {
		t.Fatalf("expected default model Fable 5.2 to show 'Default' subtitle; texts=%q", tt.Texts())
	}
	if tt.HasText("claude-fable-5-2") || tt.HasText("claude-opus-5-5") {
		t.Fatalf("expected raw model codename slugs hidden from model rows; texts=%q", tt.Texts())
	}
	if err := tt.Click("OpenAI"); err != nil {
		t.Fatalf("click OpenAI family failed: %v", err)
	}
	if err := tt.Click("GPT-6.2-Sol"); err != nil {
		t.Fatalf("click GPT-6.2-Sol failed: %v", err)
	}
	if !tt.HasText("GPT-6.2-Sol") || !tt.HasText("Effort") {
		t.Fatalf("expected GPT-6.2-Sol selected with model popover staying open; texts=%q", tt.Texts())
	}
	if tt.HasText("gpt-6.2-sol") {
		t.Fatalf("expected raw codename gpt-6.2-sol hidden from model rows; texts=%q", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus hero composer failed: %v", err)
	}
	tt.Type("Audit the diff")
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start failed: %v", err)
	}
	if len(mb.createdThreads) != 1 || mb.createdThreads[0].ProviderID != "codex" || mb.createdThreads[0].ModelID != "gpt-6.2-sol" {
		t.Fatalf("expected created thread with codex/gpt-6.2-sol, got %+v", mb.createdThreads)
	}
}

func TestHomeViewProviderScopedFallbackWhenAuthenticatedZeroModels(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			Models:        nil,
		},
	})

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.HomeView(st)
	}
	tt := ui.NewTester(view, 1280, 840)
	t.Cleanup(tt.Close)

	if !tt.HasText("Anthropic Default") {
		t.Fatalf("expected lab-scoped fallback 'Anthropic Default'; texts=%q", tt.Texts())
	}
	if tt.HasText("CLI Default") || tt.HasText("Claude Code Default") {
		t.Fatalf("generic CLI Default or legacy Claude Code Default must not appear; texts=%q", tt.Texts())
	}
}

func TestHomeViewScratchHidesRunOnBranchExistingWorktreesAndCreateError(t *testing.T) {
	origHook := thread.OnAddProjectFolder
	t.Cleanup(func() { thread.OnAddProjectFolder = origHook })

	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "claude-sonnet-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true, SupportsEffort: true},
			},
		},
	})

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.HomeView(st)
	}
	tt := ui.NewTester(view, 1280, 840)
	t.Cleanup(tt.Close)

	// 1. Scratch mode (ProjectID == "") hides RunOn and Branch pickers and shows Scratch label.
	if tt.HasText("New Worktree") || tt.HasText("Current Checkout") {
		t.Fatalf("expected RunOn picker hidden in Scratch mode; texts=%q", tt.Texts())
	}
	if _, ok := tt.Find("Base branch: main"); ok {
		t.Fatalf("expected Branch picker hidden in Scratch mode")
	}
	if !tt.HasText("Scratch workspace") {
		t.Fatalf("expected Scratch workspace label when ProjectID is empty; texts=%q", tt.Texts())
	}

	// 2. "+ Add project…" inside ProjectSelect opens the unified Add Project modal
	// and its OnCreated callback selects the new project in HomeView.
	if err := tt.Click("Project: No project (Scratch)"); err != nil {
		t.Fatalf("click ProjectSelect failed: %v", err)
	}
	if err := chooseMenuItem(tt, "+ Add project…"); err != nil {
		t.Fatalf("choose + Add project… failed: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open || st.AddProjectModal.HostID != "" || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal opened for local host, got %+v", st.AddProjectModal)
	}
	demoProj := protocol.Project{ID: "proj-created", Name: "demo-repo", RootPath: "/tmp/demo-repo", DefaultBranch: "main"}
	st.UpsertProject(demoProj)
	cb := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	cb(demoProj)
	tt.Frame()
	if len(st.Projects) != 1 || st.Projects[0].ID != "proj-created" {
		t.Fatalf("expected project upserted into st.Projects, got %+v", st.Projects)
	}
	if !tt.HasText("New Worktree") || !tt.HasText("from main") {
		t.Fatalf("expected RunOn and Branch pickers revealed after selecting project; texts=%q", tt.Texts())
	}

	// 3. The one Worktree menu lists existing worktrees: empty state first,
	// then st.WorktreesForProject picked in one click.
	if err := tt.Click("Run on: New Worktree"); err != nil {
		t.Fatalf("click RunOnSelect failed: %v", err)
	}
	if !slices.Contains(menuLabels(tt), "No existing worktrees yet") {
		t.Fatalf("expected empty existing-worktree item; menu=%q", menuLabels(tt))
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	st.Worktrees = []protocol.Worktree{
		{
			ID:        "wt-1",
			ProjectID: "proj-created",
			Name:      "payments-wt",
			Path:      "/tmp/nova/worktrees/payments-wt",
			Branch:    "feat/payments",
			Dirty:     true,
		},
		{
			ID:        "wt-2",
			ProjectID: "proj-created",
			Name:      "login-wt",
			Path:      "/tmp/nova/worktrees/login-wt",
			Branch:    "fix/login",
		},
	}
	st.Touch(state.DomainData)
	tt.Frame()
	if err := tt.Click("Run on: New Worktree"); err != nil {
		t.Fatalf("re-open RunOnSelect failed: %v", err)
	}
	if err := chooseMenuItem(tt, "payments-wt (feat/payments) · dirty"); err != nil {
		t.Fatalf("choose dirty worktree item failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText("dirty") || !tt.HasText("feat/payments") {
		t.Fatalf("expected dirty badge and branch from selected worktree; texts=%q", tt.Texts())
	}

	// 4. Switching back to Scratch hides RunOn/Branch and stays hidden on subsequent frames.
	if err := tt.Click("Project: demo-repo"); err != nil {
		t.Fatalf("click ProjectSelect to return to Scratch failed: %v", err)
	}
	if err := chooseMenuItem(tt, "No project (Scratch)"); err != nil {
		t.Fatalf("choose No project (Scratch) failed: %v", err)
	}
	tt.Frame()
	if tt.HasText("payments-wt") || tt.HasText("New Worktree") || tt.HasText("feat/payments") {
		t.Fatalf("expected RunOn/Branch/worktree controls hidden in Scratch mode; texts=%q", tt.Texts())
	}

	// 5. CreateThread error immediately opens the pending chat with a failed Setup Progress Card,
	// pushes ToastError, and lets the user Retry the exact same prompt directly into the real thread.
	if err := tt.Click("Project: No project (Scratch)"); err != nil {
		t.Fatalf("re-open ProjectSelect failed: %v", err)
	}
	if err := chooseMenuItem(tt, "demo-repo"); err != nil {
		t.Fatalf("re-select demo-repo failed: %v", err)
	}
	mb.createThreadErr = errors.New("not a git repository")
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer failed: %v", err)
	}
	tt.Type("Review my uncommitted changes for bugs.")
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start failed: %v", err)
	}
	routeAfterErr := st.ActiveRoute()
	if routeAfterErr.Kind != state.RouteThread || !state.IsPendingLaunchID(routeAfterErr.ID) {
		t.Fatalf("expected immediate navigation to pending launch route on Start, got %+v", routeAfterErr)
	}
	pendingID := routeAfterErr.ID
	pl := st.PendingLaunch(pendingID)
	if pl == nil || !pl.Failed || !strings.Contains(pl.Error, "not a git repository") {
		t.Fatalf("expected failed PendingLaunch recording error, got %+v", pl)
	}
	if pl.RetryFn == nil {
		t.Fatal("expected PendingLaunch.RetryFn to be populated")
	}
	foundErrToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastError && strings.Contains(toast.Body, "not a git repository") {
			foundErrToast = true
			break
		}
	}
	if !foundErrToast {
		t.Fatalf("expected ToastError containing daemon error, got toasts=%+v", st.Toasts)
	}
	// Invoking Retry from the pending launch submits the exact same prompt and swaps seamlessly to the real thread.
	mb.createThreadErr = nil
	pl.RetryFn()
	if len(mb.createdThreads) != 2 || !strings.Contains(mb.createdThreads[1].InitialPrompt, "Review my uncommitted changes") {
		t.Fatalf("expected user prompt preserved across pending launch retry, got createdThreads=%+v", mb.createdThreads)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != "th-new-1" {
		t.Fatalf("expected seamless swap to real thread after retry succeeded, got %+v", st.ActiveRoute())
	}
	if st.PendingLaunch(pendingID) != nil {
		t.Fatal("expected pending launch cleared after retry succeeded")
	}
}

func TestComposerFooterProjectWorktreeMenuAndUpdateThread(t *testing.T) {
	origHook := thread.OnAddProjectFolder
	t.Cleanup(func() { thread.OnAddProjectFolder = origHook })

	mb := &mockBackend{
		worktrees: []protocol.Worktree{
			{
				ID:        "wt-payments",
				ProjectID: "proj-1",
				Name:      "payments-wt",
				Path:      "/tmp/nova/worktrees/payments-wt",
				Branch:    "feat/payments",
				Dirty:     true,
			},
		},
	}
	mb.updateThreadFn = func(p protocol.ThreadUpdateParams) (protocol.Thread, error) {
		th := protocol.Thread{
			ID:     p.ID,
			Title:  "Scratch chat",
			Status: protocol.ThreadStatusIdle,
		}
		if p.ProjectID != nil {
			th.ProjectID = *p.ProjectID
		}
		if p.WorktreeMode != nil {
			th.WorktreeMode = *p.WorktreeMode
		}
		if p.WorktreePath != nil {
			th.WorktreePath = *p.WorktreePath
		} else if th.WorktreeMode == "worktree" {
			th.WorktreePath = "/tmp/nova/worktrees/new-wt"
		}
		if p.BaseBranch != nil {
			th.Branch = *p.BaseBranch
		}
		return th, nil
	}

	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/Users/dev/glitched-nova", DefaultBranch: "main"},
	}
	st.Worktrees = slices.Clone(mb.worktrees)
	tid := "th-scratch-1"
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		Title:        "Scratch chat",
		Status:       protocol.ThreadStatusIdle,
		WorktreeMode: "scratch",
	})

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 960, 760)
	t.Cleanup(tt.Close)

	// 1. Attach scratch thread to a new worktree in glitched-nova.
	if err := tt.Click("Workspace Scratch workspace"); err != nil {
		t.Fatalf("click footer workspace chip failed: %v", err)
	}
	if err := chooseMenuItem(tt, "glitched-nova", "New worktree in glitched-nova"); err != nil {
		t.Fatalf("choose New worktree in glitched-nova failed: %v", err)
	}
	if len(mb.updatedThreads) != 1 {
		t.Fatalf("expected 1 UpdateThread call, got %d", len(mb.updatedThreads))
	}
	u0 := mb.updatedThreads[0]
	if u0.ID != tid || u0.ProjectID == nil || *u0.ProjectID != "proj-1" || u0.WorktreeMode == nil || *u0.WorktreeMode != "worktree" {
		t.Fatalf("unexpected UpdateThread params: %+v", u0)
	}
	th, _ := st.FindThread(tid)
	if th.ProjectID != "proj-1" || th.WorktreeMode != "worktree" || th.WorktreePath != "/tmp/nova/worktrees/new-wt" {
		t.Fatalf("expected thread upserted with worktree metadata, got %+v", th)
	}

	// 2. Switch to an existing worktree via the footer menu.
	tt.Frame()
	if err := tt.Click("Workspace Worktree · new-wt"); err != nil {
		t.Fatalf("click updated footer workspace chip failed: %v", err)
	}
	if err := chooseMenuItem(tt, "glitched-nova", "payments-wt (feat/payments) · dirty"); err != nil {
		t.Fatalf("choose existing worktree in footer failed: %v", err)
	}
	if len(mb.updatedThreads) != 2 {
		t.Fatalf("expected 2 UpdateThread calls, got %d", len(mb.updatedThreads))
	}
	u1 := mb.updatedThreads[1]
	if u1.WorktreeMode == nil || *u1.WorktreeMode != "existing_worktree" || u1.WorktreePath == nil || *u1.WorktreePath != "/tmp/nova/worktrees/payments-wt" {
		t.Fatalf("unexpected existing_worktree UpdateThread params: %+v", u1)
	}

	// 3. Move back to Scratch and verify error surfacing on failure.
	tt.Frame()
	if err := tt.Click("Workspace Worktree · payments-wt"); err != nil {
		t.Fatalf("click payments-wt footer chip failed: %v", err)
	}
	if err := chooseMenuItem(tt, "Move to Scratch"); err != nil {
		t.Fatalf("choose Move to Scratch failed: %v", err)
	}
	if len(mb.updatedThreads) != 3 {
		t.Fatalf("expected 3 UpdateThread calls, got %d", len(mb.updatedThreads))
	}
	u2 := mb.updatedThreads[2]
	if u2.ProjectID == nil || *u2.ProjectID != "" || u2.WorktreeMode == nil || *u2.WorktreeMode != "scratch" {
		t.Fatalf("unexpected Move to Scratch UpdateThread params: %+v", u2)
	}

	// 4. Error from UpdateThread surfaces cleanly via ToastError.
	mb.updateThreadErr = errors.New("branch checkout failed")
	tt.Frame()
	if err := tt.Click("Workspace Scratch workspace"); err != nil {
		t.Fatalf("click footer chip for error test failed: %v", err)
	}
	if err := chooseMenuItem(tt, "glitched-nova", "Current checkout in glitched-nova"); err != nil {
		t.Fatalf("choose Current checkout failed: %v", err)
	}
	foundErr := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastError && strings.Contains(toast.Body, "branch checkout failed") {
			foundErr = true
			break
		}
	}
	if !foundErr {
		t.Fatalf("expected ToastError with branch checkout failed, got %+v", st.Toasts)
	}

	// 5. "+ Add project…" in Composer footer opens AddProjectModal and OnCreated attaches thread.
	mb.updateThreadErr = nil
	tt.Frame()
	if err := tt.Click("Workspace Scratch workspace"); err != nil {
		t.Fatalf("click footer chip for add-project test failed: %v", err)
	}
	if err := chooseMenuItem(tt, "+ Add project…"); err != nil {
		t.Fatalf("choose + Add project… in composer footer failed: %v", err)
	}
	tt.Frame()
	if !st.AddProjectModal.Open || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal opened from Composer footer, got %+v", st.AddProjectModal)
	}
	newProj := protocol.Project{ID: "proj-new", Name: "new-repo", RootPath: "/tmp/new-repo", DefaultBranch: "main"}
	st.UpsertProject(newProj)
	onCreated := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	onCreated(newProj)
	if len(mb.updatedThreads) != 5 {
		t.Fatalf("expected UpdateThread called via AddProjectModal OnCreated, got %d calls", len(mb.updatedThreads))
	}
	u3 := mb.updatedThreads[4]
	if u3.ProjectID == nil || *u3.ProjectID != "proj-new" || u3.WorktreeMode == nil || *u3.WorktreeMode != "worktree" {
		t.Fatalf("unexpected UpdateThread params from AddProjectModal OnCreated: %+v", u3)
	}
}

func TestCaptainComposerFooterHidesMoveToScratch(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "glitched-nova", RootPath: "/tmp/nova", DefaultBranch: "main"},
	}
	capID := "cap-footer-1"
	st.Threads = []protocol.Thread{
		{
			ID:           capID,
			Kind:         protocol.ThreadKindCaptain,
			Title:        "Atlas Captain",
			ProjectID:    "proj-1",
			WorktreeMode: "checkout",
			WorktreePath: "/tmp/nova",
			Branch:       "main",
			Status:       protocol.ThreadStatusIdle,
			ProviderID:   "claude",
			ModelID:      "claude-sonnet-4-6",
		},
	}

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, capID)
	}
	tt := ui.NewTester(view, 1280, 840)
	t.Cleanup(tt.Close)

	if err := tt.Click("Workspace Checkout · nova"); err != nil {
		t.Fatalf("click Captain composer footer workspace chip failed: %v", err)
	}
	tt.Frame()
	if err := chooseMenuItem(tt, "Move to Scratch"); err == nil {
		t.Fatalf("expected 'Move to Scratch' hidden in Captain composer footer workspace menu")
	}
	if len(mb.updatedThreads) != 0 {
		t.Fatalf("expected 0 UpdateThread calls, got %+v", mb.updatedThreads)
	}
}

func TestComposerPermissionModePickerAndTakeoverResolution(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}

	// 1. HomeView shows Glitched Access picker and switches to Full access.
	homeView := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.HomeView(st)
	}
	ht := ui.NewTester(homeView, 1280, 840)
	t.Cleanup(ht.Close)
	if !ht.HasText("Supervised") {
		t.Fatalf("expected HomeView access picker showing 'Supervised'; texts=%q", ht.Texts())
	}
	if err := ht.Click("Access: Supervised"); err != nil {
		t.Fatalf("click HomeView permission picker failed: %v", err)
	}
	if err := ht.Click("Full access"); err != nil {
		t.Fatalf("choose Full access failed: %v", err)
	}
	if !ht.HasText("Full access") || st.Preferences.DefaultPermissions != protocol.PermissionFullAccess {
		t.Fatalf("expected Full access selected and persisted in prefs, got %q; texts=%q", st.Preferences.DefaultPermissions, ht.Texts())
	}

	// 2. ChatView shows Glitched Access picker, persists changes via UpdateThread,
	// and PermissionRequestTakeover resolves Allow / Always allow / Deny with exact decisions.
	tid := "th-perm-ui"
	st.Threads = []protocol.Thread{{
		ID:             tid,
		Title:          "Permission UI Test",
		Status:         protocol.ThreadStatusWaiting,
		PermissionMode: protocol.PermissionSupervised,
		ActiveRunID:    "run-1",
	}}
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{
		{
			ID:          "req-1",
			ThreadID:    tid,
			Kind:        protocol.RequestKindPermission,
			Status:      protocol.RequestStatusPending,
			Title:       "Allow Bash",
			Description: "Run unit tests",
			ToolName:    "Bash",
			Command:     "go test ./...",
		},
		{
			ID:       "req-2",
			ThreadID: tid,
			Kind:     protocol.RequestKindPermission,
			Status:   protocol.RequestStatusPending,
			Title:    "Allow Edit",
			ToolName: "Edit",
		},
	}

	chatView := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}
	ct := ui.NewTester(chatView, 1280, 840)
	t.Cleanup(ct.Close)

	// Switch thread permission mode via composer access picker -> Auto-accept edits.
	if err := ct.Click("Access: Supervised"); err != nil {
		t.Fatalf("click ChatView permission picker failed: %v", err)
	}
	if err := ct.Click("Auto-accept edits"); err != nil {
		t.Fatalf("choose Auto-accept edits failed: %v", err)
	}
	if len(mb.updatedThreads) != 1 || mb.updatedThreads[0].PermissionMode == nil || *mb.updatedThreads[0].PermissionMode != protocol.PermissionAutoEdit {
		t.Fatalf("expected UpdateThread with PermissionAutoEdit, got %+v", mb.updatedThreads)
	}

	// Click "Always allow" on req-1 -> must send decision="always", rulePattern="Bash".
	readCard(ct)
	if err := ct.Click("Always allow"); err != nil {
		t.Fatalf("click Always allow failed: %v", err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "req-1" || mb.resolvedRequests[0].Resolution.Decision != "always" || mb.resolvedRequests[0].Resolution.RulePattern != "Bash" {
		t.Fatalf("unexpected resolved req-1: %+v", mb.resolvedRequests)
	}

	// Click "Deny" on req-2 -> must send decision="deny" and clear takeover stack.
	ct.Frame()
	readCard(ct)
	if err := ct.Click("Deny"); err != nil {
		t.Fatalf("click Deny failed: %v", err)
	}
	if len(mb.resolvedRequests) != 2 || mb.resolvedRequests[1].ID != "req-2" || mb.resolvedRequests[1].Resolution.Decision != "deny" {
		t.Fatalf("unexpected resolved req-2: %+v", mb.resolvedRequests)
	}
	if len(st.PendingRequestsFor(tid)) != 0 {
		t.Fatalf("expected 0 pending requests remaining, got %+v", st.PendingRequestsFor(tid))
	}
}

func TestHomeHostSelectorAndComposerMoveToHost(t *testing.T) {
	mb := &mockBackend{
		moveHostResult: protocol.ThreadMoveHostResult{
			SourceThreadID: "th-remote-1",
			SourceHostID:   "host-boat-1",
			TargetHostID:   "host-linux-1",
			PatchApplied:   true,
			Warnings:       []string{"1 dirty hunk applied with fuzz"},
			TargetThread: protocol.Thread{
				ID:        "th-moved-linux",
				Kind:      protocol.ThreadKindThread,
				HostID:    "host-linux-1",
				Title:     "Moved thread",
				Status:    protocol.ThreadStatusIdle,
				ProjectID: "proj-linux",
				Branch:    "main",
			},
		},
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
		{ID: "host-linux-1", Name: "linux-box", Kind: protocol.HostKindMachine, Transport: protocol.HostTransportSSH, Status: protocol.HostStatusOnline, Platform: "linux", Arch: "amd64", Enabled: true},
		{ID: "host-boat-1", Name: "boat-api", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportSandbox, Status: protocol.HostStatusOnline, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sb-1", Size: "default"}, Enabled: true},
	}
	st.Projects = []protocol.Project{
		{ID: "proj-local", Name: "local-repo", RootPath: "/Users/dev/local-repo", DefaultBranch: "main"},
		{ID: "proj-linux", HostID: "host-linux-1", Name: "linux-repo", RootPath: "/srv/linux-repo", DefaultBranch: "main"},
		{ID: "proj-boat", HostID: "host-boat-1", Name: "boat-repo", RootPath: "/workspace/boat-repo", DefaultBranch: "main"},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4", Models: []protocol.ModelInfo{{ID: "claude-sonnet-4", Name: "Claude Sonnet 4", ProviderID: "claude", Enabled: true, SupportsEffort: true}}},
	})
	st.SetHostProviders("host-linux-1", []protocol.ProviderInfo{
		{ID: "codex", Name: "Codex", HostID: "host-linux-1", Available: true, Authenticated: true, DefaultModel: "gpt-5-codex", Models: []protocol.ModelInfo{{ID: "gpt-5-codex", Name: "GPT-5 Codex", ProviderID: "codex", HostID: "host-linux-1", Enabled: true}}},
	})

	// 1. HomeView renders Host selector hiding individual HostKindSandbox instances,
	// switches to paired remote machine linux-box, scopes project & model, and passes HostID on launch.
	ht := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(ht.Close)

	if err := ht.Click("Host: Local Mac"); err != nil {
		t.Fatalf("click Home Host selector failed: %v", err)
	}
	if ht.HasText("boat-api") || slices.Contains(ht.Texts(), "Sandboxes") {
		t.Fatalf("expected individual sandbox hosts hidden from Home host picker; texts=%q", ht.Texts())
	}
	if !ht.HasText("linux-box") || !ht.HasText("Manage Sandboxes") {
		t.Fatalf("expected paired remote machine linux-box and Manage Sandboxes in Home host picker; texts=%q", ht.Texts())
	}
	if err := chooseMenuItem(ht, "linux-box"); err != nil {
		t.Fatalf("choose linux-box host failed: %v", err)
	}
	ht.Frame()
	if !ht.HasText("linux-repo") || !ht.HasText("GPT-5 Codex") {
		t.Fatalf("expected project & model scoped to linux-box; texts=%q", ht.Texts())
	}
	if err := ht.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus home composer: %v", err)
	}
	ht.Type("Run remote integration tests")
	ht.Frame()
	if err := ht.Click("Start"); err != nil {
		t.Fatalf("click Start: %v", err)
	}
	if len(mb.createdThreads) != 1 || mb.createdThreads[0].HostID != "host-linux-1" || mb.createdThreads[0].ProjectID != "proj-linux" {
		t.Fatalf("expected ThreadCreateParams with HostID=host-linux-1, ProjectID=proj-linux, got %+v", mb.createdThreads)
	}

	// 2. ChatView shows remote host badge in ComposerFooter and Move to Machine / Sandbox calls thread.moveHost.
	st.UpsertThread(protocol.Thread{
		ID:           "th-remote-1",
		Kind:         protocol.ThreadKindThread,
		HostID:       "host-boat-1",
		Title:        "Boat API work",
		Status:       protocol.ThreadStatusIdle,
		ProjectID:    "proj-boat",
		WorktreeMode: "worktree",
		Branch:       "main",
	})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "th-remote-1"})

	ct := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, "th-remote-1")
	}, 1280, 840)
	t.Cleanup(ct.Close)

	if !ct.HasText("boat-api") {
		t.Fatalf("expected remote host badge boat-api in ComposerFooter; texts=%q", ct.Texts())
	}
	if err := ct.Click("Workspace Worktree · boat-repo"); err != nil {
		t.Fatalf("click footer workspace popover failed: %v", err)
	}
	if err := chooseMenuItem(ct, "Move to Machine / Sandbox", "linux-box"); err != nil {
		t.Fatalf("choose Move to Machine / Sandbox -> linux-box failed: %v", err)
	}
	if len(mb.moveHostCalls) != 1 {
		t.Fatalf("expected 1 thread.moveHost call, got %d", len(mb.moveHostCalls))
	}
	mc := mb.moveHostCalls[0]
	if mc.ThreadID != "th-remote-1" || mc.TargetHostID != "host-linux-1" || !mc.ArchiveSource || !mc.IncludeDirtyPatch {
		t.Fatalf("unexpected thread.moveHost params: %+v", mc)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != "th-moved-linux" {
		t.Fatalf("expected target thread th-moved-linux opened, got route=%+v", st.ActiveRoute())
	}
	foundWarnToast := false
	for _, toast := range st.Toasts {
		if toast.Kind == state.ToastSuccess && strings.Contains(toast.Body, "linux-box") && strings.Contains(toast.Body, "fuzz") {
			foundWarnToast = true
			break
		}
	}
	if !foundWarnToast {
		t.Fatalf("expected success toast with host name and patch warning, got %+v", st.Toasts)
	}
}

type remoteProjectMockBackend struct {
	mockBackend
	cloneCalls []protocol.ProjectCloneParams
	projSeq    int
}

func (m *remoteProjectMockBackend) Call(_ context.Context, method string, params any, result any) error {
	if method == protocol.MethodProjectClone {
		m.mu.Lock()
		p, _ := params.(protocol.ProjectCloneParams)
		m.cloneCalls = append(m.cloneCalls, p)
		m.mu.Unlock()
		if res, ok := result.(*protocol.ProjectCloneResult); ok && res != nil {
			target := p.TargetDir
			if target == "" {
				target = "/srv/repos/demo"
			}
			*res = protocol.ProjectCloneResult{
				Path: target,
				Checkout: protocol.CheckoutInfo{
					Path:   target,
					Branch: "main",
				},
			}
		}
		return nil
	}
	return m.mockBackend.Call(context.Background(), method, params, result)
}

func (m *remoteProjectMockBackend) CreateProject(_ context.Context, p protocol.ProjectCreateParams) (protocol.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.projSeq++
	m.createdProjects = append(m.createdProjects, p)
	br := p.DefaultBranch
	if br == "" {
		br = "main"
	}
	return protocol.Project{
		ID:            "proj-vps-" + string(rune('0'+m.projSeq)),
		HostID:        p.HostID,
		Name:          p.Name,
		RootPath:      p.RootPath,
		DefaultBranch: br,
		CreatedAt:     time.Now(),
		UpdatedAt:     time.Now(),
	}, nil
}

func TestHomeRemoteHubProjectPathAndCloneNoFinder(t *testing.T) {
	origHook := thread.OnAddProjectFolder
	t.Cleanup(func() { thread.OnAddProjectFolder = origHook })

	finderCalled := false
	thread.OnAddProjectFolder = func(cb func(path string)) {
		finderCalled = true
		cb("/Users/mac/should-never-be-called")
	}

	mb := &remoteProjectMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.ActiveHub = state.HubProfileView{
		ID:       "hub-vps-1",
		Name:     "prod-vps",
		Kind:     "remote",
		Address:  "https://vps.tailnet:3773",
		Hostname: "vps-01",
		Active:   true,
	}
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "prod-vps", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
	}

	ht := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.HomeView(st)
	}, 1280, 900)
	t.Cleanup(ht.Close)

	// 1. Local macOS welcome card must not appear when connected to a remote VPS hub.
	if ht.HasText("Link your first local repository") {
		t.Fatalf("did not expect local macOS welcome card on remote VPS hub")
	}

	// 2. Open ProjectSelect -> "+ Add project on prod-vps…" opens AddProjectModal and NEVER invokes OnAddProjectFolder.
	if err := ht.Click("Project: No project (Scratch)"); err != nil {
		t.Fatalf("click Project selector: %v", err)
	}
	if err := chooseMenuItem(ht, "+ Add project on prod-vps…"); err != nil {
		t.Fatalf("choose + Add project on prod-vps…: %v", err)
	}
	ht.Frame()
	if finderCalled {
		t.Fatalf("OnAddProjectFolder must NOT be called when connected to a remote VPS hub")
	}
	if !st.AddProjectModal.Open || st.AddProjectModal.HostID != "" || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal open for active VPS hub, got %+v", st.AddProjectModal)
	}

	// 3. OnCreated callback selects newly added remote VPS project in HomeView.
	vpsProj := protocol.Project{ID: "proj-vps-1", Name: "myapp", RootPath: "/srv/repos/myapp", DefaultBranch: "main"}
	st.UpsertProject(vpsProj)
	onCreated := st.AddProjectModal.OnCreated
	st.CloseAddProjectModal()
	onCreated(vpsProj)
	ht.Frame()
	if !ht.HasText("myapp") {
		t.Fatalf("expected newly added project myapp selected in Home; texts=%q", ht.Texts())
	}
	if finderCalled {
		t.Fatalf("OnAddProjectFolder must NEVER be called on remote VPS hub")
	}
}

func TestGlitchedTwoPaneModelPickerHoverClickAndEffort(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Accent = "Teal"
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "claude-opus-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", ContextWindow: 200000, Enabled: true, SupportsEffort: true},
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", ContextWindow: 200000, Enabled: true},
				{ID: "claude-haiku-4-5", ProviderID: "claude", Name: "Claude Haiku 4.5", ContextWindow: 200000, Enabled: true},
			},
		},
		{
			ID:            "codex",
			Name:          "Codex",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "gpt-5.3-codex",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5.3-codex", ProviderID: "codex", Name: "GPT-5.3 Codex", ContextWindow: 256000, Enabled: true, SupportsEffort: true},
			},
		},
		{
			ID:            "antigravity",
			Name:          "Antigravity",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "gemini-3-pro",
			Models: []protocol.ModelInfo{
				{ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro", ContextWindow: 1000000, Enabled: true, SupportsEffort: true},
				{ID: "gemini-3-flash", ProviderID: "antigravity", Name: "Gemini 3 Flash", ContextWindow: 1000000, Enabled: true, SupportsEffort: true},
			},
		},
	})

	tid := "th-two-pane-1"
	st.UpsertThread(protocol.Thread{
		ID:         tid,
		ProjectID:  "p1",
		Title:      "Two-pane model picker test",
		Status:     protocol.ThreadStatusIdle,
		ProviderID: "claude",
		ModelID:    "claude-opus-4-6",
		Effort:     protocol.EffortMedium,
	})

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 1180, 820)
	t.Cleanup(tt.Close)

	// 1. Trigger button shows active model + Medium effort pill.
	if !tt.HasText("Claude Opus 4.6") || !tt.HasText("Medium") {
		t.Fatalf("expected trigger button with Claude Opus 4.6 and Medium pill; texts=%q", tt.Texts())
	}

	// 2. Open two-pane popover: all 3 live lab families appear in the left rail (Anthropic, OpenAI, Antigravity).
	if err := tt.Click("Model: Claude Opus 4.6"); err != nil {
		t.Fatalf("open two-pane model picker failed: %v", err)
	}
	if !tt.HasText("Anthropic") || !tt.HasText("OpenAI") || !tt.HasText("Antigravity") {
		t.Fatalf("expected all 3 lab families (Anthropic, OpenAI, Antigravity) in left pane; texts=%q", tt.Texts())
	}
	if tt.HasText("Claude Code") || tt.HasText("Google") {
		t.Fatalf("expected provider display names, not the CLI or parent company name; texts=%q", tt.Texts())
	}
	if !tt.HasText("Claude Haiku 4.5") {
		t.Fatalf("expected Anthropic models in right pane initially; texts=%q", tt.Texts())
	}
	// Only the default model shows a "Default" subtitle; non-default rows omit codenames and context slugs.
	defaultCount := 0
	for _, txt := range tt.Texts() {
		if txt == "Default" {
			defaultCount++
		}
	}
	if defaultCount != 1 {
		t.Fatalf("expected exactly 1 'Default' subtitle for Claude Opus 4.6, got %d; texts=%q", defaultCount, tt.Texts())
	}
	for _, forbidden := range []string{"claude-opus-4-6", "claude-sonnet-4-6", "claude-haiku-4-5", "200.0k context"} {
		if tt.HasText(forbidden) {
			t.Fatalf("expected subtitle codename/slug %q removed from model rows; texts=%q", forbidden, tt.Texts())
		}
	}
	if !tt.HasText("Effort") || !tt.HasText("Medium") || !tt.HasText("Faster") || !tt.HasText("Smarter") {
		t.Fatalf("expected Glitched Effort slider inside model popover; texts=%q", tt.Texts())
	}

	// 3. Hovering a lab family in the left column switches the active family in the right column.
	openaiRect, ok := tt.Find("OpenAI")
	if !ok {
		t.Fatalf("could not locate OpenAI family row in left column")
	}
	tt.MoveTo(ui.Point{X: openaiRect.X + openaiRect.W/2, Y: openaiRect.Y + openaiRect.H/2})
	tt.Frame()
	if !tt.HasText("GPT-5.3 Codex") {
		t.Fatalf("expected hovering OpenAI family to show GPT-5.3 Codex; texts=%q", tt.Texts())
	}

	// 4. Clicking Antigravity switches to Antigravity models; clicking High stop on the Effort slider persists via UpdateThread.
	if err := tt.Click("Antigravity"); err != nil {
		t.Fatalf("click Antigravity family failed: %v", err)
	}
	if !tt.HasText("Gemini 3 Pro") || !tt.HasText("Gemini 3 Flash") {
		t.Fatalf("expected Antigravity models in right column; texts=%q", tt.Texts())
	}
	sliderInfo, okSlider := tt.AccessByRole(ui.RoleSlider, "Effort")
	if !okSlider {
		t.Fatalf("expected Effort slider with RoleSlider in model popover")
	}
	sr := sliderInfo.Bounds
	highX := sr.X + 10 + (sr.W-20)*2/3
	tt.ClickAt(ui.Point{X: highX, Y: sr.Y + sr.H/2})
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	if len(mb.updatedThreads) != 1 || mb.updatedThreads[0].Effort == nil || *mb.updatedThreads[0].Effort != protocol.EffortHigh {
		t.Fatalf("expected UpdateThread with EffortHigh, got %+v", mb.updatedThreads)
	}
	if !tt.HasText("High") {
		t.Fatalf("expected Effort slider header updated to High; texts=%q", tt.Texts())
	}

	// 5. Clicking Gemini 3 Flash selects (antigravity, gemini-3-flash), persists immediately,
	// and keeps the popover open so Effort or Fast/Superfast can still be adjusted.
	if err := tt.Click("Gemini 3 Flash"); err != nil {
		t.Fatalf("click Gemini 3 Flash failed: %v", err)
	}
	if len(mb.updatedThreads) != 2 || mb.updatedThreads[1].ProviderID == nil || *mb.updatedThreads[1].ProviderID != "antigravity" || mb.updatedThreads[1].ModelID == nil || *mb.updatedThreads[1].ModelID != "gemini-3-flash" {
		t.Fatalf("expected UpdateThread with antigravity/gemini-3-flash, got %+v", mb.updatedThreads)
	}
	if !tt.HasText("Gemini 3 Flash") || !tt.HasText("High") {
		t.Fatalf("expected trigger button updated to Gemini 3 Flash + High; texts=%q", tt.Texts())
	}
	if !tt.HasText("Gemini 3 Pro") || !tt.HasText("Effort") {
		t.Fatalf("expected two-pane popover to stay open after model selection; texts=%q", tt.Texts())
	}
	antigravityDefaults := 0
	for _, txt := range tt.Texts() {
		if txt == "Default" {
			antigravityDefaults++
		}
	}
	if antigravityDefaults != 1 {
		t.Fatalf("expected only default Antigravity model (Gemini 3 Pro) to show 'Default', got %d; texts=%q", antigravityDefaults, tt.Texts())
	}
	for _, forbidden := range []string{"gemini-3-pro", "gemini-3-flash", "1.0M context"} {
		if tt.HasText(forbidden) {
			t.Fatalf("expected subtitle codename/slug %q removed from Antigravity model rows; texts=%q", forbidden, tt.Texts())
		}
	}
	// Clicking the trigger pill again toggles the popover closed cleanly.
	if err := tt.Click("Model: Gemini 3 Flash"); err != nil {
		t.Fatalf("toggle model picker closed via trigger pill failed: %v", err)
	}
	if tt.HasText("Gemini 3 Pro") {
		t.Fatalf("expected two-pane popover closed after clicking trigger pill again; texts=%q", tt.Texts())
	}
	assertValidRGBA(t, tt.Image())
}

func TestGlitchedAccessPickerModesEffectsAndReduceMotion(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Accent = "Orange"
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}

	view := func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.HomeView(st)
	}
	tt := ui.NewTester(view, 1280, 840)
	t.Cleanup(tt.Close)

	// Open Glitched Access popover and verify strictly the 3 Glitched modes (no "Plan only").
	if err := tt.Click("Access: Supervised"); err != nil {
		t.Fatalf("click access picker failed: %v", err)
	}
	// PERM-13. Reading the access picker should explain each choice.
	for _, want := range []string{
		"Supervised", "Ask before file edits and most commands",
		"Auto-accept edits", "Edit files without asking; other actions may still ask",
		"Full access", "Run commands and edit files without asking",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected access mode %q in popover; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Plan only") {
		t.Fatalf("did not expect Plan only in access popover; texts=%q", tt.Texts())
	}

	// Switch to Auto-accept edits (teal scan sweep) and advance animation frames.
	if err := tt.Click("Auto-accept edits"); err != nil {
		t.Fatalf("select Auto-accept edits failed: %v", err)
	}
	tt.Advance(150 * time.Millisecond)
	tt.Frame()
	assertValidRGBA(t, tt.Image())

	// Switch to Full access (micro-shake + red rim flash) and advance frames.
	if err := tt.Click("Access: Auto-accept edits"); err != nil {
		t.Fatalf("re-open access picker failed: %v", err)
	}
	if err := tt.Click("Full access"); err != nil {
		t.Fatalf("select Full access failed: %v", err)
	}
	tt.Advance(120 * time.Millisecond)
	tt.Frame()
	assertValidRGBA(t, tt.Image())

	// Switch back to Supervised with ReduceMotion enabled and Light mode -> clean static render.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.SetDark(false)
	tt.Frame()
	if err := tt.Click("Access: Full access"); err != nil {
		t.Fatalf("open access picker in ReduceMotion failed: %v", err)
	}
	if err := tt.Click("Supervised"); err != nil {
		t.Fatalf("select Supervised failed: %v", err)
	}
	tt.Advance(120 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("Supervised") || st.Preferences.DefaultPermissions != protocol.PermissionSupervised {
		t.Fatalf("expected Supervised selected, got %q; texts=%q", st.Preferences.DefaultPermissions, tt.Texts())
	}
	assertValidRGBA(t, tt.Image())

	// Direct check of ApplyAccessEffects with ReduceMotion false (active flash) vs true (skipped).
	now := time.Now()
	fxView := func() {
		c := ui.Current()
		p := theme.ApplyTheme(true, style.Color{})
		ui.Column().Key("fx-bg").Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Background(p.Canvas)).Children(func() {
			box := ui.Column().Key("fx-card").Style(style.Width(320), style.Height(120), style.Radius(20), style.Background(p.Surface), style.BorderWidth(1), style.BorderColor(p.Border), style.Align(style.Center), style.Justify(style.Center))
			thread.ApplyAccessEffects(box, protocol.PermissionFullAccess, now, c.Preferences().ReduceMotion)
			box.Children(func() {
				ui.Text("Access FX").Style(style.FontSize(13), style.TextColor(p.Text))
			})
		})
	}
	ft := ui.NewTester(fxView, 400, 200)
	t.Cleanup(ft.Close)
	ft.Advance(50 * time.Millisecond)
	ft.Frame()
	assertValidRGBA(t, ft.Image())
	ft.SetPreferences(ui.Preferences{ReduceMotion: true})
	ft.Advance(50 * time.Millisecond)
	ft.Frame()
	assertValidRGBA(t, ft.Image())
}

func TestGlitchedHeroViewShimmerThinkingQueueAndStop(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "glitched-nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "claude-sonnet-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true, SupportsEffort: true},
			},
		},
	})

	// 1. Hero HomeView: centered sentence-case greeting, zero starter chips,
	// spacious hero composer, and env-row tucked underneath.
	ht := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(ht.Close)

	if !ht.HasText("What should we build?") {
		t.Fatalf("expected Glitched hero greeting; texts=%q", ht.Texts())
	}
	if ht.HasText("Review uncommitted diff") || ht.HasText("Fix failing tests") || ht.HasText("Map architecture") {
		t.Fatalf("expected zero decorative starter chips on Hero HomeView; texts=%q", ht.Texts())
	}
	greetRect, okGreet := ht.Find("What should we build?")
	taRect, okTA := ht.Find("Ask anything, / for commands, @ for context")
	projRect, okProj := ht.Find("Project: glitched-nova")
	if !okGreet || !okTA || !okProj {
		t.Fatalf("expected greeting (%v), composer (%v), and env-row project selector (%v)", okGreet, okTA, okProj)
	}
	if greetRect.Y >= taRect.Y {
		t.Fatalf("expected greeting above composer (greetY=%.1f, composerY=%.1f)", greetRect.Y, taRect.Y)
	}
	if projRect.Y <= taRect.Y {
		t.Fatalf("expected Project/Worktree env-row tucked below hero composer (projY=%.1f, composerY=%.1f)", projRect.Y, taRect.Y)
	}
	sendRect, okSend := ht.Find("Start")
	if !okSend || sendRect.W != 30 || sendRect.H != 30 {
		t.Fatalf("expected circular 30x30 Start button, got ok=%v rect=%+v", okSend, sendRect)
	}
	assertValidRGBA(t, ht.Image())

	// 2. Working ChatView: ShimmerText "Thinking…" row, pill Queue button when typing,
	// and circular 30x30 Stop button.
	tid := "th-working-1"
	st.UpsertThread(protocol.Thread{
		ID:          tid,
		ProjectID:   "p1",
		Title:       "Active working thread",
		Status:      protocol.ThreadStatusWorking,
		ActiveRunID: "run-42",
		ProviderID:  "claude",
		ModelID:     "claude-sonnet-4-6",
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Refactor composer"},
	}

	ct := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, tid)
	}, 1080, 820)
	t.Cleanup(ct.Close)

	if !ct.HasText("Thinking…") {
		t.Fatalf("expected Glitched ShimmerText 'Thinking…' working row; texts=%q", ct.Texts())
	}
	stopRect, okStop := ct.Find("Stop")
	if !okStop || stopRect.W != 30 || stopRect.H != 30 {
		t.Fatalf("expected circular 30x30 Stop button while running, got ok=%v rect=%+v", okStop, stopRect)
	}

	// This provider can't steer, so Enter queues and no button offers the other way.
	if err := ct.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
		t.Fatalf("focus running composer failed: %v", err)
	}
	ct.Type("Also run race tests")
	ct.Frame()
	for _, name := range []string{"Queue", "Steer"} {
		if _, ok := ct.AccessByRole(ui.RoleButton, name); ok {
			t.Fatalf("a provider that can't steer must not offer %s", name)
		}
	}
	ct.Key(0, ui.KeyEnter)
	ct.Frame()
	if len(st.QueuedMessages[tid]) != 1 {
		t.Fatalf("expected 1 queued message after Enter, got %d", len(st.QueuedMessages[tid]))
	}
	if err := ct.Click("Stop"); err != nil {
		t.Fatalf("click circular Stop button failed: %v", err)
	}
	if len(mb.stoppedThreads) != 1 || mb.stoppedThreads[0].ThreadID != tid {
		t.Fatalf("expected StopThread RPC on circular Stop click, got %+v", mb.stoppedThreads)
	}
	assertValidRGBA(t, ct.Image())
}

func TestModelPickerFastAndSuperfastModesAndRPC(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "claude-opus-4-6",
			Models: []protocol.ModelInfo{
				{
					ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6",
					Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast},
				},
			},
		},
		{
			ID:            "codex",
			Name:          "Codex",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "gpt-5.3-codex",
			Models: []protocol.ModelInfo{
				{
					ID: "gpt-5.3-codex", ProviderID: "codex", Name: "GPT-5.3 Codex",
					Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast, protocol.ModelSpeedUltrafast},
				},
			},
		},
		{
			ID:            "antigravity",
			Name:          "Antigravity",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "gemini-3-pro",
			Models: []protocol.ModelInfo{
				{
					ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro",
					Enabled: true, SupportsEffort: true, Speeds: nil,
				},
			},
		},
		{
			ID:            "grok",
			Name:          "Grok",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "grok-4",
			Models: []protocol.ModelInfo{
				{ID: "grok-4", ProviderID: "grok", Name: "Grok 4", Enabled: true, SupportsEffort: true},
			},
		},
	})

	// 1. HomeView: Anthropic model supports only Fast (no Superfast).
	ht := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(ht.Close)

	if err := ht.Click("Model: Claude Opus 4.6"); err != nil {
		t.Fatalf("open Home model picker: %v", err)
	}
	// Verify all 4 real lab names appear in the left rail.
	for _, lab := range []string{"Anthropic", "OpenAI", "Antigravity", "xAI"} {
		if !ht.HasText(lab) {
			t.Fatalf("expected lab name %q in model picker; texts=%q", lab, ht.Texts())
		}
	}
	if _, ok := ht.AccessByRole(ui.RoleSwitch, "Fast"); !ok {
		t.Fatalf("expected Fast toggle for fast-capable Anthropic model; texts=%q", ht.Texts())
	}
	if _, ok := ht.AccessByRole(ui.RoleSwitch, "Superfast"); ok {
		t.Fatalf("did not expect Superfast toggle when model only supports Fast; texts=%q", ht.Texts())
	}
	// Toggle Fast ON and advance frame for DrawBoltStrike + ElectricBorder.
	if err := ht.Click("Fast"); err != nil {
		t.Fatalf("click Fast toggle: %v", err)
	}
	ht.Advance(60 * time.Millisecond)
	ht.Frame()
	assertValidRGBA(t, ht.Image())

	// Close popover and launch a thread: Speed=fast must flow into ThreadCreateParams.
	ht.Key(0, ui.KeyEscape)
	ht.Frame()
	if err := ht.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus Home composer: %v", err)
	}
	ht.Type("Ship fast mode")
	if err := ht.Click("Start"); err != nil {
		t.Fatalf("click Start: %v", err)
	}
	if len(mb.createdThreads) != 1 || mb.createdThreads[0].Speed != protocol.ModelSpeedFast {
		t.Fatalf("expected ThreadCreateParams.Speed=fast, got %+v", mb.createdThreads)
	}

	// 2. ChatView: Hydrate Ultrafast from Thread.Speed on OpenAI model supporting [fast, ultrafast].
	tid := "th-speed-1"
	st.UpsertThread(protocol.Thread{
		ID:         tid,
		ProjectID:  "p1",
		Title:      "Speed test thread",
		Status:     protocol.ThreadStatusIdle,
		ProviderID: "codex",
		ModelID:    "gpt-5.3-codex",
		Effort:     protocol.EffortMedium,
		Speed:      protocol.ModelSpeedUltrafast,
	})
	ct := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, tid)
	}, 1180, 820)
	t.Cleanup(ct.Close)

	// Send message: hydrated Speed=ultrafast must flow into MessageSendParams.
	if err := ct.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus Chat composer: %v", err)
	}
	ct.Type("Run ultrafast check")
	if err := ct.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	if len(mb.sentMessages) != 1 || mb.sentMessages[0].Speed != protocol.ModelSpeedUltrafast {
		t.Fatalf("expected MessageSendParams.Speed=ultrafast, got %+v", mb.sentMessages)
	}

	// Open ModelPicker: both Fast and Superfast must appear for GPT-5.3 Codex.
	if err := ct.Click("Model: GPT-5.3 Codex"); err != nil {
		t.Fatalf("open Chat model picker: %v", err)
	}
	if _, okFast := ct.AccessByRole(ui.RoleSwitch, "Fast"); !okFast {
		t.Fatalf("expected Fast toggle for GPT-5.3 Codex; texts=%q", ct.Texts())
	}
	if _, okSuper := ct.AccessByRole(ui.RoleSwitch, "Superfast"); !okSuper {
		t.Fatalf("expected Superfast toggle for GPT-5.3 Codex; texts=%q", ct.Texts())
	}

	// Clicking Superfast while active toggles back to Standard and persists via UpdateThread.
	if err := ct.Click("Superfast"); err != nil {
		t.Fatalf("toggle Superfast off: %v", err)
	}
	if len(mb.updatedThreads) != 1 || mb.updatedThreads[0].Speed == nil || *mb.updatedThreads[0].Speed != protocol.ModelSpeedStandard {
		t.Fatalf("expected UpdateThread clearing Speed to standard, got %+v", mb.updatedThreads)
	}

	// Toggle Superfast back ON with ReduceMotion -> clean static electric border + UpdateThread.
	ct.SetPreferences(ui.Preferences{ReduceMotion: true})
	ct.Frame()
	if err := ct.Click("Superfast"); err != nil {
		t.Fatalf("toggle Superfast on: %v", err)
	}
	if len(mb.updatedThreads) != 2 || mb.updatedThreads[1].Speed == nil || *mb.updatedThreads[1].Speed != protocol.ModelSpeedUltrafast {
		t.Fatalf("expected UpdateThread with Speed=ultrafast, got %+v", mb.updatedThreads)
	}
	ct.Advance(60 * time.Millisecond)
	ct.Frame()
	assertValidRGBA(t, ct.Image())

	// Switch to Antigravity -> Gemini 3 Pro (no speeds): Speed must auto-clear to Standard and hide speed toggles
	// immediately while the popover stays open.
	if err := ct.Click("Antigravity"); err != nil {
		t.Fatalf("click Antigravity lab: %v", err)
	}
	if err := ct.Click("Gemini 3 Pro"); err != nil {
		t.Fatalf("click Gemini 3 Pro: %v", err)
	}
	if len(mb.updatedThreads) != 3 || mb.updatedThreads[2].Speed == nil || *mb.updatedThreads[2].Speed != protocol.ModelSpeedStandard {
		t.Fatalf("expected switching to non-speed model to clear Speed via UpdateThread, got %+v", mb.updatedThreads)
	}
	if !ct.HasText("Effort") {
		t.Fatalf("expected model popover to remain open after selecting Gemini 3 Pro; texts=%q", ct.Texts())
	}
	if _, okFast := ct.AccessByRole(ui.RoleSwitch, "Fast"); okFast {
		t.Fatalf("expected Fast toggle hidden for non-speed model; texts=%q", ct.Texts())
	}
	if _, okSuper := ct.AccessByRole(ui.RoleSwitch, "Superfast"); okSuper {
		t.Fatalf("expected Superfast toggle hidden for non-speed model; texts=%q", ct.Texts())
	}
	// Switching back to OpenAI -> GPT-5.3 Codex in the same open popover immediately restores Fast/Superfast switches.
	if err := ct.Click("OpenAI"); err != nil {
		t.Fatalf("click OpenAI lab while popover stays open: %v", err)
	}
	if err := ct.Click("GPT-5.3 Codex"); err != nil {
		t.Fatalf("click GPT-5.3 Codex while popover stays open: %v", err)
	}
	if _, okFast := ct.AccessByRole(ui.RoleSwitch, "Fast"); !okFast {
		t.Fatalf("expected Fast toggle restored while popover stayed open; texts=%q", ct.Texts())
	}
	if _, okSuper := ct.AccessByRole(ui.RoleSwitch, "Superfast"); !okSuper {
		t.Fatalf("expected Superfast toggle restored while popover stayed open; texts=%q", ct.Texts())
	}
}

func TestLegacyPermissionPlanDisplaysAsAskForApproval(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-legacy-plan"
	st.UpsertThread(protocol.Thread{
		ID:             tid,
		Title:          "Legacy plan thread",
		Status:         protocol.ThreadStatusIdle,
		PermissionMode: protocol.PermissionPlan,
	})

	ct := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, tid)
	}, 1080, 820)
	t.Cleanup(ct.Close)

	// Plan mode shows as such, not as an access that lets the agent change things.
	if !ct.HasText("Plan") || ct.HasText("Supervised") {
		t.Fatalf("expected a thread in plan mode to display 'Plan'; texts=%q", ct.Texts())
	}
	if ct.HasText("Plan only") {
		t.Fatalf("did not expect 'Plan only' text; texts=%q", ct.Texts())
	}
	if err := ct.Click("Access: Plan"); err != nil {
		t.Fatalf("open access picker: %v", err)
	}
	if ct.HasText("Plan only") {
		t.Fatalf("did not expect 'Plan only' option in access popover; texts=%q", ct.Texts())
	}
	for _, want := range []string{"Supervised", "Auto-accept edits", "Full access"} {
		if !ct.HasText(want) {
			t.Fatalf("expected %q in access popover; texts=%q", want, ct.Texts())
		}
	}
}

func TestHomeViewFoldedAddProjectNoManageMachinesAndWindWake(t *testing.T) {
	origHook := thread.OnAddProjectFolder
	t.Cleanup(func() { thread.OnAddProjectFolder = origHook })
	thread.OnAddProjectFolder = nil

	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Preferences.WindBackground = true
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "Local Mac", Kind: protocol.HostKindLocal, IsLocal: true, Status: protocol.HostStatusOnline, Enabled: true},
		{ID: "host-remote-1", Name: "gpu-box", Kind: protocol.HostKindMachine, Status: protocol.HostStatusOnline, Enabled: true},
	}

	ht := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(ht.Close)

	// 1. No standalone onboarding card even when 0 projects exist.
	if ht.HasText("Link your first local repository") {
		t.Fatalf("expected no standalone onboarding card on HomeView; texts=%q", ht.Texts())
	}

	// 2. Host picker menu does NOT contain "Manage machines & sandboxes…".
	if err := ht.Click("Host: Local Mac"); err != nil {
		t.Fatalf("open Host picker: %v", err)
	}
	if err := chooseMenuItem(ht, "Manage machines & sandboxes…"); err == nil {
		t.Fatalf("expected 'Manage machines & sandboxes…' removed from Host picker menu")
	}
	ht.Key(0, ui.KeyEscape)
	ht.Frame()

	// 3. Project picker menu does NOT contain "Manage machines & sandboxes…" and opens unified AddProjectModal.
	if err := ht.Click("Project: No project (Scratch)"); err != nil {
		t.Fatalf("open Project picker: %v", err)
	}
	if err := chooseMenuItem(ht, "Manage machines & sandboxes…"); err == nil {
		t.Fatalf("expected 'Manage machines & sandboxes…' removed from Project picker menu")
	}
	if err := chooseMenuItem(ht, "+ Add project…"); err != nil {
		t.Fatalf("choose '+ Add project…' failed: %v", err)
	}
	ht.Frame()
	if !st.AddProjectModal.Open || st.AddProjectModal.HostID != "" || st.AddProjectModal.OnCreated == nil {
		t.Fatalf("expected AddProjectModal open for local host; got %+v", st.AddProjectModal)
	}
	st.CloseAddProjectModal()
	ht.Frame()

	// 4. Typing in the composer wakes the Wind background (st.WakeWind increments WindWakeSeq).
	beforeWake := st.WindWakeSeq
	if err := ht.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus Home composer: %v", err)
	}
	ht.Type("hello wind")
	ht.Frame()
	if st.WindWakeSeq <= beforeWake {
		t.Fatalf("expected typing in composer to call st.WakeWind() (before=%d, after=%d)", beforeWake, st.WindWakeSeq)
	}
	assertValidRGBA(t, ht.Image())

	// 5. ChatView with WindBackground=true renders cleanly and wakes wind on keystrokes too.
	tid := "th-wind-1"
	st.UpsertThread(protocol.Thread{
		ID:     tid,
		Title:  "Wind chat",
		Status: protocol.ThreadStatusIdle,
	})
	ct := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, tid)
	}, 1080, 820)
	t.Cleanup(ct.Close)
	beforeChatWake := st.WindWakeSeq
	if err := ct.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus Chat composer: %v", err)
	}
	ct.Type("stir")
	ct.Frame()
	if st.WindWakeSeq <= beforeChatWake {
		t.Fatalf("expected typing in ChatView composer to call st.WakeWind() (before=%d, after=%d)", beforeChatWake, st.WindWakeSeq)
	}
	assertValidRGBA(t, ct.Image())
}

func TestGlitchedEffortSliderClickDragKeyboardMaxBurstAndDynamicLevels(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Projects = []protocol.Project{{ID: "p1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "claude-opus-4-6",
			Capabilities: protocol.ProviderCapabilities{
				EffortLevels: []string{
					string(protocol.EffortLow),
					string(protocol.EffortMedium),
					string(protocol.EffortHigh),
					string(protocol.EffortXHigh),
					string(protocol.EffortMax),
				},
			},
			Models: []protocol.ModelInfo{
				{
					ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6",
					Enabled: true, SupportsEffort: true, Speeds: []protocol.ModelSpeed{protocol.ModelSpeedFast},
				},
			},
		},
	})

	tid := "th-effort-slider-1"
	st.UpsertThread(protocol.Thread{
		ID:         tid,
		ProjectID:  "p1",
		Title:      "Effort slider test",
		Status:     protocol.ThreadStatusIdle,
		ProviderID: "claude",
		ModelID:    "claude-opus-4-6",
		Effort:     protocol.EffortMedium,
	})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
		thread.ChatView(st, tid)
	}, 1180, 820)
	t.Cleanup(tt.Close)

	// Open model picker popover and verify Effort header, Faster/Smarter footer, and Fast toggle on same row.
	if err := tt.Click("Model: Claude Opus 4.6"); err != nil {
		t.Fatalf("open model picker: %v", err)
	}
	// Let the popover finish its entrance (it scales up from 0.97).
	tt.Advance(theme.MotionBase)
	tt.Frame()
	for _, want := range []string{"Effort", "Medium", "Faster", "Smarter", "Fast"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in effort slider section; texts=%q", want, tt.Texts())
		}
	}

	sliderInfo, ok := tt.AccessByRole(ui.RoleSlider, "Effort")
	if !ok {
		t.Fatalf("expected Effort RoleSlider")
	}
	sr := sliderInfo.Bounds
	if sr.W <= 40 || sr.H != 28 {
		t.Fatalf("expected slider bounds W>40 H=28, got %+v", sr)
	}
	stopX := func(idx, count int) float32 {
		return sr.X + 10 + (sr.W-20)*float32(idx)/float32(count-1)
	}
	cy := sr.Y + sr.H/2

	// 1. Click stop 3 ("Extra high" on 5-level Claude effort spectrum) -> updates label & persists EffortXHigh.
	tt.ClickAt(ui.Point{X: stopX(3, 5), Y: cy})
	tt.Advance(120 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("Extra high") {
		t.Fatalf("expected dynamic 5-level stop 3 to display 'Extra high'; texts=%q", tt.Texts())
	}
	if len(mb.updatedThreads) != 1 || mb.updatedThreads[0].Effort == nil || *mb.updatedThreads[0].Effort != protocol.EffortXHigh {
		t.Fatalf("expected UpdateThread with EffortXHigh, got %+v", mb.updatedThreads)
	}

	// 2. Keyboard right arrow advances from Extra high -> Max, triggering Max arrival glow/burst.
	tt.Key(0, ui.KeyRight)
	tt.Advance(100 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("Max") {
		t.Fatalf("expected KeyRight to advance slider to Max; texts=%q", tt.Texts())
	}
	if len(mb.updatedThreads) != 2 || mb.updatedThreads[1].Effort == nil || *mb.updatedThreads[1].Effort != protocol.EffortMax {
		t.Fatalf("expected UpdateThread with EffortMax after KeyRight, got %+v", mb.updatedThreads)
	}
	assertValidRGBA(t, tt.Image())

	// Advance past burst duration (650ms) and verify clean render.
	tt.Advance(700 * time.Millisecond)
	tt.Frame()
	assertValidRGBA(t, tt.Image())

	// 3. Keyboard left arrow steps back from Max -> Extra high.
	tt.Key(0, ui.KeyLeft)
	tt.Advance(320 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("Extra high") {
		t.Fatalf("expected KeyLeft to step slider back to Extra high; texts=%q", tt.Texts())
	}
	if len(mb.updatedThreads) != 3 || mb.updatedThreads[2].Effort == nil || *mb.updatedThreads[2].Effort != protocol.EffortXHigh {
		t.Fatalf("expected UpdateThread with EffortXHigh after KeyLeft, got %+v", mb.updatedThreads)
	}

	// 4. Pointer drag from Extra high (3) partway toward High (2.55 — outside snapZone) and release
	// must NOT change level; dragging into stop 0 ("Low") snapZone locks onto Low.
	tt.Press(ui.Point{X: stopX(3, 5), Y: cy}, 0)
	midPt := ui.Point{X: sr.X + 10 + (sr.W-20)*2.55/4.0, Y: cy}
	tt.MoveTo(midPt)
	tt.Release(midPt)
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	if len(mb.updatedThreads) != 3 {
		t.Fatalf("expected mid-drag release outside snapZone to spring back without changing effort, got %+v", mb.updatedThreads)
	}

	tt.Press(ui.Point{X: stopX(3, 5), Y: cy}, 0)
	lowPt := ui.Point{X: stopX(0, 5), Y: cy}
	tt.MoveTo(lowPt)
	tt.Release(lowPt)
	tt.Advance(350 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("Low") {
		t.Fatalf("expected dragging into Low stop to update label to Low; texts=%q", tt.Texts())
	}
	if len(mb.updatedThreads) != 4 || mb.updatedThreads[3].Effort == nil || *mb.updatedThreads[3].Effort != protocol.EffortLow {
		t.Fatalf("expected UpdateThread with EffortLow after drag, got %+v", mb.updatedThreads)
	}

	// 5. ReduceMotion + Light mode + Max selection renders cleanly without animation churn.
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.SetDark(false)
	tt.Frame()
	tt.ClickAt(ui.Point{X: stopX(4, 5), Y: cy})
	tt.Frame()
	if !tt.HasText("Max") {
		t.Fatalf("expected Max selected in Light+ReduceMotion; texts=%q", tt.Texts())
	}
	assertValidRGBA(t, tt.Image())
}

func TestCaptainThreadComposerHidesAccessPickerAndSendsNoAccess(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Preferences.DefaultPermissions = protocol.PermissionSupervised
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true},
			},
		},
	})
	st.UpsertThread(protocol.Thread{
		ID:             "cap-1",
		Kind:           protocol.ThreadKindCaptain,
		Title:          "Release Captain",
		ProviderID:     "claude",
		ModelID:        "claude-opus-4-6",
		PermissionMode: protocol.PermissionSupervised,
		Status:         protocol.ThreadStatusIdle,
	})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, "cap-1")
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// The model and the access show, as in any other chat.
	if !tt.HasText("Claude Opus 4.6") {
		t.Fatalf("expected Model picker visible on Captain thread; texts=%q", tt.Texts())
	}
	if _, found := tt.Find("Access: Supervised"); !found {
		t.Fatalf("no access picker on a Captain's composer; texts=%q", tt.Texts())
	}

	// Sending a message to a Captain names no access, so it keeps its own.
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus Captain composer: %v", err)
	}
	tt.Type("Coordinate release checks")
	tt.Frame()
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send on Captain composer: %v", err)
	}
	if len(mb.sentMessages) != 1 {
		t.Fatalf("expected 1 SendMessage call, got %d", len(mb.sentMessages))
	}
	if mb.sentMessages[0].PermissionMode != "" {
		t.Fatalf("expected Captain SendMessage without PermissionMode, got %q", mb.sentMessages[0].PermissionMode)
	}
}

type cloudLaunchMockBackend struct {
	state.BaseBackend
	rpcMethods   []string
	threadParams []protocol.ThreadCreateParams
	launchErr    error
}

func (m *cloudLaunchMockBackend) Call(_ context.Context, method string, params any, result any) error {
	m.rpcMethods = append(m.rpcMethods, method)
	if method != protocol.MethodLaunchStart {
		return nil
	}
	lp := params.(protocol.LaunchStartParams)
	p := *lp.Thread
	m.threadParams = append(m.threadParams, p)
	return launchtest.Finish(lp, result, protocol.Thread{
		ID:           fmt.Sprintf("th-cloud-%d", len(m.threadParams)),
		HostID:       p.HostID,
		ProjectID:    p.ProjectID,
		WorktreeMode: p.WorktreeMode,
		Title:        p.Title,
		Status:       protocol.ThreadStatusWorking,
	}, m.launchErr)
}

// setupCalls returns the calls that do the work of a launch, which only the
// hub may do.
func (m *cloudLaunchMockBackend) setupCalls() []string {
	return slices.DeleteFunc(slices.Clone(m.rpcMethods), func(method string) bool {
		return !strings.HasPrefix(method, "sandbox.") && method != protocol.MethodProjectClone && method != protocol.MethodProjectCreate && method != protocol.MethodThreadCreate
	})
}

func TestHomeCloudSandboxHostOptionsAndAutoCreate(t *testing.T) {
	// 1. Zero configured sandbox providers: no Cloud option; bottom link is "Manage Sandboxes".
	t.Run("ZeroConfiguredProviders", func(t *testing.T) {
		mb := &cloudLaunchMockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		st.Hosts = []protocol.Host{
			{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
			{ID: "host-vps", Name: "Dev VPS", Kind: protocol.HostKindMachine, Enabled: true},
		}
		st.SandboxProviders = []protocol.SandboxProviderInfo{
			{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: false}},
		}
		st.SetProviders([]protocol.ProviderInfo{
			{
				ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
				Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
			},
		})

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.HomeView(st)
		}, 1280, 840)
		t.Cleanup(tt.Close)

		if err := tt.Click("Host: This machine"); err != nil {
			t.Fatalf("open Host menu: %v", err)
		}
		if tt.HasText("Cloud") || tt.HasText("+ New boat.dev sandbox…") {
			t.Fatalf("did not expect Cloud or legacy boat.dev item with 0 configured providers; texts=%q", tt.Texts())
		}
		if !tt.HasText("Manage Sandboxes") {
			t.Fatalf("expected 'Manage Sandboxes' footer item; texts=%q", tt.Texts())
		}
		if err := chooseMenuItem(tt, "Manage Sandboxes"); err != nil {
			t.Fatalf("choose Manage Sandboxes: %v", err)
		}
		rt := st.ActiveRoute()
		if rt.Kind != state.RouteSettings || rt.Section != "devices" || rt.SubPath != "" {
			t.Fatalf("Manage Sandboxes navigated to %+v, want Settings/devices with empty SubPath", rt)
		}
	})

	// 2. One configured sandbox provider: single "Cloud" option with "New boat.dev sandbox" subtitle,
	// auto-provisions sandbox before thread.create.
	t.Run("SingleConfiguredProviderAutoCreatesSandbox", func(t *testing.T) {
		mb := &cloudLaunchMockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		st.Hosts = []protocol.Host{
			{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
		}
		st.Projects = []protocol.Project{
			{ID: "proj-1", Name: "glitched-nova", RootPath: "/tmp/glitched-nova", DefaultBranch: "main"},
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

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.HomeView(st)
		}, 1280, 840)
		t.Cleanup(tt.Close)

		if err := tt.Click("Host: This machine"); err != nil {
			t.Fatalf("open Host menu: %v", err)
		}
		if !tt.HasText("Cloud") || !tt.HasText("New boat.dev sandbox") || !tt.HasText("Manage Sandboxes") {
			t.Fatalf("expected Cloud with 'New boat.dev sandbox' subtitle and Manage Sandboxes; texts=%q", tt.Texts())
		}
		if err := chooseMenuItem(tt, "Cloud"); err != nil {
			t.Fatalf("choose Cloud: %v", err)
		}
		tt.Frame()

		// Pill updates to Cloud, Model Picker stays populated, and provider.list is NOT fired for cloud:boat.
		if _, ok := tt.Find("Host: Cloud"); !ok {
			t.Fatalf("expected Host: Cloud pill after selecting Cloud; texts=%q", tt.Texts())
		}
		if !tt.HasText("Claude Opus 4.6") {
			t.Fatalf("expected Model Picker populated on Cloud host; texts=%q", tt.Texts())
		}
		for _, m := range mb.rpcMethods {
			if m == protocol.MethodProviderList {
				t.Fatalf("expected NO provider.list RPC for virtual cloud host, got %+v", mb.rpcMethods)
			}
		}

		// Existing hub project is selectable on Cloud, shows "Cloud sandbox" label,
		// and Project menu keeps "+ Add project…" visible.
		if !tt.HasText("Cloud sandbox") {
			t.Fatalf("expected 'Cloud sandbox' workspace label when project selected on Cloud; texts=%q", tt.Texts())
		}
		if err := tt.Click("Project: glitched-nova"); err != nil {
			t.Fatalf("open Project menu: %v", err)
		}
		if !tt.HasText("+ Add project…") {
			t.Fatalf("expected '+ Add project…' visible in Project menu for Cloud host; texts=%q", tt.Texts())
		}
		if err := chooseMenuItem(tt, "+ Add project…"); err != nil {
			t.Fatalf("choose '+ Add project…': %v", err)
		}
		tt.Frame()

		// Cloud "+ Add project…" opens unified AddProjectModal targeting the cloud host and selects the created project.
		if !st.AddProjectModal.Open || st.AddProjectModal.HostID != state.CloudProviderHostID(protocol.SandboxProviderBoat) || st.AddProjectModal.OnCreated == nil {
			t.Fatalf("expected AddProjectModal open for cloud:boat, got %+v", st.AddProjectModal)
		}
		cloudProj := protocol.Project{
			ID:            "proj-cloud-1",
			Name:          "repo",
			RepoIdentity:  "https://github.com/org/repo.git",
			DefaultBranch: "main",
		}
		st.UpsertProject(cloudProj)
		onCreated := st.AddProjectModal.OnCreated
		st.CloseAddProjectModal()
		onCreated(cloudProj)
		tt.Frame()

		if _, ok := tt.Find("Project: repo"); !ok {
			t.Fatalf("expected newly created cloud project selected ('Project: repo'); texts=%q", tt.Texts())
		}
		// Local host ProjectsForHost skips cloud-only projects without RootPath.
		if localProjs := st.ProjectsForHost(""); len(localProjs) != 1 || localProjs[0].ID != "proj-1" {
			t.Fatalf("expected local ProjectsForHost to exclude cloud-only project, got %+v", localProjs)
		}

		// Submit a prompt -> one launch request; the hub does the rest.
		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		tt.Type("Build cloud worker")
		tt.Frame()
		if err := tt.Click("Start"); err != nil {
			t.Fatalf("click Start: %v", err)
		}
		tt.Frame()

		if len(mb.threadParams) != 1 {
			t.Fatalf("expected 1 launch, got %+v", mb.threadParams)
		}
		if tp := mb.threadParams[0]; tp.HostID != "cloud:boat" || tp.ProjectID != "proj-cloud-1" || tp.BaseBranch != "" {
			t.Fatalf("unexpected launch params for cloud repo: %+v", tp)
		}
		if calls := mb.setupCalls(); len(calls) != 0 {
			t.Fatalf("setup belongs to the hub, but the app called %v", calls)
		}
	})

	// 3. Multiple configured sandbox providers: Cloud section with separate provider items and "Cloud · <provider>" pill.
	t.Run("MultipleConfiguredProvidersShowEachOption", func(t *testing.T) {
		mb := &cloudLaunchMockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		st.Hosts = []protocol.Host{
			{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
		}
		customCloud := protocol.SandboxProviderID("custom")
		st.SandboxProviders = []protocol.SandboxProviderInfo{
			{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
			{ID: customCloud, Name: "Custom", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
		}
		st.SetProviders([]protocol.ProviderInfo{
			{
				ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
				Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
			},
		})

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.HomeView(st)
		}, 1280, 840)
		t.Cleanup(tt.Close)

		if err := tt.Click("Host: This machine"); err != nil {
			t.Fatalf("open Host menu: %v", err)
		}
		for _, want := range []string{"Cloud", "boat.dev", "custom", "New cloud sandbox", "Manage Sandboxes"} {
			if !tt.HasText(want) {
				t.Fatalf("expected %q in multi-provider Host menu; texts=%q", want, tt.Texts())
			}
		}
		if err := chooseMenuItem(tt, "custom"); err != nil {
			t.Fatalf("choose custom: %v", err)
		}
		tt.Frame()

		if _, ok := tt.Find("Host: Cloud · custom"); !ok {
			t.Fatalf("expected 'Host: Cloud · custom' pill; texts=%q", tt.Texts())
		}

		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		tt.Type("Spin up custom box")
		tt.Frame()
		if err := tt.Click("Start"); err != nil {
			t.Fatalf("click Start: %v", err)
		}
		tt.Frame()

		if len(mb.threadParams) != 1 || mb.threadParams[0].HostID != "cloud:custom" {
			t.Fatalf("expected a launch on cloud:custom, got %+v", mb.threadParams)
		}
	})

	// 4. A failed launch is reported, and cleaning up is left to the hub.
	t.Run("FailedLaunchIsReported", func(t *testing.T) {
		mb := &cloudLaunchMockBackend{launchErr: errors.New("remote daemon unavailable")}
		st := state.NewAppState(mb)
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

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.HomeView(st)
		}, 1280, 840)
		t.Cleanup(tt.Close)

		if err := tt.Click("Host: This machine"); err != nil {
			t.Fatalf("open Host menu: %v", err)
		}
		if err := chooseMenuItem(tt, "Cloud"); err != nil {
			t.Fatalf("choose Cloud: %v", err)
		}
		tt.Frame()

		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		tt.Type("Launch cloud thread that fails")
		tt.Frame()
		if err := tt.Click("Start"); err != nil {
			t.Fatalf("click Start: %v", err)
		}
		tt.Frame()

		if calls := mb.setupCalls(); len(calls) != 0 {
			t.Fatalf("setup belongs to the hub, but the app called %v", calls)
		}
		if len(st.PendingLaunches) != 1 || !slices.ContainsFunc(st.Toasts, func(toast state.Toast) bool { return toast.Body == "remote daemon unavailable" }) {
			t.Fatalf("failed launch not reported: launches=%+v toasts=%+v", st.PendingLaunches, st.Toasts)
		}
	})

	// 5. HomeView falls back gracefully to Local when preselected/active host is deleted or a sandbox host.
	t.Run("HomeHostFallbackForDeletedOrSandboxHost", func(t *testing.T) {
		mb := &cloudLaunchMockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		st.Hosts = []protocol.Host{
			{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
			{ID: "host-vps", Name: "Dev VPS", Kind: protocol.HostKindMachine, Enabled: true},
			{ID: "host-sb-dead", Name: "hi", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusError},
		}
		st.SetProviders([]protocol.ProviderInfo{
			{
				ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
				Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
			},
		})
		st.Navigate(state.Route{Kind: state.RouteNew, ID: "host-sb-dead"})

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.HomeView(st)
		}, 1280, 840)
		t.Cleanup(tt.Close)

		if _, ok := tt.Find("Host: This machine"); !ok {
			t.Fatalf("expected HomeView to fall back to local host when routed to sandbox host; texts=%q", tt.Texts())
		}

		// Select paired remote machine Dev VPS, then remove it from st.Hosts -> falls back to local.
		if err := tt.Click("Host: This machine"); err != nil {
			t.Fatalf("open Host menu: %v", err)
		}
		if err := chooseMenuItem(tt, "Dev VPS"); err != nil {
			t.Fatalf("choose Dev VPS: %v", err)
		}
		tt.Frame()
		if _, ok := tt.Find("Host: Dev VPS"); !ok {
			t.Fatalf("expected Host: Dev VPS selected; texts=%q", tt.Texts())
		}
		st.RemoveHost("host-vps")
		tt.Frame()
		if _, ok := tt.Find("Host: This machine"); !ok {
			t.Fatalf("expected fallback to Host: This machine after Dev VPS removed; texts=%q", tt.Texts())
		}
	})
}

func TestHomeCloudPickerSupportsGeminiClaudeAndCodex(t *testing.T) {
	mb := &cloudLaunchMockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Preferences.DefaultProviderID = "antigravity"
	st.Preferences.DefaultModelID = "gemini-3-pro"
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID: "antigravity", Name: "Antigravity", Available: true, Authenticated: true, DefaultModel: "gemini-3-pro",
			Models: []protocol.ModelInfo{{ID: "gemini-3-pro", ProviderID: "antigravity", Name: "Gemini 3 Pro", Enabled: true, SupportsEffort: true}},
		},
		{
			ID: "claude", Name: "Claude Code CLI", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
		},
		{
			ID: "codex", Name: "Codex", Available: true, Authenticated: true, DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{{ID: "gpt-5.4", ProviderID: "codex", Name: "GPT-5.4", Enabled: true, SupportsEffort: true}},
		},
	})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(tt.Close)

	// On Local, default antigravity model is active.
	if !tt.HasText("Gemini 3 Pro") {
		t.Fatalf("expected Local HomeView to default to Gemini 3 Pro; texts=%q", tt.Texts())
	}

	// Switch Host to Docker -> labeled "Docker" / "New local Docker sandbox" (never "Cloud" / "New cloud sandbox")
	// and keeps Gemini 3 Pro active and selectable!
	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	if !tt.HasText("Docker") || !tt.HasText("New local Docker sandbox") {
		t.Fatalf("expected Docker menu item with 'New local Docker sandbox'; texts=%q", tt.Texts())
	}
	if tt.HasText("New cloud sandbox") {
		t.Fatalf("expected Docker-only menu never to show 'New cloud sandbox'; texts=%q", tt.Texts())
	}
	if err := chooseMenuItem(tt, "Docker"); err != nil {
		t.Fatalf("choose Docker: %v", err)
	}
	tt.Frame()

	if _, ok := tt.Find("Host: Docker"); !ok {
		t.Fatalf("expected 'Host: Docker' pill selected; texts=%q", tt.Texts())
	}
	if !tt.HasText("Gemini 3 Pro") {
		t.Fatalf("expected Docker HomeView to keep Gemini 3 Pro selectable; texts=%q", tt.Texts())
	}

	// Open Model Picker on Docker sandbox -> Anthropic, OpenAI, AND Antigravity (Gemini) are all selectable,
	// with no "Local Mac only" blocking wall.
	if err := tt.Click("Model: Gemini 3 Pro"); err != nil {
		t.Fatalf("open Model picker: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Antigravity") || !tt.HasText("Anthropic") || !tt.HasText("OpenAI") {
		t.Fatalf("expected Antigravity, Anthropic, and OpenAI in Docker sandbox model picker; texts=%q", tt.Texts())
	}
	if tt.HasText("Local Mac only") || tt.HasText("Gemini runs on Local Mac") {
		t.Fatalf("expected no Local Mac only blocking wall on Docker sandbox; texts=%q", tt.Texts())
	}
	if err := tt.Click("OpenAI"); err != nil {
		t.Fatalf("click OpenAI family: %v", err)
	}
	tt.Frame()
	if !tt.HasText("GPT-5.4") {
		t.Fatalf("expected GPT-5.4 selectable under OpenAI on Docker; texts=%q", tt.Texts())
	}
	if err := tt.Click("Anthropic"); err != nil {
		t.Fatalf("click Anthropic family: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Claude Opus 4.6") {
		t.Fatalf("expected Claude Opus 4.6 selectable under Anthropic on Docker; texts=%q", tt.Texts())
	}
	if err := tt.Click("Antigravity"); err != nil {
		t.Fatalf("click Antigravity family: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Gemini 3 Pro"); err != nil {
		t.Fatalf("select Gemini 3 Pro on Docker: %v", err)
	}
	// Close model picker popover before typing & submitting.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Submitting a Docker sandbox thread sends ProviderID="antigravity" and ModelID="gemini-3-pro".
	if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatalf("focus composer: %v", err)
	}
	tt.Type("Build inside Docker sandbox with Gemini")
	tt.Frame()
	if err := tt.Click("Start"); err != nil {
		t.Fatalf("click Start: %v", err)
	}
	tt.Frame()

	if len(mb.threadParams) != 1 || mb.threadParams[0].ProviderID != "antigravity" || mb.threadParams[0].ModelID != "gemini-3-pro" {
		t.Fatalf("expected Docker thread launch with antigravity/gemini-3-pro, got %+v", mb.threadParams)
	}
}

func TestModelPickerSandboxAntigravityUnauthenticatedHint(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()
	const sandboxHostID = "host-sb-docker-1"
	const threadID = "th-sb-agy-unauth"
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
		{
			ID: sandboxHostID, Name: "Docker Sandbox", Kind: protocol.HostKindSandbox, Status: protocol.HostStatusOnline,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "sb-1"},
		},
	}
	st.SetHostProviders(sandboxHostID, []protocol.ProviderInfo{
		{
			ID: "claude", Name: "Claude Code CLI", HostID: sandboxHostID, Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Models: []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", HostID: sandboxHostID, Name: "Claude Opus 4.6", Enabled: true}},
		},
		{
			ID: "codex", Name: "Codex", HostID: sandboxHostID, Available: true, Authenticated: true, DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{{ID: "gpt-5.4", ProviderID: "codex", HostID: sandboxHostID, Name: "GPT-5.4", Enabled: true}},
		},
		{
			ID: "antigravity", Name: "Antigravity", HostID: sandboxHostID, Available: true, Authenticated: false,
		},
	})
	st.Threads = []protocol.Thread{
		{
			ID: threadID, Title: "Docker Thread", HostID: sandboxHostID,
			ProviderID: "claude", ModelID: "claude-opus-4-6",
			Status: protocol.ThreadStatusIdle, UpdatedAt: now,
		},
	}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: threadID})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, threadID)
	}, 1280, 840)
	t.Cleanup(tt.Close)
	tt.Frame()

	if err := tt.Click("Model: Claude Opus 4.6"); err != nil {
		t.Fatalf("open Model picker: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Antigravity") || !tt.HasText("Sign in required") {
		t.Fatalf("expected Antigravity with 'Sign in required' subtitle on unauthenticated sandbox host; texts=%q", tt.Texts())
	}
	if tt.HasText("Local Mac only") || tt.HasText("Gemini runs on Local Mac") {
		t.Fatalf("expected no Local Mac only wall for unauthenticated sandbox antigravity; texts=%q", tt.Texts())
	}
	if err := tt.Click("Antigravity"); err != nil {
		t.Fatalf("click Antigravity family: %v", err)
	}
	tt.Frame()
	for _, want := range []string{
		"Antigravity isn't signed in on this sandbox",
		"The hub's sign-in isn't shared with sandboxes. Run agy acp --login in this sandbox's terminal.",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected sign-in note %q; texts=%q", want, tt.Texts())
		}
	}
}

func TestTimelineRendersErrorAssistantMessagesVisibly(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()
	const tid = "th-err-vis"
	st.Threads = []protocol.Thread{
		{ID: tid, Title: "Error Visibility", Status: protocol.ThreadStatusIdle, UpdatedAt: now},
	}
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID: "m-err-text", ThreadID: tid, Role: protocol.RoleAssistant, Status: "error",
			Text: "Provider binary agy not found in Linux sandbox", CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "m-err-part", ThreadID: tid, Role: protocol.RoleAssistant, Status: "error",
			Parts: []protocol.ContentPart{{Type: "error", Text: "Sandbox container exited unexpectedly"}}, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: "m-err-empty", ThreadID: tid, Role: protocol.RoleAssistant, Status: "error",
			CreatedAt: now, UpdatedAt: now,
		},
	}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 1024, 720)
	t.Cleanup(tt.Close)
	tt.Frame()

	for _, want := range []string{
		"Provider binary agy not found in Linux sandbox",
		"Sandbox container exited unexpectedly",
		"An unexpected error occurred during this run.",
		"Retry",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected error message text %q rendered visibly in desktop timeline; texts=%q", want, tt.Texts())
		}
	}
}

func TestChatViewActionableErrorBannerRetryModelsAndDelete(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	now := time.Now()

	const capID = "cap-err-chat"
	st.UpsertThread(protocol.Thread{
		ID:        capID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Broken Captain",
		Status:    protocol.ThreadStatusError,
		UpdatedAt: now,
	})
	st.ThreadErrors[capID] = "provider binary not available: claude not found in PATH"
	st.ActiveMessages[capID] = []protocol.Message{
		{ID: "u-cap-1", ThreadID: capID, Role: protocol.RoleUser, Status: "complete", Text: "Start work", CreatedAt: now, UpdatedAt: now},
	}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: capID})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, capID)
	}, 1024, 760)
	t.Cleanup(tt.Close)
	tt.Frame()

	for _, want := range []string{
		"Captain failed",
		"provider binary not available: claude not found in PATH",
		"Provider CLI is unavailable on this host.",
		"Retry",
		"Models & Providers",
		"Delete Captain",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in ChatView error banner; texts=%q", want, tt.Texts())
		}
	}

	// 1. Clicking Models & Providers navigates to Settings -> models.
	if err := tt.Click("Models & Providers"); err != nil {
		t.Fatalf("click Models & Providers: %v", err)
	}
	if st.ActiveRoute().Kind != state.RouteSettings || st.ActiveRoute().Section != "models" {
		t.Fatalf("expected RouteSettings{Section: models}, got %+v", st.ActiveRoute())
	}

	// 2. Navigate back and click Retry -> invokes MethodMessageRetry.
	st.Navigate(state.Route{Kind: state.RouteThread, ID: capID})
	tt.Frame()
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click Retry on error banner: %v", err)
	}
	tt.Frame()
	if !slices.Contains(mb.calledMethods, protocol.MethodMessageRetry) {
		t.Fatalf("expected MethodMessageRetry called, got %v", mb.calledMethods)
	}

	// 3. Restore error state and click Delete Captain -> invokes MethodThreadDelete, removes Captain, navigates to RouteNew.
	st.SetThreadStatus(capID, protocol.ThreadStatusError)
	st.ThreadErrors[capID] = "sandbox docker unreachable"
	tt.Frame()
	if tt.HasText("Models & Providers") {
		t.Fatalf("did not expect Models & Providers button for sandbox error; texts=%q", tt.Texts())
	}
	if err := tt.Click("Delete Captain"); err != nil {
		t.Fatalf("click Delete Captain: %v", err)
	}
	tt.Frame()
	if !slices.Contains(mb.calledMethods, protocol.MethodThreadDelete) {
		t.Fatalf("expected MethodThreadDelete called, got %v", mb.calledMethods)
	}
	if len(st.Captains) != 0 || len(st.Threads) != 0 {
		t.Fatalf("expected Captain removed from state, got captains=%d threads=%d", len(st.Captains), len(st.Threads))
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected RouteNew after deleting active Captain, got %+v", st.ActiveRoute())
	}
}

func TestChatViewSetupProgressCardAndRetryDismiss(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.SetProviders([]protocol.ProviderInfo{
		{
			ID:            "claude",
			Name:          "Claude Code",
			Available:     true,
			Authenticated: true,
			DefaultModel:  "claude-opus-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true},
			},
		},
	})

	pendingID := st.NextPendingLaunchID()
	now := time.Now()
	retried := 0
	pl := &state.PendingLaunch{
		ID:            pendingID,
		Kind:          protocol.ThreadKindThread,
		Title:         "Ship auth middleware",
		HostID:        "cloud:docker",
		HostLabel:     "Cloud · Docker",
		ProjectID:     "proj-1",
		ProjectName:   "glitched-nova",
		WorktreeMode:  "checkout",
		Branch:        "main",
		ProviderID:    "claude",
		ModelID:       "claude-opus-4-6",
		InitialPrompt: "Add JWT middleware and tests",
		StartedAt:     now.Add(-5 * time.Second),
		Steps: []state.LaunchStep{
			{Key: "sandbox", Label: "Setting up Docker sandbox", Detail: "Container started", Status: state.LaunchStepDone, StartedAt: now.Add(-5 * time.Second), EndedAt: now.Add(-2 * time.Second)},
			{Key: "clone_repo", Label: "Cloning glitched-nova", Detail: "Fetching origin/main", Status: state.LaunchStepRunning, StartedAt: now.Add(-2 * time.Second)},
			{Key: "create_thread", Label: "Starting thread", Status: state.LaunchStepPending},
		},
		RetryFn: func() {
			retried++
		},
	}
	st.StartPendingLaunch(pl)

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, pendingID)
	}, 1024, 760)
	t.Cleanup(tt.Close)
	tt.Frame()

	// 1. Must NOT call ListMessages on a pending launch ID.
	if slices.Contains(mb.calledMethods, protocol.MethodMessageList) {
		t.Fatalf("expected ListMessages skipped for pending ID, got calls=%v", mb.calledMethods)
	}

	// 2. Renders initial prompt, live Setup Progress Card header, metadata chips, steps, detail, and disabled composer placeholder.
	for _, want := range []string{
		"Add JWT middleware and tests",
		"Setting up Cloud · Docker…",
		"glitched-nova",
		"Claude Opus 4.6",
		"Setting up Docker sandbox",
		"Cloning glitched-nova",
		"Fetching origin/main",
		"Starting thread",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in pending ChatView; texts=%q", want, tt.Texts())
		}
	}
	if _, ok := tt.Find("Setting up environment…"); !ok {
		t.Fatalf("expected disabled composer placeholder 'Setting up environment…'; texts=%q", tt.Texts())
	}

	// 3. Dynamic granular daemon sub-step renders live on next frame.
	rec := protocol.Launch{Steps: pl.Steps}
	rec.SetStep("bootstrap_novad", "Bootstrapping novad", "Installing daemon binary", state.LaunchStepRunning, "", time.Now())
	pl.Steps = rec.Steps
	st.Touch(state.DomainThreads, state.DomainMessages)
	tt.Frame()
	if !tt.HasText("Bootstrapping novad") || !tt.HasText("Installing daemon binary") {
		t.Fatalf("expected granular sub-step rendered live; texts=%q", tt.Texts())
	}

	// 4. Failing the pending launch renders exact error, recovery hint, Retry, and Dismiss buttons.
	st.FailPendingLaunch(pendingID, "docker daemon connection refused")
	tt.Frame()
	for _, want := range []string{
		"Setup failed",
		"docker daemon connection refused",
		"Sandbox or host could not be reached.",
		"Retry",
		"Dismiss",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in failed Setup Progress Card; texts=%q", want, tt.Texts())
		}
	}

	// 5. Clicking Retry invokes RetryFn.
	if err := tt.Click("Retry"); err != nil {
		t.Fatalf("click Retry failed: %v", err)
	}
	if retried != 1 {
		t.Fatalf("expected RetryFn invoked once, got %d", retried)
	}

	// 6. Clicking Dismiss removes the pending launch & navigates back to RouteNew.
	if err := tt.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss failed: %v", err)
	}
	if st.PendingLaunch(pendingID) != nil {
		t.Fatal("expected pending launch removed after Dismiss")
	}
	if st.ActiveRoute().Kind != state.RouteNew {
		t.Fatalf("expected RouteNew after Dismiss, got %+v", st.ActiveRoute())
	}
}

func TestDevinNeedsYouClarifyCardOptionsOtherDismissAndConfirm(t *testing.T) {
	mb := &mockBackend{}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	tid := "th-devin-clarify"
	now := time.Now()

	st.UpsertThread(protocol.Thread{
		ID:             tid,
		Title:          "Devin Needs You",
		Status:         protocol.ThreadStatusWaiting,
		NeedsAttention: true,
		CreatedAt:      now,
		UpdatedAt:      now,
	})
	st.ActiveRequests[tid] = []protocol.RuntimeRequest{
		{
			ID:          "req-ask-1",
			ThreadID:    tid,
			Kind:        protocol.RequestKindClarify,
			Status:      protocol.RequestStatusPending,
			Title:       "Choose caching strategy",
			Description: "Select how session tokens should be cached across restarts.",
			CreatedAt:   now.Add(-5 * time.Minute),
			Questions: []protocol.ClarifyQuestion{
				{
					ID:         "q-cache",
					Prompt:     "Which cache store should we use?",
					AllowOther: true,
					Options: []protocol.ClarifyOption{
						{ID: "redis", Label: "Redis cluster", Description: "Shared across nodes", Recommended: true},
						{ID: "memory", Label: "In-memory LRU", Description: "Fast single-node default"},
					},
				},
			},
		},
		{
			ID:          "req-ask-2",
			ThreadID:    tid,
			Kind:        protocol.RequestKindClarify,
			Status:      protocol.RequestStatusPending,
			Title:       "Confirm rollback window",
			Description: "Pick how long to keep old snapshots.",
			CreatedAt:   now.Add(-2 * time.Hour),
			Questions: []protocol.ClarifyQuestion{
				{
					ID:         "q-window",
					Prompt:     "Retention period?",
					AllowOther: true,
					Options: []protocol.ClarifyOption{
						{ID: "7d", Label: "7 days", Recommended: true},
						{ID: "30d", Label: "30 days"},
					},
				},
			},
		},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 900)
	t.Cleanup(tt.Close)

	// 1. Verify header, counter, title, relative time, description, lettered options, Recommended, Other, Dismiss, Confirm.
	for _, want := range []string{
		"Needs you",
		"1/2",
		"Choose caching strategy",
		"5m ago",
		"Select how session tokens should be cached across restarts.",
		"A",
		"Redis cluster",
		"· Recommended",
		"Shared across nodes",
		"B",
		"In-memory LRU",
		"C",
		"Other",
		"Dismiss",
		"Confirm",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in Devin Needs You card; texts=%q", want, tt.Texts())
		}
	}

	// 2. Confirm is disabled until an option is selected.
	readCard(tt)
	_ = tt.Click("Confirm")
	if len(mb.resolvedRequests) != 0 {
		t.Fatalf("expected Confirm disabled with no selection, got %+v", mb.resolvedRequests)
	}

	// 3. Cycle to 2/2 with Next button and dismiss it with Decision="dismiss".
	if err := tt.Click("Next"); err != nil {
		t.Fatalf("click cycler Next failed: %v", err)
	}
	if !tt.HasText("2/2") || !tt.HasText("Confirm rollback window") || !tt.HasText("2h ago") {
		t.Fatalf("expected second request after clicking Next; texts=%q", tt.Texts())
	}
	readCard(tt)
	if err := tt.Click("Dismiss"); err != nil {
		t.Fatalf("click Dismiss failed: %v", err)
	}
	if len(mb.resolvedRequests) != 1 || mb.resolvedRequests[0].ID != "req-ask-2" || mb.resolvedRequests[0].Resolution.Decision != "dismiss" {
		t.Fatalf("expected req-ask-2 dismissed with Decision=dismiss, got %+v", mb.resolvedRequests)
	}

	// 4. Back on req-ask-1 (now 1/1): select Option B via letter hotkey 'b' and press Enter to confirm.
	if !tt.HasText("1/1") || !tt.HasText("Choose caching strategy") {
		t.Fatalf("expected req-ask-1 active as 1/1; texts=%q", tt.Texts())
	}
	readCard(tt)
	tt.Key(0, ui.KeyB)
	tt.Key(0, ui.KeyEnter)
	if len(mb.resolvedRequests) != 2 || mb.resolvedRequests[1].ID != "req-ask-1" || mb.resolvedRequests[1].Resolution.Decision != "confirm" {
		t.Fatalf("expected req-ask-1 confirmed via KeyB + Enter, got %+v", mb.resolvedRequests)
	}
	gotAns := mb.resolvedRequests[1].Resolution.Answers["q-cache"]
	if len(gotAns) != 1 || gotAns[0] != "memory" {
		t.Fatalf("expected answer 'memory', got %+v", gotAns)
	}

	// 5. Selecting Other opens inline TextInput and accepts custom text without A-Z stealing focus.
	st.ActiveRequests[tid] = append(st.ActiveRequests[tid], protocol.RuntimeRequest{
		ID:        "req-ask-other",
		ThreadID:  tid,
		Kind:      protocol.RequestKindClarify,
		Status:    protocol.RequestStatusPending,
		Title:     "Custom target",
		CreatedAt: now,
		Questions: []protocol.ClarifyQuestion{
			{
				ID:         "q-custom",
				AllowOther: true,
				Options:    []protocol.ClarifyOption{{ID: "a1", Label: "Alpha"}},
			},
		},
	})
	st.Touch(state.DomainData)
	tt.Frame()
	// The Other label must line up with the option labels, not sit centered.
	alphaRect, okAlpha := tt.Find("Alpha")
	otherRect, okOther := tt.Find("Other")
	if !okAlpha || !okOther {
		t.Fatalf("expected Alpha and Other labels; texts=%q", tt.Texts())
	}
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 980
	alphaInk := firstLabelInkX(img, alphaRect, scale)
	otherInk := firstLabelInkX(img, otherRect, scale)
	if alphaInk < 0 || otherInk < 0 {
		t.Fatalf("could not find label ink: alpha=%d other=%d", alphaInk, otherInk)
	}
	if d := otherInk - alphaInk; d < -2 || d > 2 {
		t.Fatalf("Other label starts at x=%d, option label at x=%d; want aligned", otherInk, alphaInk)
	}
	if err := tt.Click("Other"); err != nil {
		t.Fatalf("click Other failed: %v", err)
	}
	if _, ok := tt.Find("Type a custom answer..."); !ok {
		t.Fatalf("expected inline Other text input visible; texts=%q", tt.Texts())
	}
	tt.Type("badgerdb")
	readCard(tt)
	if err := tt.Click("Confirm"); err != nil {
		t.Fatalf("click Confirm with Other answer failed: %v", err)
	}
	if len(mb.resolvedRequests) != 3 || mb.resolvedRequests[2].ID != "req-ask-other" || mb.resolvedRequests[2].Resolution.Decision != "confirm" {
		t.Fatalf("expected req-ask-other confirmed, got %+v", mb.resolvedRequests)
	}
	if got := mb.resolvedRequests[2].Resolution.Answers["q-custom"]; len(got) != 1 || got[0] != "badgerdb" {
		t.Fatalf("expected custom answer 'badgerdb', got %+v", got)
	}
}

func TestNotificationTurnItemCardAndOpenCrewThread(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "cap-notif-1"
	crewID := "thr-crew-auth"
	now := time.Now()

	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Main Captain", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.UpsertThread(protocol.Thread{ID: crewID, Kind: protocol.ThreadKindThread, Title: "Auth Worker", CaptainID: tid, Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)

	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Coordinate auth refresh", CreatedAt: now, UpdatedAt: now},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "tool-1",
			ThreadID:      tid,
			Kind:          protocol.TurnItemCommand,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "bash",
			Title:         "Run unit tests",
			OutputPreview: "PASS",
			CreatedAt:     now,
		},
		{
			ID:            "ntf-crew-1",
			ThreadID:      tid,
			Kind:          protocol.TurnItemKindNotification,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "agent_notification",
			Title:         "Agent completed: Auth Worker",
			InputSummary:  `{"fromThreadId":"thr-crew-auth","fromTitle":"Auth Worker","status":"completed","summary":"Full summary: rotated OAuth tokens and passed 18 tests.","branch":"feat/oauth"}`,
			OutputPreview: "Short preview: OAuth tokens rotated.",
			CreatedAt:     now,
		},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 900)
	t.Cleanup(tt.Close)

	// Notification card is rendered standalone (NOT hidden inside collapsed 1-item tool cluster).
	if !tt.HasText("Ran a command") {
		t.Fatalf("expected only 1 normal tool action in ActivityCluster; texts=%q", tt.Texts())
	}
	if !tt.HasText("Agent completed: Auth Worker") || !tt.HasText("Completed") || !tt.HasText("Short preview: OAuth tokens rotated.") {
		t.Fatalf("expected collapsed notification card with title, status badge, and preview; texts=%q", tt.Texts())
	}
	if tt.HasText("Open crew thread") {
		t.Fatalf("expected Open crew thread hidden while notification card is collapsed; texts=%q", tt.Texts())
	}

	// Click notification header to expand -> reveals full summary and Open crew thread button.
	if err := tt.Click("Agent completed: Auth Worker"); err != nil {
		t.Fatalf("click notification header to expand failed: %v", err)
	}
	if !tt.HasText("Full summary: rotated OAuth tokens and passed 18 tests.") || !tt.HasText("Open crew thread") {
		t.Fatalf("expected expanded notification body and Open crew thread button; texts=%q", tt.Texts())
	}

	// Clicking Open crew thread focuses fromThreadId.
	if err := tt.Click("Open crew thread"); err != nil {
		t.Fatalf("click Open crew thread failed: %v", err)
	}
	if st.ActiveRoute().Kind != state.RouteThread || st.ActiveRoute().ID != crewID {
		t.Fatalf("expected Open crew thread to navigate to %q, got %+v", crewID, st.ActiveRoute())
	}
}

func TestNotificationCardRendersMarkdownSummary(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "cap-notif-md"
	now := time.Now()

	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Main Captain", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Coordinate", CreatedAt: now, UpdatedAt: now},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID:           "ntf-md-1",
		ThreadID:     tid,
		Kind:         protocol.TurnItemKindNotification,
		Phase:        protocol.TurnPhaseDone,
		ToolName:     "agent_notification",
		Title:        "Subagent completed: Stash Worker",
		InputSummary: `{"fromThreadId":"thr-crew-stash","status":"completed","summary":"Replaced ` + "`git stash`" + ` with **WIP commits**:\n\n- first change\n- second change","branch":"fix/stash"}`,
		CreatedAt:    now,
	}}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	noMarkers := func(phase string) {
		t.Helper()
		for _, txt := range tt.Texts() {
			if strings.ContainsAny(txt, "`*") {
				t.Fatalf("%s notification card shows raw Markdown marker in %q; texts=%q", phase, txt, tt.Texts())
			}
		}
	}

	if !tt.HasText("Replaced git stash with WIP commits: first change second change") {
		t.Fatalf("expected plain-text collapsed preview; texts=%q", tt.Texts())
	}
	noMarkers("collapsed")

	if err := tt.Click("Subagent completed: Stash Worker"); err != nil {
		t.Fatalf("expand notification card: %v", err)
	}
	joined := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"git stash", "WIP commits", "first change", "second change", "Branch: fix/stash", "Open crew thread"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in expanded notification card; texts=%q", want, tt.Texts())
		}
	}
	noMarkers("expanded")
}

// Successful crew runs and agent updates, also those that need the Captain,
// reach the Captain but show the user nothing. Failures keep their cards.
func TestRoutineCrewReportsShowNoCard(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "cap-quiet"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Captain", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "complete", Text: "First reply.", CreatedAt: now, UpdatedAt: now},
		{ID: "a2", ThreadID: tid, Role: protocol.RoleAssistant, Status: "complete", Text: "Second reply.", CreatedAt: now.Add(time.Minute), UpdatedAt: now.Add(time.Minute)},
	}
	for i, title := range []string{"Crew completed: Alpha", "3 crew runs completed", "Crew failed: Beta", "Agent update (needs_you): Gamma", "Subagent completed: Delta", "Agent update (working): Epsilon", "Agent update (final): Zeta"} {
		phase := protocol.TurnPhaseDone
		if strings.HasPrefix(title, "Crew failed") {
			phase = protocol.TurnPhaseFailed
		}
		st.ActiveTurnItems[tid] = append(st.ActiveTurnItems[tid], protocol.TurnItem{
			ID: fmt.Sprintf("ntf-%d", i), ThreadID: tid, Kind: protocol.TurnItemKindNotification, Phase: phase,
			ToolName: "agent_notification", Title: title, CreatedAt: now.Add(30 * time.Second),
		})
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 1200)
	t.Cleanup(tt.Close)
	tt.Frame()

	for _, gone := range []string{"Crew completed: Alpha", "3 crew runs completed", "Agent update (working): Epsilon", "Agent update (final): Zeta", "Agent update (needs_you): Gamma"} {
		if tt.HasText(gone) {
			t.Errorf("%q must not show; texts=%q", gone, tt.Texts())
		}
	}
	for _, want := range []string{"First reply.", "Second reply.", "Crew failed: Beta", "Subagent completed: Delta"} {
		if !tt.HasText(want) {
			t.Errorf("%q must show; texts=%q", want, tt.Texts())
		}
	}
	if len(st.ActiveTurnItems[tid]) != 7 {
		t.Errorf("hiding cards must not drop saved items, have %d", len(st.ActiveTurnItems[tid]))
	}
}

func TestHTMLVisualCardOpensPreviewPane(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "th-visual-1"
	now := time.Now()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "pipeline-diagram.html")
	if err := os.WriteFile(file, []byte("<p>visual"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.UpsertThread(protocol.Thread{ID: tid, WorktreePath: root, Title: "Visual Architecture", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "Diagram the request pipeline", CreatedAt: now, UpdatedAt: now},
	}
	fileURL := "file://" + file
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "ti-vis-1",
			ThreadID:      tid,
			Kind:          protocol.TurnItemMCPTool,
			Phase:         protocol.TurnPhaseDone,
			ToolName:      "html_render",
			Title:         "html_render",
			OutputPreview: `{"kind":"html_visual","id":"html_pipe_1","title":"Request Pipeline","description":"Interactive trace of RPC dispatch stages","fileUrl":"` + fileURL + `","artifactPath":"` + file + `"}`,
			CreatedAt:     now,
		},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 980, 900)
	t.Cleanup(tt.Close)

	// Rendered inline as an HTML Visual Card, NOT hidden in a collapsed tool cluster.
	for _, want := range []string{"Interactive Visual", "Request Pipeline", "Interactive trace of RPC dispatch stages", "Open Visual"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in inline HTML Visual Card; texts=%q", want, tt.Texts())
		}
	}
	if tt.HasText("Used a tool") {
		t.Fatalf("expected html_render NOT buried in ActivityCluster; texts=%q", tt.Texts())
	}

	// Clicking "Open Visual" opens PanePreview with the artifact URL.
	if err := tt.Click("Open Visual"); err != nil {
		t.Fatalf("click Open Visual failed: %v", err)
	}
	if st.PreviewURLs[tid] != fileURL {
		t.Fatalf("expected st.PreviewURLs[%q] = %q, got %q", tid, fileURL, st.PreviewURLs[tid])
	}
	layout := st.LayoutForThread(tid)
	activeLeaf := layout.Root.FindNode(layout.ActivePaneID)
	if activeLeaf == nil || activeLeaf.ActiveTab() == nil {
		t.Fatalf("expected active leaf after Open Visual, got %+v", layout)
	}
	tab := activeLeaf.ActiveTab()
	if tab.Kind != state.PanePreview || tab.Path != fileURL || tab.Title != "Request Pipeline" {
		t.Fatalf("expected PanePreview tab with artifact URL, got %+v", tab)
	}
}

func TestTimelineCollapsesCaptainBootstrapPrompt(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	const capID = "cap-boot-collapse"
	const bootText = "You have been launched as a Nova Captain. Coordinate crew agents, inspect status, and summarize progress."
	st.UpsertThread(protocol.Thread{
		ID:        capID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Release Captain",
		Status:    protocol.ThreadStatusIdle,
		UpdatedAt: now,
	})
	st.ActiveMessages[capID] = []protocol.Message{
		{
			ID:        "msg-cap-boot-1",
			ThreadID:  capID,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      bootText,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "msg-cap-reply-1",
			ThreadID:  capID,
			Role:      protocol.RoleAssistant,
			Status:    "complete",
			Text:      "Captain ready and standing by.",
			CreatedAt: now.Add(time.Second),
			UpdatedAt: now.Add(time.Second),
		},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, capID)
	}, 1024, 720)
	t.Cleanup(tt.Close)
	tt.Frame()

	// Collapsed by default: quiet pill shown, full instruction text hidden, no user bubble actions.
	if !tt.HasText("Captain initialized") || !tt.HasText("Show instructions") {
		t.Fatalf("expected collapsed Captain bootstrap pill; texts=%q", tt.Texts())
	}
	if tt.HasText("You have been launched as a Nova Captain") {
		t.Fatalf("expected Captain bootstrap instructions hidden while collapsed; texts=%q", tt.Texts())
	}
	for _, forbidden := range []string{"Edit", "Retry", "Fork here"} {
		if tt.HasText(forbidden) {
			t.Fatalf("expected no user-bubble action %q for Captain bootstrap message; texts=%q", forbidden, tt.Texts())
		}
	}

	// Clicking the pill expands the read-only note box without user-bubble actions.
	if err := tt.Click("✦ Captain initialized · Show instructions ▸"); err != nil {
		t.Fatalf("click bootstrap disclosure pill: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Hide instructions") || !tt.HasText(bootText) {
		t.Fatalf("expected expanded Captain bootstrap instructions; texts=%q", tt.Texts())
	}
	for _, forbidden := range []string{"Edit", "Retry", "Fork here"} {
		if tt.HasText(forbidden) {
			t.Fatalf("expected no user-bubble action %q when bootstrap is expanded; texts=%q", forbidden, tt.Texts())
		}
	}

	// Clicking again collapses back.
	if err := tt.Click("✦ Captain initialized · Hide instructions ▾"); err != nil {
		t.Fatalf("collapse bootstrap disclosure pill: %v", err)
	}
	tt.Frame()
	if tt.HasText(bootText) || !tt.HasText("Show instructions") {
		t.Fatalf("expected Captain bootstrap collapsed again; texts=%q", tt.Texts())
	}
}

func TestHomeHostMenuSplitsDockerFromRemoteCloudProviders(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.Hosts = []protocol.Host{
		{ID: "local", Name: "This machine", Kind: protocol.HostKindLocal, IsLocal: true},
	}
	st.Projects = []protocol.Project{
		{ID: "p-1", Name: "nova", RootPath: "/tmp/nova", DefaultBranch: "main"},
	}
	st.SandboxProviders = []protocol.SandboxProviderInfo{
		{ID: protocol.SandboxProviderDocker, Name: "Docker", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
		{ID: protocol.SandboxProviderBoat, Name: "boat.dev", Credentials: protocol.SandboxCredentialStatus{Configured: true}},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.HomeView(st)
	}, 1280, 840)
	t.Cleanup(tt.Close)

	if err := tt.Click("Host: This machine"); err != nil {
		t.Fatalf("open Host menu: %v", err)
	}
	for _, want := range []string{"Docker", "New local Docker sandbox", "Cloud", "New boat.dev sandbox"} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in split Docker+Cloud Host menu; texts=%q", want, tt.Texts())
		}
	}
	if err := chooseMenuItem(tt, "Docker"); err != nil {
		t.Fatalf("choose Docker: %v", err)
	}
	tt.Frame()
	if _, ok := tt.Find("Host: Docker"); !ok {
		t.Fatalf("expected 'Host: Docker' pill; texts=%q", tt.Texts())
	}
	if !tt.HasText("Local Docker sandbox") || tt.HasText("Cloud sandbox") {
		t.Fatalf("expected 'Local Docker sandbox' workspace label (not 'Cloud sandbox'); texts=%q", tt.Texts())
	}
}

func TestTimelineMarkdownThreadLinksAndEntityLinks(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	const activeID = "th-1"
	const workerID = "th-2"
	const captainID = "cap-1"

	st.UpsertThread(protocol.Thread{ID: activeID, Code: "THR-1", Title: "Main Thread", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.UpsertThread(protocol.Thread{ID: workerID, Code: "THR-2", Title: "Auth Worker", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.UpsertThread(protocol.Thread{ID: captainID, Code: "CAP-12", Kind: protocol.ThreadKindCaptain, Title: "Release Captain", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(activeID)

	st.ActiveMessages[activeID] = []protocol.Message{
		{
			ID:       "msg-links-1",
			ThreadID: activeID,
			Role:     protocol.RoleAssistant,
			Status:   "complete",
			Text: "Delegated to [Worker Link](nova://thread/th-2), inline `th-2`, captain `CAP-12`, and plain `plainIdentifier`.\n\n" +
				"Also check [Issue Seven](nova://issues/CAP-7) and [Demo File](file:///tmp/demo/main.go#L10-L20).",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, activeID)
	}, 980, 900)
	t.Cleanup(tt.Close)

	// 1. Clicking explicit [Worker Link](nova://thread/th-2) opens RouteThread for th-2.
	if err := clickMarkdownLink(tt, "Worker Link"); err != nil {
		t.Fatalf("click Worker Link failed: %v in %q", err, tt.Texts())
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != workerID {
		t.Fatalf("expected RouteThread %q after clicking Worker Link, got %+v", workerID, got)
	}

	// 2. Clicking inline code `th-2` opens RouteThread for th-2.
	st.OpenOrFocusThread(activeID)
	tt.Frame()
	if err := clickMarkdownLink(tt, "th-2"); err != nil {
		t.Fatalf("click inline code th-2 failed: %v in %q", err, tt.Texts())
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != workerID {
		t.Fatalf("expected RouteThread %q after clicking inline code th-2, got %+v", workerID, got)
	}

	// 3. Clicking inline code Captain code `CAP-12` resolves to canonical captain ID.
	st.OpenOrFocusThread(activeID)
	tt.Frame()
	if err := clickMarkdownLink(tt, "CAP-12"); err != nil {
		t.Fatalf("click inline code CAP-12 failed: %v in %q", err, tt.Texts())
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != captainID {
		t.Fatalf("expected RouteThread %q after clicking CAP-12, got %+v", captainID, got)
	}

	// 4. Ordinary inline code `plainIdentifier` is NOT linkified.
	st.OpenOrFocusThread(activeID)
	tt.Frame()
	if err := clickMarkdownLink(tt, "plainIdentifier"); err == nil {
		t.Fatalf("expected plainIdentifier not to be clickable as a thread link")
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteThread || got.ID != activeID {
		t.Fatalf("expected route to remain on %q, got %+v", activeID, got)
	}

	// 5. Nova entity link [Issue Seven](nova://issues/CAP-7) navigates to RouteIssueDetail.
	if err := clickMarkdownLink(tt, "Issue Seven"); err != nil {
		t.Fatalf("click Issue Seven failed: %v in %q", err, tt.Texts())
	}
	if got := st.ActiveRoute(); got.Kind != state.RouteIssueDetail || got.ID != "CAP-7" {
		t.Fatalf("expected RouteIssueDetail CAP-7, got %+v", got)
	}

	// 6. file:/// link strips #L10-L20 and opens PaneFile cleanly.
	st.OpenOrFocusThread(activeID)
	tt.Frame()
	if err := clickMarkdownLink(tt, "Demo File"); err != nil {
		t.Fatalf("click Demo File failed: %v in %q", err, tt.Texts())
	}
	layout := st.LayoutForThread(activeID)
	leaf := layout.Root.FindNode(layout.ActivePaneID)
	if leaf == nil || leaf.ActiveTab() == nil || leaf.ActiveTab().Kind != state.PaneFile || leaf.ActiveTab().Path != "/tmp/demo/main.go" {
		t.Fatalf("expected PaneFile /tmp/demo/main.go after clicking file:/// link, got leaf=%+v", leaf)
	}
}

func TestTimelineActivityClusterStaysCollapsedAcrossIncomingToolActions(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()
	const tid = "th-cluster-no-flash"
	const runID = "run-live-1"

	st.UpsertThread(protocol.Thread{
		ID:          tid,
		Kind:        protocol.ThreadKindThread,
		Title:       "Cluster stability",
		Status:      protocol.ThreadStatusWorking,
		ActiveRunID: runID,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID:        "msg-u-1",
			ThreadID:  tid,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      "Run checks",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 960, 760)
	t.Cleanup(tt.Close)

	applyTool := func(id string, phase protocol.TurnItemPhase, title string, durMs int64) {
		st.ApplyRealtimeEvent(protocol.RealtimeEvent{
			Type: protocol.RealtimeDelta,
			Delta: &protocol.DeltaEvent{
				Kind:      protocol.DeltaToolActivity,
				ThreadID:  tid,
				RunID:     runID,
				Timestamp: now,
				ToolActivity: &protocol.ToolActivityDelta{
					ItemID:     id,
					Kind:       protocol.TurnItemCommand,
					Phase:      phase,
					ToolName:   "bash",
					Title:      title,
					DurationMs: durMs,
				},
			},
		})
		tt.Frame()
	}

	// Tool 1 arrives forming -> running -> done: must never flash expanded.
	applyTool("ti-live-1", protocol.TurnPhaseForming, "ls -la", 0)
	if !tt.HasText("Ran a command · 1 running") {
		t.Fatalf("expected 1 running tool summary; texts=%q", tt.Texts())
	}
	if tt.HasText("ls -la") {
		t.Fatalf("tool cluster flashed expanded on forming tool; texts=%q", tt.Texts())
	}

	applyTool("ti-live-1", protocol.TurnPhaseRunning, "ls -la", 0)
	if tt.HasText("ls -la") {
		t.Fatalf("tool cluster flashed expanded on running tool; texts=%q", tt.Texts())
	}

	applyTool("ti-live-1", protocol.TurnPhaseDone, "ls -la", 120)
	if !tt.HasText("Ran a command") || tt.HasText("ls -la") {
		t.Fatalf("expected cluster collapsed after tool 1 completed; texts=%q", tt.Texts())
	}

	// Tool 2 arrives running (orphan) -> assistant message arrives (attaches cluster to message) -> tool 2 completes.
	applyTool("ti-live-2", protocol.TurnPhaseRunning, "go vet ./...", 0)
	if !tt.HasText("Ran 2 commands · 1 running") {
		t.Fatalf("expected 2-tool running summary; texts=%q", tt.Texts())
	}
	if tt.HasText("ls -la") || tt.HasText("go vet ./...") {
		t.Fatalf("tool cluster flashed expanded when second tool started; texts=%q", tt.Texts())
	}

	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:      protocol.DeltaTextDelta,
			ThreadID:  tid,
			RunID:     runID,
			Timestamp: now,
			Text: &protocol.TextDelta{
				MessageID: "msg-a-1",
				Delta:     "Working on checks...",
			},
		},
	})
	tt.Frame()
	if tt.HasText("ls -la") || tt.HasText("go vet ./...") {
		t.Fatalf("tool cluster flashed expanded when assistant message attached; texts=%q", tt.Texts())
	}

	applyTool("ti-live-2", protocol.TurnPhaseDone, "go vet ./...", 280)
	if !tt.HasText("Ran 2 commands") || tt.HasText("go vet ./...") {
		t.Fatalf("expected cluster still collapsed after tool 2 completed; texts=%q", tt.Texts())
	}

	// Explicit user click expands the cluster and preserves expanded state across subsequent running tools & message list reload.
	if err := tt.Click("Ran 2 commands"); err != nil {
		t.Fatalf("click ActivityCluster to expand: %v", err)
	}
	tt.Frame()
	if !tt.HasText("ls -la") || !tt.HasText("go vet ./...") {
		t.Fatalf("expected tool rows visible after explicit expand; texts=%q", tt.Texts())
	}

	applyTool("ti-live-3", protocol.TurnPhaseRunning, "go test ./...", 0)
	if !tt.HasText("ls -la") || !tt.HasText("go test ./...") {
		t.Fatalf("expected explicitly expanded cluster to remain open when tool 3 starts; texts=%q", tt.Texts())
	}

	// Reloading persisted history with MessageID populated keeps the same cluster key (no unintended collapse).
	st.ApplyMessageList(tid, protocol.MessageListResult{
		Messages: st.MessagesFor(tid),
		TurnItems: []protocol.TurnItem{
			{ID: "ti-live-1", ThreadID: tid, RunID: runID, MessageID: "msg-a-1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "ls -la", DurationMs: 120},
			{ID: "ti-live-2", ThreadID: tid, RunID: runID, MessageID: "msg-a-1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "go vet ./...", DurationMs: 280},
			{ID: "ti-live-3", ThreadID: tid, RunID: runID, MessageID: "msg-a-1", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "go test ./...", DurationMs: 500},
		},
	})
	tt.Frame()
	if !tt.HasText("go test ./...") {
		t.Fatalf("expected explicitly expanded cluster to remain open after ApplyMessageList; texts=%q", tt.Texts())
	}

	// Explicit second click collapses it back, and a new running tool keeps it collapsed.
	if err := tt.Click("Ran 3 commands"); err != nil {
		t.Fatalf("click ActivityCluster to collapse: %v", err)
	}
	tt.Frame()
	if tt.HasText("go test ./...") {
		t.Fatalf("expected cluster collapsed after second click; texts=%q", tt.Texts())
	}

	applyTool("ti-live-4", protocol.TurnPhaseRunning, "git status", 0)
	if tt.HasText("git status") || tt.HasText("ls -la") {
		t.Fatalf("expected collapsed cluster to stay collapsed when tool 4 starts; texts=%q", tt.Texts())
	}
}

func TestTimelineCaptainBootstrapCollapsedOnFirstRenderAndTransitions(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()

	const bootText = "You have been launched as a Nova Captain for project `capy-swarm` on branch `main`.\n\nFollow your built-in Captain orchestration instructions."

	// Case 1: Bootstrap message present BEFORE thread metadata (st.Captains / st.Threads) is loaded.
	// Must render collapsed on frame 0 (immediately inside ui.NewTester, before any extra Frame).
	const earlyCapID = "cap-early-meta"
	st.ActiveMessages[earlyCapID] = []protocol.Message{
		{
			ID:        "msg-early-boot",
			ThreadID:  earlyCapID,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      bootText,
			CreatedAt: now,
			UpdatedAt: now,
		},
	}

	earlyTester := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, earlyCapID)
	}, 960, 720)
	t.Cleanup(earlyTester.Close)
	if !earlyTester.HasText("Captain initialized") || !earlyTester.HasText("Show instructions") {
		t.Fatalf("frame 0: expected collapsed Captain bootstrap pill before thread metadata loads; texts=%q", earlyTester.Texts())
	}
	if earlyTester.HasText("You have been launched as a Nova Captain") || earlyTester.HasText("Follow your built-in Captain") {
		t.Fatalf("frame 0: Captain bootstrap instructions flashed uncollapsed before thread metadata loaded; texts=%q", earlyTester.Texts())
	}

	// Adding Captain thread metadata afterward keeps it collapsed without flashing.
	st.UpsertThread(protocol.Thread{
		ID:        earlyCapID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Nova",
		Status:    protocol.ThreadStatusWorking,
		CreatedAt: now,
		UpdatedAt: now,
	})
	earlyTester.Frame()
	if earlyTester.HasText("You have been launched as a Nova Captain") {
		t.Fatalf("Captain bootstrap instructions flashed uncollapsed after thread metadata arrived; texts=%q", earlyTester.Texts())
	}

	// Case 2: Full PendingLaunch -> CompletePendingLaunch -> ApplyMessageList -> streaming tools lifecycle.
	pendingID := st.NextPendingLaunchID()
	st.StartPendingLaunch(&state.PendingLaunch{
		ID:        pendingID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Ops Captain",
		StartedAt: now,
		Steps: []state.LaunchStep{
			{Key: "create_thread", Label: "Starting Captain", Status: state.LaunchStepRunning, StartedAt: now},
		},
	})
	activeID := ui.NewSignal(pendingID)
	liveTester := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		ui.DynamicOn(activeID.Get, func(tid string) {
			thread.ChatView(st, tid)
		})
	}, 960, 720)
	t.Cleanup(liveTester.Close)

	const realCapID = "cap-live-boot"
	st.CompletePendingLaunch(pendingID, protocol.Thread{
		ID:        realCapID,
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Ops Captain",
		Status:    protocol.ThreadStatusWorking,
		CreatedAt: now,
		UpdatedAt: now,
	})
	activeID.Set(realCapID)
	liveTester.Frame()

	// Daemon delivers bootstrap prompt via ApplyMessageList.
	st.ApplyMessageList(realCapID, protocol.MessageListResult{
		Messages: []protocol.Message{
			{
				ID:        "msg-live-boot-1",
				ThreadID:  realCapID,
				Role:      protocol.RoleUser,
				Status:    "complete",
				Text:      bootText,
				CreatedAt: now,
				UpdatedAt: now,
			},
		},
	})
	liveTester.Frame()
	if !liveTester.HasText("Captain initialized") || !liveTester.HasText("Show instructions") {
		t.Fatalf("expected collapsed Captain bootstrap pill immediately on arrival; texts=%q", liveTester.Texts())
	}
	if liveTester.HasText("You have been launched as a Nova Captain") {
		t.Fatalf("Captain bootstrap instructions flashed uncollapsed on arrival; texts=%q", liveTester.Texts())
	}

	// Incoming running tool actions during Captain initialization keep both bootstrap and tool cluster collapsed.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:      protocol.DeltaToolActivity,
			ThreadID:  realCapID,
			RunID:     "cap-run-1",
			Timestamp: now,
			ToolActivity: &protocol.ToolActivityDelta{
				ItemID:   "cap-ti-1",
				Kind:     protocol.TurnItemMCPTool,
				Phase:    protocol.TurnPhaseRunning,
				ToolName: "nova_drive_read",
				Title:    "Read AGENTS.md",
			},
		},
	})
	liveTester.Frame()
	if liveTester.HasText("You have been launched as a Nova Captain") || liveTester.HasText("Read AGENTS.md") {
		t.Fatalf("expected Captain bootstrap and running tool cluster both collapsed; texts=%q", liveTester.Texts())
	}
}

func TestTimelineAllCollapsiblesDefaultCollapsedAndTogglePersistently(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	now := time.Now()
	const tid = "th-all-collapsibles"
	const runID = "run-all-1"

	const (
		bootBody      = "You have been launched as a Nova Captain. Initialize workspace drive documents."
		reasoningHead = "**Rows**\n\nTheir keys come first."
		reasoningBody = "Comparing layout keys and state bindings across timeline rows."
		toolTitle     = "go test ./internal/ui/thread"
		toolOutput    = "PASS: all timeline checks green"
		notifFullBody = "Finished refactoring worker queue and verified zero race conditions."
		compactDetail = "Compacted 18 earlier messages into a concise summary."
	)

	st.UpsertThread(protocol.Thread{
		ID:          tid,
		Kind:        protocol.ThreadKindCaptain,
		Title:       "Audit Captain",
		Status:      protocol.ThreadStatusWorking,
		ActiveRunID: runID,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID:        "m-boot",
			ThreadID:  tid,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      bootBody,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "m-asst",
			ThreadID:  tid,
			RunID:     runID,
			Role:      protocol.RoleAssistant,
			Status:    "streaming",
			Reasoning: reasoningHead + "\none\ntwo\nthree\nfour\n" + reasoningBody,
			Text:      "Standing by with audit results.",
			CreatedAt: now.Add(time.Second),
			UpdatedAt: now.Add(time.Second),
		},
		{
			ID:        "m-compact",
			ThreadID:  tid,
			Role:      protocol.RoleSystem,
			Status:    "complete",
			Text:      compactDetail,
			Parts:     []protocol.ContentPart{{Type: "compact"}},
			CreatedAt: now.Add(2 * time.Second),
			UpdatedAt: now.Add(2 * time.Second),
		},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{
		{
			ID:            "ti-audit-1",
			ThreadID:      tid,
			RunID:         runID,
			MessageID:     "m-asst",
			Kind:          protocol.TurnItemCommand,
			Phase:         protocol.TurnPhaseRunning,
			ToolName:      "bash",
			Title:         toolTitle,
			OutputPreview: toolOutput,
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		{
			ID:            "ti-notif-1",
			ThreadID:      tid,
			RunID:         runID,
			MessageID:     "m-asst",
			Kind:          protocol.TurnItemKindNotification,
			Phase:         protocol.TurnPhaseRunning,
			Title:         "Crew update: Auth Worker",
			InputSummary:  `{"fromThreadId":"crew-1","fromTitle":"Auth Worker","state":"working","summary":"` + notifFullBody + `"}`,
			OutputPreview: "Short one-line preview",
			CreatedAt:     now,
			UpdatedAt:     now,
		},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 1024, 1400)
	t.Cleanup(tt.Close)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true, TextScale: 1})

	// Frame 0 (before any extra frames): every collapsible defaults to collapsed.
	assertAllCollapsed := func(stage string) {
		t.Helper()
		for _, hidden := range []string{
			bootBody,
			toolTitle,
			toolOutput,
			reasoningBody,
			notifFullBody,
			"Open crew thread",
			compactDetail,
		} {
			if tt.HasText(hidden) {
				t.Fatalf("%s: expected %q hidden while collapsed; texts=%q", stage, hidden, tt.Texts())
			}
		}
	}
	assertAllCollapsed("frame 0")

	// Streaming additional reasoning and another running tool action never flashes any collapsible open.
	st.ApplyRealtimeEvent(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:      protocol.DeltaReasoningDelta,
			ThreadID:  tid,
			RunID:     runID,
			Timestamp: now,
			Reasoning: &protocol.ReasoningDelta{
				MessageID: "m-asst",
				Delta:     " Verified no remount.",
			},
		},
	})
	tt.Frame()
	assertAllCollapsed("after streaming reasoning delta")

	// Clicking "Thinking" opens reasoning and STAYS open across subsequent frames (persistent *bool binding).
	if err := tt.Click("Thinking"); err != nil {
		t.Fatalf("click Thinking disclosure: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.HasText(reasoningBody) {
		t.Fatalf("expected Thinking reasoning body visible and persistent after click; texts=%q", tt.Texts())
	}
	if err := tt.Click("Thinking"); err != nil {
		t.Fatalf("click Thinking disclosure to collapse: %v", err)
	}
	tt.Frame()
	if tt.HasText(reasoningBody) {
		t.Fatalf("expected Thinking reasoning body hidden after second click; texts=%q", tt.Texts())
	}

	// Clicking Notification card expands body & "Open crew thread", second click collapses.
	if err := tt.Click("Crew update: Auth Worker"); err != nil {
		t.Fatalf("click Notification card: %v", err)
	}
	tt.Frame()
	if !tt.HasText(notifFullBody) || !tt.HasText("Open crew thread") {
		t.Fatalf("expected Notification card expanded after click; texts=%q", tt.Texts())
	}
	if err := tt.Click("Crew update: Auth Worker"); err != nil {
		t.Fatalf("click Notification card to collapse: %v", err)
	}
	tt.Frame()
	if tt.HasText(notifFullBody) || tt.HasText("Open crew thread") {
		t.Fatalf("expected Notification card collapsed after second click; texts=%q", tt.Texts())
	}

	// Clicking Compaction summary card expands detail, second click collapses.
	if err := tt.Click("Context compacted"); err != nil {
		t.Fatalf("click Context compacted card: %v", err)
	}
	tt.Frame()
	if !tt.HasText(compactDetail) {
		t.Fatalf("expected Compaction summary detail visible after click; texts=%q", tt.Texts())
	}
	if err := tt.Click("Context compacted"); err != nil {
		t.Fatalf("click Context compacted card to collapse: %v", err)
	}
	tt.Frame()
	if tt.HasText(compactDetail) {
		t.Fatalf("expected Compaction summary detail hidden after second click; texts=%q", tt.Texts())
	}
}

// firstLabelInkX returns the first pixel column, right of the 22px letter
// keycap, where a clarify option row paints anything other than its
// background, or -1.
func firstLabelInkX(img *image.RGBA, r ui.Rect, scale float32) int {
	x0 := int((r.X + 10 + 22 + 4) * scale)
	x1 := int((r.X + r.W - 4) * scale)
	y0 := int((r.Y + 6) * scale)
	y1 := int((r.Y + r.H - 6) * scale)
	bg := img.RGBAAt(x1, (y0+y1)/2)
	diff := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	for x := x0; x < x1; x++ {
		for y := y0; y < y1; y++ {
			px := img.RGBAAt(x, y)
			if diff(px.R, bg.R)+diff(px.G, bg.G)+diff(px.B, bg.B) > 60 {
				return x
			}
		}
	}
	return -1
}

// A crew notification queued while the Captain was busy is saved with no run
// or message. It must render where it happened in time, not stay pinned below
// every later message.
func TestTimelineOrphanNotificationRendersInTimeOrder(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	base := time.Now().Add(-time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	const tid = "cap-1"
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Captain", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u1", ThreadID: tid, RunID: "r1", Role: protocol.RoleUser, Status: "complete", Text: "first question", CreatedAt: at(0), UpdatedAt: at(0)},
		{ID: "a1", ThreadID: tid, RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", Text: "first answer", CreatedAt: at(1), UpdatedAt: at(1)},
		{ID: "u2", ThreadID: tid, RunID: "r2", Role: protocol.RoleUser, Status: "complete", Text: "later question", CreatedAt: at(5), UpdatedAt: at(5)},
		{ID: "a2", ThreadID: tid, RunID: "r2", Role: protocol.RoleAssistant, Status: "complete", Text: "later answer", CreatedAt: at(6), UpdatedAt: at(6)},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID: "ntf-1", ThreadID: tid, Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
		ToolName: "agent_notification", Title: "Subagent completed: Fix flaky tests", CreatedAt: at(3), UpdatedAt: at(3),
	}, {
		// Belongs to run r0, whose messages are outside the loaded page: it is
		// paginated-out history and must not be pinned below the loaded chat.
		ID: "old-1", ThreadID: tid, RunID: "r0", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
		ToolName: "agent_notification", Title: "Paginated-out run item", CreatedAt: at(-30), UpdatedAt: at(-30),
	}}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 1400)
	t.Cleanup(tt.Close)
	tt.Frame()

	texts := tt.Texts()
	idx := func(sub string) int {
		for i, s := range texts {
			if strings.Contains(s, sub) {
				return i
			}
		}
		t.Fatalf("%q not rendered; texts=%q", sub, texts)
		return -1
	}
	first, notif, later := idx("first answer"), idx("Subagent completed: Fix flaky tests"), idx("later question")
	if !(first < notif && notif < later) {
		t.Fatalf("notification must sit between the turns it arrived between: first=%d notif=%d later=%d", first, notif, later)
	}
	if tt.HasText("Paginated-out run item") {
		t.Fatalf("item for an unloaded run older than the loaded page must not render; texts=%q", texts)
	}
}

// Cards steered into a running Captain turn (#71) sit where they arrived: the
// hub streams later output into a new assistant message, so a card goes
// between the run's messages, and one with no output after it goes at the end.
func TestTimelineRunNotificationsSitBetweenSplitAssistantMessages(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	base := time.Now().Add(-time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	const tid = "cap-1"
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Captain", Status: protocol.ThreadStatusWorking, ActiveRunID: "r1", CreatedAt: base, UpdatedAt: base})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u1", ThreadID: tid, RunID: "r1", Role: protocol.RoleUser, Status: "complete", Text: "spawn the crews", CreatedAt: at(0), UpdatedAt: at(0)},
		{ID: "a1", ThreadID: tid, RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", Text: "waiting on crews", CreatedAt: at(1), UpdatedAt: at(1)},
		{ID: "a2", ThreadID: tid, RunID: "r1", Role: protocol.RoleAssistant, Status: "complete", Text: "first crew is done", CreatedAt: at(4), UpdatedAt: at(4)},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID: "ntf-1", ThreadID: tid, RunID: "r1", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
		ToolName: "agent_notification", Title: "Subagent completed: Alpha", CreatedAt: at(3), UpdatedAt: at(3),
	}, {
		ID: "ntf-2", ThreadID: tid, RunID: "r1", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseDone,
		ToolName: "agent_notification", Title: "Subagent completed: Beta", CreatedAt: at(6), UpdatedAt: at(6),
	}}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 1400)
	t.Cleanup(tt.Close)
	tt.Frame()

	texts := tt.Texts()
	idx := func(sub string) int {
		for i, s := range texts {
			if strings.Contains(s, sub) {
				return i
			}
		}
		t.Fatalf("%q not rendered; texts=%q", sub, texts)
		return -1
	}
	a1, alpha, a2, beta := idx("waiting on crews"), idx("Subagent completed: Alpha"), idx("first crew is done"), idx("Subagent completed: Beta")
	if !(a1 < alpha && alpha < a2 && a2 < beta) {
		t.Fatalf("want a1 < Alpha card < a2 < Beta card, got a1=%d alpha=%d a2=%d beta=%d; texts=%q", a1, alpha, a2, beta, texts)
	}
}

func TestTimelineOldDanglingFileEditNotPinnedAtTail(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	base := time.Now().Add(-time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	const tid = "cap-1"
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Captain", Status: protocol.ThreadStatusIdle, CreatedAt: base, UpdatedAt: base})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u2", ThreadID: tid, RunID: "r2", Role: protocol.RoleUser, Status: "complete", Text: "later question", CreatedAt: at(5), UpdatedAt: at(5)},
		{ID: "a2", ThreadID: tid, RunID: "r2", Role: protocol.RoleAssistant, Status: "complete", Text: "later answer", CreatedAt: at(6), UpdatedAt: at(6)},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		ID: "old-edit", ThreadID: tid, RunID: "r0", MessageID: "a0", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone,
		ToolName: "edit_file", Title: "Update memory.md", TouchedPaths: []string{"memory.md"}, CreatedAt: at(-90), UpdatedAt: at(-90),
	}}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 1400)
	t.Cleanup(tt.Close)
	tt.Frame()

	if !tt.HasText("later answer") {
		t.Fatalf("expected loaded chat; texts=%q", tt.Texts())
	}
	if tt.HasText("View diff") || tt.HasText("Edited memory.md") {
		t.Fatalf("file edit from a message older than the loaded page must not render at the tail; texts=%q", tt.Texts())
	}
}

func TestTimelineDanglingLiveRunItemsStillRender(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	base := time.Now().Add(-time.Hour)
	at := func(m int) time.Time { return base.Add(time.Duration(m) * time.Minute) }

	const tid = "cap-1"
	st.UpsertThread(protocol.Thread{ID: tid, Kind: protocol.ThreadKindCaptain, Title: "Captain", Status: protocol.ThreadStatusWorking, ActiveRunID: "r3", CreatedAt: base, UpdatedAt: base})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u2", ThreadID: tid, RunID: "r2", Role: protocol.RoleUser, Status: "complete", Text: "later question", CreatedAt: at(5), UpdatedAt: at(5)},
		{ID: "a2", ThreadID: tid, RunID: "r2", Role: protocol.RoleAssistant, Status: "complete", Text: "later answer", CreatedAt: at(6), UpdatedAt: at(6)},
	}
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{
		// Active run whose assistant message hasn't arrived; the old timestamp
		// isolates the active-run rule from the time cutoff.
		ID: "live-edit", ThreadID: tid, RunID: "r3", Kind: protocol.TurnItemFileEdit, Phase: protocol.TurnPhaseDone,
		ToolName: "edit_file", Title: "Update live.go", TouchedPaths: []string{"live.go"}, CreatedAt: at(-90), UpdatedAt: at(-90),
	}, {
		ID: "running-1", ThreadID: tid, RunID: "r9", Kind: protocol.TurnItemKindNotification, Phase: protocol.TurnPhaseRunning,
		ToolName: "agent_notification", Title: "Still running item", CreatedAt: at(-90), UpdatedAt: at(-90),
	}}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 1400)
	t.Cleanup(tt.Close)
	tt.Frame()

	if !tt.HasText("View diff") {
		t.Fatalf("file edit from the active run must render at the tail; texts=%q", tt.Texts())
	}
	if !tt.HasText("Still running item") {
		t.Fatalf("running dangling item must render at the tail; texts=%q", tt.Texts())
	}
}

type tocHistoryBackend struct {
	state.BaseBackend
	newest, older []protocol.Message
	beforeIDs     []string
}

func (b *tocHistoryBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if p.BeforeID == "" {
		return protocol.MessageListResult{Messages: b.newest, HasMore: true}, nil
	}
	b.beforeIDs = append(b.beforeIDs, p.BeforeID)
	return protocol.MessageListResult{Messages: b.older}, nil
}

func tocTestMessages(tid string, start time.Time, from, n int) []protocol.Message {
	var msgs []protocol.Message
	for i := from; i < from+n; i++ {
		at := start.Add(time.Duration(i) * time.Second)
		role, text := protocol.RoleUser, fmt.Sprintf("Question %d about   the\nrail", i)
		if i%2 == 1 {
			role, text = protocol.RoleAssistant, fmt.Sprintf("Answer %d", i)
		}
		msgs = append(msgs, protocol.Message{ID: fmt.Sprintf("m%02d", i), ThreadID: tid, Role: role, Status: "complete", Text: text, CreatedAt: at, UpdatedAt: at})
	}
	return msgs
}

func TestChatTOCRailAndPopover(t *testing.T) {
	now := time.Now()
	const tid = "th-toc"
	newTester := func(st *state.AppState, w int) *ui.Tester {
		st.Sound.SetMuted(true)
		st.Threads = []protocol.Thread{{ID: tid, Title: "TOC", Status: protocol.ThreadStatusIdle, UpdatedAt: now}}
		st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})
		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.ChatView(st, tid)
		}, float32(w), 720)
		t.Cleanup(tt.Close)
		tt.Frame()
		tt.Frame()
		return tt
	}

	// Two user messages: no rail.
	st := state.NewAppState(nil)
	st.ActiveMessages[tid] = tocTestMessages(tid, now, 0, 4)
	tt := newTester(st, 1024)
	if _, ok := tt.AccessNamed("Thread table of contents"); ok {
		t.Fatal("rail must hide below 3 user messages")
	}

	// Four user + three agent messages plus a tool cluster.
	st = state.NewAppState(nil)
	st.ActiveMessages[tid] = tocTestMessages(tid, now, 0, 7)
	st.ActiveTurnItems[tid] = []protocol.TurnItem{{ID: "ti-1", ThreadID: tid, MessageID: "m01", Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "ls", CreatedAt: now.Add(1500 * time.Millisecond)}}
	tt = newTester(st, 1024)
	rail, ok := tt.AccessNamed("Thread table of contents")
	if !ok {
		t.Fatal("rail must show with 4 user messages")
	}
	var ticks []ui.AccessInfo
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "You: ") || strings.HasPrefix(a.Name, "Agent: ") {
			ticks = append(ticks, a)
		}
	}
	if len(ticks) != 7 {
		t.Fatalf("want one tick per user/agent message (7), got %d", len(ticks))
	}
	if _, ok := tt.AccessNamed("You: Question 0 about the rail"); !ok {
		t.Fatal("tick names must preview the message with whitespace collapsed")
	}
	if rail.Bounds.W > 32 {
		t.Fatalf("rail should be compact, got width %.1f", rail.Bounds.W)
	}
	if tt.HasText("Your messages") {
		t.Fatal("popover must stay closed until hovered")
	}

	// Hover opens the popover; the active item (newest, at the end) is the
	// user's last message, so "Your messages" is the default tab.
	tt.MoveTo(ui.Point{X: rail.Bounds.X + rail.Bounds.W/2, Y: rail.Bounds.Y + rail.Bounds.H/2})
	tt.Frame()
	if !tt.HasText("Agent messages") || !tt.HasText("Your messages") {
		t.Fatalf("hover must open the popover with both tabs; texts=%q", tt.Texts())
	}
	userTab, _ := tt.AccessByRole(ui.RoleTab, "Your messages")
	if !userTab.Selected {
		t.Fatal("Your messages should be the default tab")
	}
	last, ok := tt.AccessByRole(ui.RoleListItem, "Question 6 about the rail")
	if !ok || !last.Selected {
		t.Fatalf("active user message must be highlighted in the list: %+v", last)
	}
	if _, ok := tt.AccessByRole(ui.RoleListItem, "Answer 5"); ok {
		t.Fatal("agent previews must not show on the Your messages tab")
	}

	// Switch tabs, then jump to an agent message.
	if err := tt.Click("Agent messages"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleListItem, "Answer 1"); !ok {
		t.Fatalf("agent tab must list agent previews; texts=%q", tt.Texts())
	}

	// Moving off both the rail and the popover closes it.
	tt.MoveTo(ui.Point{X: 200, Y: 300})
	tt.Frame()
	if tt.HasText("Agent messages") {
		t.Fatal("popover must close when the pointer leaves")
	}

	// Long thread: ticks cap at 20, and picking an old message jumps to it.
	st = state.NewAppState(nil)
	st.ActiveMessages[tid] = tocTestMessages(tid, now, 0, 60)
	tt = newTester(st, 1024)
	n := 0
	for _, a := range tt.AccessAll() {
		if strings.HasPrefix(a.Name, "You: ") || strings.HasPrefix(a.Name, "Agent: ") {
			n++
		}
	}
	if n != 20 {
		t.Fatalf("want 20 sampled ticks for 60 messages, got %d", n)
	}
	if _, ok := tt.Find("Answer 1"); ok {
		t.Fatal("the first answer should be scrolled out of view at the end of a long thread")
	}
	rail, _ = tt.AccessNamed("Thread table of contents")
	tt.MoveTo(ui.Point{X: rail.Bounds.X + rail.Bounds.W/2, Y: rail.Bounds.Y + rail.Bounds.H/2})
	tt.Frame()
	activeRow, ok := tt.AccessByRole(ui.RoleListItem, "Answer 59")
	if !ok || !activeRow.Selected {
		t.Fatalf("the active (newest, agent) preview must be scrolled into view and highlighted: %+v", activeRow)
	}
	tt.Scroll(ui.Point{X: activeRow.Bounds.X + 10, Y: activeRow.Bounds.Y + 5}, 0, -100000)
	tt.Frame()
	first, ok := tt.AccessByRole(ui.RoleListItem, "Answer 1")
	if !ok {
		t.Fatal("popover list must scroll to the first agent message")
	}
	tt.ClickAt(ui.Point{X: first.Bounds.X + first.Bounds.W/2, Y: first.Bounds.Y + first.Bounds.H/2})
	tt.Frame()
	tt.Frame()
	if _, ok := tt.Find("Answer 1"); !ok {
		t.Fatal("clicking a preview must jump the timeline to that message")
	}

	// Narrow pane: no rail.
	st = state.NewAppState(nil)
	st.ActiveMessages[tid] = tocTestMessages(tid, now, 0, 7)
	tt = newTester(st, 480)
	if _, ok := tt.AccessNamed("Thread table of contents"); ok {
		t.Fatal("rail must hide in a narrow chat pane")
	}
}

func TestChatTOCLoadsEarlierHistory(t *testing.T) {
	now := time.Now()
	const tid = "th-toc-more"
	mb := &tocHistoryBackend{
		older:  tocTestMessages(tid, now, 0, 4),
		newest: tocTestMessages(tid, now, 4, 7),
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.Threads = []protocol.Thread{{ID: tid, Title: "TOC", Status: protocol.ThreadStatusIdle, UpdatedAt: now}}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 1024, 720)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()

	rail, ok := tt.AccessNamed("Thread table of contents")
	if !ok {
		t.Fatalf("rail must show for the loaded page; names=%d", len(tt.AccessAll()))
	}
	tt.MoveTo(ui.Point{X: rail.Bounds.X + rail.Bounds.W/2, Y: rail.Bounds.Y + rail.Bounds.H/2})
	tt.Frame()
	more, ok := tt.AccessNamed("Load earlier messages")
	if !ok {
		t.Fatalf("expected a Load earlier messages row; texts=%q", tt.Texts())
	}
	tt.ClickAt(ui.Point{X: more.Bounds.X + more.Bounds.W/2, Y: more.Bounds.Y + more.Bounds.H/2})
	tt.Frame()
	if len(mb.beforeIDs) != 1 || mb.beforeIDs[0] != "m04" {
		t.Fatalf("want one older-page request before m04, got %v", mb.beforeIDs)
	}
	if got := len(st.ActiveMessages[tid]); got != 11 {
		t.Fatalf("want older page merged (11 messages), got %d", got)
	}
	if _, ok := tt.AccessNamed("You: Question 0 about the rail"); !ok {
		t.Fatal("older messages must join the rail")
	}
	if tt.HasText("Load earlier messages") {
		t.Fatal("the load row must go once history is exhausted")
	}
}

func TestComposerSteerOrQueueWhileBusy(t *testing.T) {
	newSetup := func(steer bool) (*mockBackend, *state.AppState, *ui.Tester, string) {
		mb := &mockBackend{}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		st.ActiveHub = state.HubProfileView{ID: "hub-1"} // Drafts belong to a hub.
		st.LoadDrafts(nil, nil)
		st.SetProviders([]protocol.ProviderInfo{{
			ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-opus-4-6",
			Capabilities: protocol.ProviderCapabilities{SteerInFlight: steer},
			Models:       []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: "claude", Name: "Claude Opus 4.6", Enabled: true, SupportsEffort: true}},
		}})
		const tid = "th-busy"
		st.UpsertThread(protocol.Thread{ID: tid, Title: "Busy", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", ProviderID: "claude", ModelID: "claude-opus-4-6"})
		st.ActiveMessages[tid] = []protocol.Message{{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Refactor composer"}}
		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, st.ResolvedAccentColor())
			thread.ChatView(st, tid)
		}, 1080, 820)
		t.Cleanup(tt.Close)
		return mb, st, tt, tid
	}
	lastSend := func(t *testing.T, mb *mockBackend, tt *ui.Tester, n int) protocol.MessageSendParams {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			mb.mu.Lock()
			got := len(mb.sentMessages)
			var p protocol.MessageSendParams
			if got >= n {
				p = mb.sentMessages[n-1]
			}
			mb.mu.Unlock()
			if got >= n {
				return p
			}
			if time.Now().After(deadline) {
				t.Fatalf("expected %d message.send calls, got %d", n, got)
			}
			tt.Frame()
			time.Sleep(10 * time.Millisecond)
		}
	}

	button := func(tt *ui.Tester, name string) bool {
		_, ok := tt.AccessByRole(ui.RoleButton, name)
		return ok
	}

	t.Run("canceling_the_only_composition_restores_stop", func(t *testing.T) {
		_, _, tt, _ := newSetup(false)
		focusComposer(t, tt)
		tt.Compose("に", 1)
		if !button(tt, "Send") || button(tt, "Stop") {
			t.Fatal("expected Send while composing")
		}
		tt.Compose("", 0)
		if !button(tt, "Stop") || button(tt, "Send") {
			t.Fatal("canceling the composition left Send in place of Stop")
		}
	})

	t.Run("enter_steers_and_the_button_queues", func(t *testing.T) {
		mb, st, tt, tid := newSetup(true)
		const steerPlaceholder = "Steer the agent... (Enter sends into this turn, / for commands, @ for context)"
		if err := tt.Click(steerPlaceholder); err != nil {
			t.Fatalf("expected steer placeholder by default: %v; texts=%q", err, tt.Texts())
		}
		tt.Type("Use the new API instead")
		tt.Frame()
		if !button(tt, "Queue") || button(tt, "Steer") {
			t.Fatalf("with Enter steering, the button must be Queue; texts=%q", tt.Texts())
		}
		if r, _ := tt.Find("Queue"); r.W != 28 || r.H != 28 {
			t.Fatalf("expected a round 28x28 icon button, got %+v", r)
		}
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if p := lastSend(t, mb, tt, 1); p.Delivery != "auto" || p.Text != "Use the new API instead" {
			t.Fatalf("Enter while busy should steer (delivery auto), got %+v", p)
		}
		if len(st.QueuedMessages[tid]) != 0 {
			t.Fatalf("steered message must not be queued, got %+v", st.QueuedMessages[tid])
		}
		msgs := st.ActiveMessages[tid]
		if last := msgs[len(msgs)-1]; last.Role != protocol.RoleUser || last.Text != "Use the new API instead" {
			t.Fatalf("expected steered message in the timeline, got %+v", last)
		}

		// The button sends this one message the other way, and never changes the setting.
		tt.Type("Also update the doc")
		tt.Compose("s", 1)
		tt.Frame()
		if err := tt.Click("Queue"); err != nil {
			t.Fatalf("click Queue: %v", err)
		}
		tt.Frame()
		if q := st.QueuedMessages[tid]; len(q) != 1 || q[0].Text != "Also update the docs" {
			t.Fatalf("the message must show as queued at once, got %+v", q)
		}
		if p := lastSend(t, mb, tt, 2); p.Delivery != "queue" || p.Text != "Also update the docs" {
			t.Fatalf("Queue should send delivery queue, got %+v", p)
		}
		if len(st.ActiveMessages[tid]) != len(msgs) {
			t.Fatal("a queued message must not join the timeline")
		}
		if st.Preferences.BusyDelivery != "" {
			t.Fatalf("composer must not change the busy-delivery setting, got %q", st.Preferences.BusyDelivery)
		}
		if err := tt.Click(steerPlaceholder); err != nil {
			t.Fatalf("Enter must still steer: %v; texts=%q", err, tt.Texts())
		}
		tt.Type("And the changelog")
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if p := lastSend(t, mb, tt, 3); p.Delivery != "auto" {
			t.Fatalf("the choice must apply to one message only, got %+v", p)
		}
	})

	t.Run("enter_queues_and_the_button_steers", func(t *testing.T) {
		mb, st, tt, tid := newSetup(true)
		st.Preferences.BusyDelivery = "queue"
		st.Touch(state.DomainData)
		tt.Frame()
		if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
			t.Fatalf("expected queue placeholder with Queue setting: %v; texts=%q", err, tt.Texts())
		}
		tt.Type("Then run the tests")
		tt.Frame()
		if !button(tt, "Steer") || button(tt, "Queue") {
			t.Fatalf("with Enter queueing, the button must be Steer; texts=%q", tt.Texts())
		}
		if err := tt.Click("Steer"); err != nil {
			t.Fatalf("click Steer: %v", err)
		}
		tt.Frame()
		msgs := st.ActiveMessages[tid]
		if last := msgs[len(msgs)-1]; last.Role != protocol.RoleUser || last.Text != "Then run the tests" {
			t.Fatalf("the steered message must show in the timeline at once, got %+v", last)
		}
		if p := lastSend(t, mb, tt, 1); p.Delivery != "auto" || p.Text != "Then run the tests" {
			t.Fatalf("Steer should send delivery auto, got %+v", p)
		}
		if len(st.QueuedMessages[tid]) != 0 {
			t.Fatalf("a steered message must not be queued, got %+v", st.QueuedMessages[tid])
		}
		if st.Preferences.BusyDelivery != "queue" {
			t.Fatalf("composer must not change the busy-delivery setting, got %q", st.Preferences.BusyDelivery)
		}

		// Enter still follows the setting.
		if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
			t.Fatalf("refocus composer: %v; texts=%q", err, tt.Texts())
		}
		tt.Type("And update the changelog")
		tt.Frame()
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if p := lastSend(t, mb, tt, 2); p.Delivery != "queue" || p.Text != "And update the changelog" {
			t.Fatalf("Enter with Queue setting should send delivery queue, got %+v", p)
		}
		if len(st.QueuedMessages[tid]) != 1 {
			t.Fatalf("expected 1 queued item, got %d", len(st.QueuedMessages[tid]))
		}
	})

	t.Run("an_edit_of_a_queued_message_only_saves", func(t *testing.T) {
		_, st, tt, tid := newSetup(true)
		qm := protocol.QueuedMessage{ID: "q1", ThreadID: tid, Text: "Later", Mode: "queue"}
		st.QueuedMessages[tid] = []protocol.QueuedMessage{qm}
		st.Backend = &queueHub{queue: []protocol.QueuedMessage{qm}}
		st.EditQueued(tid, "q1")
		tt.Frame()
		tt.Frame()
		if !button(tt, "Save to queue") || button(tt, "Steer") || button(tt, "Queue") {
			t.Fatalf("texts=%q", tt.Texts())
		}
	})

	t.Run("provider_without_steering_only_queues", func(t *testing.T) {
		mb, st, tt, tid := newSetup(false)
		if err := tt.Click("Queue a follow-up message... (/ for commands, @ for context)"); err != nil {
			t.Fatalf("expected queue placeholder: %v; texts=%q", err, tt.Texts())
		}
		tt.Type("Follow-up")
		tt.Frame()
		if button(tt, "Steer") || button(tt, "Queue") {
			t.Fatalf("a provider that can't steer has no other way to offer")
		}
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if p := lastSend(t, mb, tt, 1); p.Delivery != "queue" {
			t.Fatalf("expected delivery queue, got %+v", p)
		}
		if st.Preferences.BusyDelivery != "" || len(st.QueuedMessages[tid]) != 1 {
			t.Fatalf("expected no remembered pref change and 1 queued item, got pref=%q queued=%d", st.Preferences.BusyDelivery, len(st.QueuedMessages[tid]))
		}
	})
}

func TestAssistantCopyButtonHiddenWhileEmptyStreaming(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	tid := "th-copy-loading"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:         tid,
		Title:      "Loading Copy check",
		Status:     protocol.ThreadStatusWorking,
		ProviderID: "gemini",
		ModelID:    "gemini-4-neon",
		CreatedAt:  now,
		UpdatedAt:  now,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID:        "m-user",
			ThreadID:  tid,
			Role:      protocol.RoleUser,
			Status:    "complete",
			Text:      "Explain",
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "m-asst",
			ThreadID:  tid,
			RunID:     "run-1",
			Role:      protocol.RoleAssistant,
			Status:    "streaming",
			ModelID:   "gemini-4-neon",
			Text:      "   ",
			CreatedAt: now.Add(time.Millisecond),
			UpdatedAt: now.Add(time.Millisecond),
		},
	}

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}
	tt := ui.NewTester(view, 920, 860)
	t.Cleanup(tt.Close)

	if _, ok := tt.Find("Copy message"); ok {
		t.Fatalf("expected Copy button hidden on empty streaming message; texts=%q", tt.Texts())
	}

	st.ActiveMessages[tid][1].Text = "Answer started"
	st.Touch(state.DomainMessages)
	tt.Frame()
	if _, ok := tt.Find("Copy message"); ok || !tt.HasText("Answer started") {
		t.Fatalf("expected the text without a Copy button while it streams; texts=%q", tt.Texts())
	}

	st.ActiveMessages[tid][1].Status = "complete"
	st.Touch(state.DomainMessages)
	tt.Frame()
	if _, ok := tt.Find("Copy message"); !ok {
		t.Fatalf("expected Copy button visible once the reply is written; texts=%q", tt.Texts())
	}
}

func TestUserMessageRendersMarkdownAndCopiesRawText(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	st.Sound.SetMuted(true)
	tid := "thr-user-md"
	now := time.Now()
	raw := "> quoted line\n\n- item one\n- item two\n\nRun `go vet` or see [the docs](https://example.com/docs).\n\n```\nfmt.Println(42)\n```"

	st.UpsertThread(protocol.Thread{ID: tid, Title: "Markdown user", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u1", ThreadID: tid, Role: protocol.RoleUser, Text: raw, CreatedAt: now, UpdatedAt: now,
			Attachments: []protocol.Attachment{{ID: "att-1", Filename: "notes.txt"}}},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	joined := strings.Join(tt.Texts(), "\n")
	for _, want := range []string{"quoted line", "item one", "item two", "go vet", "the docs", "fmt.Println(42)", "notes.txt"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in rendered user message; texts=%q", want, tt.Texts())
		}
	}
	for _, txt := range tt.Texts() {
		if strings.HasPrefix(txt, ">") || strings.HasPrefix(txt, "- item") || strings.Contains(txt, "`") || strings.Contains(txt, "](") {
			t.Fatalf("user message shows raw Markdown marker in %q; texts=%q", txt, tt.Texts())
		}
	}

	if err := clickMarkdownLink(tt, "the docs"); err != nil {
		t.Fatalf("click link: %v", err)
	}
	if got := tt.OpenedURLs(); len(got) != 1 || got[0] != "https://example.com/docs" {
		t.Fatalf("expected link to open https://example.com/docs, got %q", got)
	}

	if err := tt.Click("Copy your message"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	if got := tt.Clipboard(); got != raw {
		t.Fatalf("expected Copy to write raw Markdown %q, got %q", raw, got)
	}

	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click Edit: %v", err)
	}
	if err := tt.Click("Send edited message"); err != nil {
		t.Fatalf("click Send edited message: %v", err)
	}
	msg := st.ActiveMessages[tid][0]
	if msg.VersionCount != 2 || msg.Text != raw {
		t.Fatalf("expected unchanged Edit draft to send the raw Markdown as version 2, got count=%d text=%q", msg.VersionCount, msg.Text)
	}
}

func TestUserMessageKeepsLineBreaksAndIndentation(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "thr-user-breaks"
	now := time.Now()
	raw := "first line\nsecond line\n\nerror: boom\n    at foo (bar.js:1)\n\n```\nkeep\n    fenced\n```"

	st.UpsertThread(protocol.Thread{ID: tid, Title: "Line breaks", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "u1", ThreadID: tid, Role: protocol.RoleUser, Text: raw, CreatedAt: now, UpdatedAt: now},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	if !tt.HasText("first line\nsecond line") {
		t.Fatalf("expected a single newline to render as a line break; texts=%q", tt.Texts())
	}
	if !tt.HasText("error: boom\n\u00a0\u00a0\u00a0\u00a0at foo (bar.js:1)") {
		t.Fatalf("expected trace line on its own line with its 4-space indentation; texts=%q", tt.Texts())
	}
	joined := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(joined, "keep\n    fenced") {
		t.Fatalf("expected fenced code untouched; texts=%q", tt.Texts())
	}
	if strings.Contains(joined, "\u00a0fenced") {
		t.Fatalf("fenced code must not get non-breaking spaces; texts=%q", tt.Texts())
	}

	if err := tt.Click("Copy your message"); err != nil {
		t.Fatalf("click Copy: %v", err)
	}
	if got := tt.Clipboard(); got != raw {
		t.Fatalf("expected Copy to write raw text %q, got %q", raw, got)
	}
}

func TestUserMessageCopyButtonHiddenWhenTextEmpty(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "thr-user-empty-copy"
	now := time.Now()
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Attachment only", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID: "u-empty", ThreadID: tid, Role: protocol.RoleUser, Text: "   ",
			Attachments: []protocol.Attachment{{ID: "att-1", Filename: "image.png"}},
			CreatedAt:   now, UpdatedAt: now,
		},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)
	if _, ok := tt.Find("Copy your message"); ok {
		t.Fatalf("expected Copy button hidden on empty user message; texts=%q", tt.Texts())
	}
}

// Regression for #85: opening or switching back to a thread must show the
// last assistant message in full at once, not replay it as if streaming.
func TestChatViewSwitchBackShowsLastMessageWithoutReveal(t *testing.T) {
	const reply = "The migration finished and every table was verified against the snapshot before the turn ended"
	const liveReply = "Still running tools but this paragraph was written several minutes ago already"
	const tail = " plus a fresh live delta"
	for _, tc := range []struct {
		name, status, text string
	}{
		{"complete", "complete", reply},
		{"streaming", "streaming", liveReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.NewAppState(nil)
			st.Sound.SetMuted(true)
			a, b := "th-85-a", "th-85-b"
			for _, id := range []string{a, b} {
				status := protocol.ThreadStatusIdle
				if id == a && tc.status == "streaming" {
					status = protocol.ThreadStatusWorking
				}
				st.UpsertThread(protocol.Thread{ID: id, Title: id, Status: status})
			}
			st.ActiveMessages[a] = []protocol.Message{
				{ID: "u1", ThreadID: a, Role: protocol.RoleUser, Status: "complete", Text: "Run the migration"},
				{ID: "a1", ThreadID: a, Role: protocol.RoleAssistant, Status: tc.status, Text: tc.text},
			}
			st.ActiveMessages[b] = []protocol.Message{
				{ID: "u2", ThreadID: b, Role: protocol.RoleUser, Status: "complete", Text: "Other thread prompt"},
			}

			current := ui.NewSignal(a)
			view := func() {
				c := ui.Current()
				theme.ApplyTheme(c.Theme().Dark, style.Color{})
				ui.DynamicOn(current.Get, func(tid string) {
					thread.ChatView(st, tid)
				})
			}
			tt := ui.NewTester(view, 920, 760)
			t.Cleanup(tt.Close)
			if !tt.HasText(tc.text) {
				t.Fatalf("open: expected full last message at once; texts=%q", tt.Texts())
			}

			current.Set(b)
			tt.Frame()
			if !tt.HasText("Other thread prompt") || tt.HasText(tc.text) {
				t.Fatalf("expected thread B shown; texts=%q", tt.Texts())
			}

			current.Set(a)
			tt.Frame()
			if !tt.HasText(tc.text) {
				t.Fatalf("switch back: last message replayed as a reveal (partial text); texts=%q", tt.Texts())
			}

			if tc.status == "streaming" {
				// A genuinely live delta still reveals over time.
				st.ActiveMessages[a][1].Text += tail
				st.Touch(state.DomainMessages)
				tt.Frame()
				if tt.HasText(tc.text + tail) {
					t.Fatalf("live delta showed at once; expected it to reveal")
				}
				tt.Advance(2 * time.Second)
				if !tt.HasText(tc.text + tail) {
					t.Fatalf("live delta never finished revealing; texts=%q", tt.Texts())
				}
			}
		})
	}
}

func TestAssistantSelectionMenuAddsSelectionToChat(t *testing.T) {
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	tid := "thr-select-quote"
	now := time.Now()
	raw := "Intro line.\n\nRun `go vet` on **this** package.\n\nOutro line."

	st.UpsertThread(protocol.Thread{ID: tid, Title: "Select quote", Status: protocol.ThreadStatusIdle, CreatedAt: now, UpdatedAt: now})
	st.OpenOrFocusThread(tid)
	st.ActiveMessages[tid] = []protocol.Message{
		{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Text: raw, CreatedAt: now, UpdatedAt: now},
	}

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 900)
	t.Cleanup(tt.Close)

	// Nothing selected: the menu has no Add to chat.
	if err := tt.RightClick("Outro line."); err != nil {
		t.Fatalf("right-click: %v", err)
	}
	if slices.Contains(menuLabels(tt), "Add to chat") {
		t.Fatalf("menu without a selection has Add to chat: %q", menuLabels(tt))
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	r, ok := tt.Find("Run go vet on this package.")
	if !ok {
		t.Fatalf("no paragraph; texts=%q", tt.Texts())
	}
	selStart := ui.Point{X: r.X + 1, Y: r.Y + r.H/2}
	selEnd := ui.Point{X: r.X + r.W - 1, Y: r.Y + r.H/2}
	tt.Drag(selStart, selEnd)

	if err := tt.RightClick("Run go vet on this package."); err != nil {
		t.Fatalf("right-click selection: %v", err)
	}
	if want := []string{"Copy", "Select All", "Copy as Markdown", "Add to chat"}; !slices.Equal(menuLabels(tt), want) {
		t.Fatalf("menu with a selection %q, want %q", menuLabels(tt), want)
	}
	if err := chooseMenuItem(tt, "Add to chat"); err != nil {
		t.Fatalf("choose Add to chat: %v", err)
	}
	tt.Frame()

	// The mounted composer takes the selection's Markdown at once, as a
	// quote paragraph (its ">" is the paragraph's style, not its text).
	if !composerHolds(tt, "Run `go vet` on **this** package.") {
		t.Fatalf("composer lacks the quoted selection; access=%+v", tt.AccessAll())
	}
	if q := st.TakeChatQuotes(tid); len(q) != 0 {
		t.Fatalf("quote left queued: %q", q)
	}
}

func TestListMessagesErrorDoesNotStorm(t *testing.T) {
	mb := &mockBackend{
		listMessagesErr: errors.New("thread not found"),
	}
	st := state.NewAppState(mb)
	st.Sound.SetMuted(true)
	const tid = "th-list-err-storm"
	now := time.Now()
	st.UpsertThread(protocol.Thread{
		ID:        tid,
		Title:     "Missing thread",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})

	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, style.Color{})
		thread.ChatView(st, tid)
	}, 980, 760)
	t.Cleanup(tt.Close)

	for range 10 {
		tt.Frame()
	}

	mb.mu.Lock()
	calls := mb.listMessagesCalls
	mb.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected ListMessages called exactly 1 time across 10 frames on error, got %d", calls)
	}

	// Reconnecting clears failure/backoff state and allows one new attempt.
	st.Connection = state.ConnReconnecting
	st.Touch(state.DomainConnection)
	tt.Frame()
	st.Connection = state.ConnConnected
	st.Touch(state.DomainConnection)
	for range 5 {
		tt.Frame()
	}

	mb.mu.Lock()
	callsAfterReconnect := mb.listMessagesCalls
	mb.mu.Unlock()
	if callsAfterReconnect != 2 {
		t.Fatalf("expected 1 retry after reconnect (total 2 calls), got %d", callsAfterReconnect)
	}
}

func TestSendAndRetryFailureRollback(t *testing.T) {
	t.Run("send failure rolls back status and removes optimistic message", func(t *testing.T) {
		mb := &mockBackend{
			sendMessageErr: errors.New("daemon rejected send"),
		}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		const tid = "th-send-fail"
		now := time.Now()
		st.UpsertThread(protocol.Thread{
			ID:        tid,
			Title:     "Send rollback",
			Status:    protocol.ThreadStatusIdle,
			CreatedAt: now,
			UpdatedAt: now,
		})
		st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.ChatView(st, tid)
		}, 1024, 760)
		t.Cleanup(tt.Close)

		if err := tt.Click("Ask anything, / for commands, @ for context"); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		tt.Type("Trigger failed send")
		tt.Frame()
		if err := tt.Click("Send"); err != nil {
			t.Fatalf("click Send: %v", err)
		}
		tt.Frame()

		if len(mb.sentMessages) != 1 {
			t.Fatalf("expected 1 SendMessage call, got %d", len(mb.sentMessages))
		}
		th, ok := st.FindThread(tid)
		if !ok {
			t.Fatal("thread missing from state")
		}
		if th.Status != protocol.ThreadStatusIdle {
			t.Fatalf("expected thread status rolled back to idle, got %q", th.Status)
		}
		if len(st.ActiveMessages[tid]) != 0 {
			t.Fatalf("expected failed optimistic message removed, got %+v", st.ActiveMessages[tid])
		}
		if st.ThreadErrors[tid] != "daemon rejected send" {
			t.Fatalf("expected ThreadErrors populated with send error, got %q", st.ThreadErrors[tid])
		}
		hasErrToast := slices.ContainsFunc(st.Toasts, func(toast state.Toast) bool {
			return toast.Kind == state.ToastError && strings.Contains(toast.Body, "daemon rejected send")
		})
		if !hasErrToast {
			t.Fatalf("expected error toast for failed send, got %+v", st.Toasts)
		}
	})

	t.Run("retry failure rolls back status and records error", func(t *testing.T) {
		mb := &mockBackend{
			retryMessageErr: errors.New("retry RPC failed"),
		}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		const tid = "th-retry-fail"
		now := time.Now()
		st.UpsertThread(protocol.Thread{
			ID:        tid,
			Title:     "Retry rollback",
			Status:    protocol.ThreadStatusIdle,

			LastRunStatus: protocol.RunStatusInterrupted,
			CreatedAt: now,
			UpdatedAt: now,
		})
		st.ActiveMessages[tid] = []protocol.Message{
			{
				ID:        "u-retry-1",
				ThreadID:  tid,
				RunID:     "run-1",
				Role:      protocol.RoleUser,
				Status:    "complete",
				Text:      "Retry this prompt",
				CreatedAt: now,
				UpdatedAt: now,
			},
		}
		st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.ChatView(st, tid)
		}, 1024, 760)
		t.Cleanup(tt.Close)
		tt.Frame()

		if err := tt.Click("Retry"); err != nil {
			t.Fatalf("click Retry: %v", err)
		}
		tt.Frame()

		if !slices.Contains(mb.calledMethods, protocol.MethodMessageRetry) {
			t.Fatalf("expected MethodMessageRetry called, got %v", mb.calledMethods)
		}
		th, ok := st.FindThread(tid)
		if !ok {
			t.Fatal("thread missing from state")
		}
		if th.Status != protocol.ThreadStatusIdle {
			t.Fatalf("expected thread status rolled back to idle after failed retry, got %q", th.Status)
		}
		if st.ThreadErrors[tid] != "retry RPC failed" {
			t.Fatalf("expected ThreadErrors populated with retry error, got %q", st.ThreadErrors[tid])
		}
		hasErrToast := slices.ContainsFunc(st.Toasts, func(toast state.Toast) bool {
			return toast.Kind == state.ToastError && strings.Contains(toast.Body, "retry RPC failed")
		})
		if !hasErrToast {
			t.Fatalf("expected error toast for failed retry, got %+v", st.Toasts)
		}
	})

	t.Run("edit and version switch failure roll back message state", func(t *testing.T) {
		mb := &mockBackend{
			editMessageErr:   errors.New("edit rejected"),
			switchVersionErr: errors.New("version switch rejected"),
		}
		st := state.NewAppState(mb)
		st.Sound.SetMuted(true)
		const tid = "th-edit-ver-fail"
		now := time.Now()
		st.UpsertThread(protocol.Thread{
			ID:        tid,
			Title:     "Edit and version rollback",
			Status:    protocol.ThreadStatusIdle,
			CreatedAt: now,
			UpdatedAt: now,
		})
		st.ActiveMessages[tid] = []protocol.Message{
			{
				ID:            "u-ver-1",
				ThreadID:      tid,
				Role:          protocol.RoleUser,
				Status:        "complete",
				Text:          "Version one text",
				ActiveVersion: 1,
				VersionCount:  2,
				Versions: []protocol.MessageVersion{
					{VersionID: "v1", Index: 1, Text: "Version one text", CreatedAt: now},
					{VersionID: "v2", Index: 2, Text: "Version two text", CreatedAt: now},
				},
				CreatedAt: now,
				UpdatedAt: now,
			},
		}
		st.Navigate(state.Route{Kind: state.RouteThread, ID: tid})

		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, style.Color{})
			thread.ChatView(st, tid)
		}, 1024, 760)
		t.Cleanup(tt.Close)
		tt.Frame()

		if err := tt.Click("Next version"); err != nil {
			t.Fatalf("click Next version: %v", err)
		}
		tt.Frame()
		msg := st.ActiveMessages[tid][0]
		if msg.ActiveVersion != 1 || msg.Text != "Version one text" {
			t.Fatalf("expected failed version switch rolled back to v1, got active=%d text=%q", msg.ActiveVersion, msg.Text)
		}
		hasSwitchToast := slices.ContainsFunc(st.Toasts, func(toast state.Toast) bool {
			return toast.Kind == state.ToastError && strings.Contains(toast.Body, "version switch rejected")
		})
		if !hasSwitchToast {
			t.Fatalf("expected error toast for failed version switch, got %+v", st.Toasts)
		}

		st.Toasts = nil
		if err := tt.Click("Edit"); err != nil {
			t.Fatalf("click Edit: %v", err)
		}
		if err := tt.Click("Send edited message"); err != nil {
			t.Fatalf("click Send edited message: %v", err)
		}
		tt.Frame()
		msg = st.ActiveMessages[tid][0]
		if msg.VersionCount != 2 || len(msg.Versions) != 2 || msg.ActiveVersion != 1 || msg.Text != "Version one text" {
			t.Fatalf("expected failed edit rolled back to original 2 versions, got count=%d len=%d active=%d text=%q", msg.VersionCount, len(msg.Versions), msg.ActiveVersion, msg.Text)
		}
		hasEditToast := slices.ContainsFunc(st.Toasts, func(toast state.Toast) bool {
			return toast.Kind == state.ToastError && strings.Contains(toast.Body, "edit rejected")
		})
		if !hasEditToast {
			t.Fatalf("expected error toast for failed edit, got %+v", st.Toasts)
		}
	})
}

func TestReactiveHygieneHomeAndChatView(t *testing.T) {
	assertCleanHygiene := func(t *testing.T, name string, tt *ui.Tester) {
		t.Helper()
		if u := tt.Untracked(); len(u) > 0 {
			t.Errorf("%s: untracked reads: %v", name, u)
		}
		if w := tt.OwnedWrites(); len(w) > 0 {
			t.Errorf("%s: owned writes: %v", name, w)
		}
		if se := tt.StaticEffects(); len(se) > 0 {
			t.Errorf("%s: static effects: %v", name, se)
		}
	}

	t.Run("HomeView", func(t *testing.T) {
		st := state.NewAppState(&mockBackend{})
		st.Sound.SetMuted(true)
		st.Projects = []protocol.Project{{ID: "p1", Name: "glitched-nova", RootPath: "/tmp/nova", DefaultBranch: "main"}}
		st.SetProviders([]protocol.ProviderInfo{{
			ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4-6",
			Capabilities: protocol.ProviderCapabilities{SteerInFlight: true},
			Models:       []protocol.ModelInfo{{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true, SupportsEffort: true}},
		}})
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			thread.HomeView(st)
		}, 1200, 800)
		t.Cleanup(tt.Close)
		tt.Frame()
		tt.SetDark(true)
		tt.Frame()
		assertCleanHygiene(t, "HomeView", tt)
	})

	t.Run("ChatView_keeps_composer_focus_on_stream_deltas", func(t *testing.T) {
		st := state.NewAppState(&mockBackend{})
		st.Sound.SetMuted(true)
		const tid = "th-hygiene"
		now := time.Now()
		st.SetProviders([]protocol.ProviderInfo{{
			ID: "claude", Name: "Claude Code", Available: true, Authenticated: true, DefaultModel: "claude-sonnet-4-6",
			Capabilities: protocol.ProviderCapabilities{SteerInFlight: true},
			Models:       []protocol.ModelInfo{{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Claude Sonnet 4.6", Enabled: true, SupportsEffort: true}},
		}})
		st.UpsertThread(protocol.Thread{ID: tid, Title: "Hygiene", Status: protocol.ThreadStatusWorking, ActiveRunID: "run-1", ProviderID: "claude", ModelID: "claude-sonnet-4-6", CreatedAt: now, UpdatedAt: now})
		st.ActiveMessages[tid] = []protocol.Message{
			{ID: "u1", ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: "Explain streaming", CreatedAt: now, UpdatedAt: now},
			{ID: "a1", ThreadID: tid, Role: protocol.RoleAssistant, Status: "streaming", Text: "Chunk 1", CreatedAt: now, UpdatedAt: now},
		}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			thread.ChatView(st, tid)
		}, 1200, 800)
		t.Cleanup(tt.Close)

		placeholder := "Steer the agent... (Enter sends into this turn, / for commands, @ for context)"
		if err := tt.Click(placeholder); err != nil {
			t.Fatalf("focus composer: %v", err)
		}
		tt.Type("draft ")
		st.ActiveMessages[tid][1].Text += " Chunk 2"
		st.Touch(state.DomainMessages)
		tt.Advance(300 * time.Millisecond)
		if !tt.Focused(placeholder) {
			t.Fatalf("composer lost focus across streaming delta")
		}
		tt.Type("more")
		if info, _ := tt.AccessNamed(placeholder); info.Value != "draft more" {
			t.Fatalf("composer draft = %q, want %q", info.Value, "draft more")
		}
		assertCleanHygiene(t, "ChatView", tt)
	})

	t.Run("ChatView_with_permission_card", func(t *testing.T) {
		st := state.NewAppState(&mockBackend{})
		st.Sound.SetMuted(true)
		const tid = "th-hygiene-perm"
		now := time.Now()
		st.UpsertThread(protocol.Thread{ID: tid, Title: "Hygiene permission", Status: protocol.ThreadStatusWaiting, CreatedAt: now, UpdatedAt: now})
		st.ActiveRequests[tid] = []protocol.RuntimeRequest{
			{ID: "req-p1", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow one", ToolName: "Bash", CreatedAt: now},
			{ID: "req-p2", ThreadID: tid, Kind: protocol.RequestKindPermission, Status: protocol.RequestStatusPending, Title: "Allow two", ToolName: "Bash", CreatedAt: now},
		}
		tt := ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			thread.ChatView(st, tid)
		}, 1200, 800)
		t.Cleanup(tt.Close)
		tt.Frame()
		if err := tt.Click("Allow two"); err != nil {
			t.Fatalf("switch card: %v", err)
		}
		tt.Frame()
		assertCleanHygiene(t, "ChatView with a permission card", tt)
	})
}

// The hub's text has the time in UTC.
func TestFailedSetupSaysTheLocalTime(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	at := time.Now().Add(2 * time.Hour)
	st.ApplyLaunches([]protocol.Launch{{ID: "pending-1", Rev: 3, Status: protocol.LaunchFailed, Kind: protocol.ThreadKindThread, Title: "Ship it",
		Prompt: "Ship the login", Error: "No more starts until " + protocol.UTCMinute(at) + "."}}, time.Now())
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, "pending-1")
	}, 720, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	tt.Frame()
	if want := "No more starts until " + state.LocalTimes(protocol.UTCMinute(at)) + "."; !tt.HasText(want) {
		t.Errorf("no %q in %q", want, tt.Texts())
	}
}

func TestMessageWaitsForTheMachine(t *testing.T) {
	st := state.NewAppState(&mockBackend{})
	const tid = "th-asleep"
	st.UpsertThread(protocol.Thread{ID: tid, Title: "Asleep", Status: protocol.ThreadStatusIdle, CreatedAt: time.Now()})
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		thread.ChatView(st, tid)
	}, 720, 700)
	t.Cleanup(tt.Close)
	set := func(reason string) {
		st.QueuedMessages[tid] = []protocol.QueuedMessage{{ID: "w", ThreadID: tid, Text: "hello", Mode: protocol.QueuedMessageModeWaiting, Error: reason}}
		st.Touch(state.DomainMessages, state.DomainData)
		tt.Frame()
	}
	set("")
	if !tt.HasText("Waiting for the machine to wake (1)") || tt.HasText("Queued follow-ups (1)") || tt.HasText("Send now") || tt.HasText("Retry") {
		t.Errorf("texts %q", tt.Texts())
	}
	at := time.Now().Add(2 * time.Hour)
	st.QueuedMessages[tid][0].Reason = "boat.dev allows no more starts until " + protocol.UTCMinute(at) + ". Nova tries again then."
	st.Touch(state.DomainMessages, state.DomainData)
	tt.Frame()
	if !tt.HasText("Waiting for the machine to wake (1)") || !tt.HasText("no more starts until "+state.LocalTimes(protocol.UTCMinute(at))+". Nova tries again then.") || tt.HasText("Retry") {
		t.Errorf("held: %q", tt.Texts())
	}
	const reason = "Boat could not resume the machine, because the account has no credits left for this month"
	set(reason)
	if !tt.HasText("Not delivered (1)") || !tt.HasText(reason) || !tt.HasText("Discard") {
		t.Errorf("texts %q", tt.Texts())
	}
	if err := tt.Click("Retry"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Waiting for the machine to wake (1)") {
		t.Errorf("after Retry: %q", tt.Texts())
	}
	if err := tt.Click("Cancel queued message"); err != nil {
		t.Fatal(err)
	}
	if len(st.QueuedMessages[tid]) != 0 {
		t.Errorf("left %+v", st.QueuedMessages[tid])
	}
}
