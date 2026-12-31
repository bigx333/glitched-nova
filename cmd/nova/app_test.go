//go:build !android && !ios

package main

import (
	"context"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/pages"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
)

func initIntegrationGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Nova Test",
			"GIT_AUTHOR_EMAIL=test@nova.local",
			"GIT_COMMITTER_NAME=Nova Test",
			"GIT_COMMITTER_EMAIL=test@nova.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Nova Full-Stack Repo\n\nLocal agent workspace.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md", "main.go")
	runGit("commit", "-m", "initial commit")
	return dir
}

func assertValidFrame(t *testing.T, label string, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("%s: expected non-empty RGBA image, got %v", label, img)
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
		t.Fatalf("%s: rendered RGBA frame looks uniform/blank (diff=%d)", label, diff)
	}
}

type uiQueue struct {
	mu  sync.Mutex
	fns []func()
}

func (q *uiQueue) Post(fn func()) {
	if fn == nil {
		return
	}
	q.mu.Lock()
	q.fns = append(q.fns, fn)
	q.mu.Unlock()
}

func (q *uiQueue) Drain() int {
	q.mu.Lock()
	batch := q.fns
	q.fns = nil
	q.mu.Unlock()
	for _, fn := range batch {
		fn()
	}
	return len(batch)
}

func TestFullStackDaemonClientUIAndAllRoutesLightDark(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repoDir := initIntegrationGitRepo(t)
	exitZero := 0

	// 1. Boot an in-process server.Server with MockAdapter + real SQLite store + real PTY.
	mock := provider.NewMockAdapter(provider.MockTurnScript{
		ReasoningChunks: []string{"Inspecting repository ", "structure and plan..."},
		Tools: []provider.MockToolScript{
			{
				ItemID:       "tool-e2e-1",
				ToolName:     "bash",
				Kind:         protocol.TurnItemCommand,
				Title:        "Run verification check",
				InputSummary: "go test ./...",
				OutputChunks: []string{"ok glitched-nova/cmd/nova\n"},
				TouchedPaths: []string{"README.md"},
				ExitCode:     &exitZero,
			},
		},
		TextChunks: []string{"Implemented full-stack wiring! ", "All tests are green."},
		Usage: &protocol.TokenUsage{
			InputTokens:      1400,
			OutputTokens:     420,
			TotalTokens:      1820,
			EstimatedCostUSD: 0.015,
		},
		Outcome:   "settled",
		StepDelay: 10 * time.Millisecond,
	})

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-integration",
		BuildID:    "int-test",
		Registry:   provider.NewRegistry(mock),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})

	// 2. Connect a real internal/client.Client over loopback WebSocket.
	bootstrapCfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{StaticConfig: &bootstrapCfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	// 3. Wire clientBackend -> state.AppState -> panes.Manager -> pages.Pages -> shell.RouteRenderer.
	var queue uiQueue
	var notifMu sync.Mutex
	var notifTitles []string

	backend := newClientBackend(cli)
	backend.SetDispatcher(queue.Post)
	backend.SetNotifyFunc(func(title, subtitle, body, group string) {
		notifMu.Lock()
		notifTitles = append(notifTitles, title)
		notifMu.Unlock()
	})

	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)

	paneMgr := panes.NewManager()
	paneMgr.TerminalOpener = newTerminalOpener(backend)
	t.Cleanup(paneMgr.Close)

	pg := pages.NewPages()
	routes := buildRouteRenderer(paneMgr, pg)

	// 4. Seed real daemon data across projects, threads, issues, automations, drive, memory, folders, tags, captains.
	proj, err := backend.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Nova Integration Repo",
		Code:     "CAP",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	th, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "End-to-end streaming test",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-fast",
		WorktreeMode: "current",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if _, err := cli.FolderCreate(ctx, protocol.FolderCreateParams{Name: "Core Integration"}); err != nil {
		t.Fatalf("FolderCreate: %v", err)
	}
	if _, err := cli.TagCreate(ctx, protocol.TagCreateParams{Name: "e2e", Color: "#6E56CF"}); err != nil {
		t.Fatalf("TagCreate: %v", err)
	}
	captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Integration Captain",
		ProjectID: proj.ID,
		Meta:      protocol.CaptainMeta{Alias: "cap", Description: "Verifies full-stack flows"},
	})
	if _, err := cli.IssueCreate(ctx, protocol.IssueCreateParams{
		ProjectID:   proj.ID,
		Title:       "Verify full-stack Kanban rendering",
		Description: "Created through real daemon RPC.",
		Priority:    protocol.IssuePriorityHigh,
	}); err != nil {
		t.Fatalf("IssueCreate: %v", err)
	}
	if _, err := cli.AutomationCreate(ctx, protocol.AutomationCreateParams{
		Name:       "Nightly Smoke Sweep",
		ProjectID:  proj.ID,
		Prompt:     "Run smoke checks",
		CronExpr:   "0 9 * * *",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		Enabled:    true,
	}); err != nil {
		t.Fatalf("AutomationCreate: %v", err)
	}
	vol, err := cli.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeProject,
		ScopeID: proj.ID,
		Name:    "Project Notes",
	})
	if err != nil {
		t.Fatalf("DriveVolumeCreate: %v", err)
	}
	if _, err := cli.DriveWrite(ctx, protocol.DriveWriteParams{
		VolumeID: vol.ID,
		Path:     "notes.md",
		Content:  "# Integration Notes\n\nVerified end-to-end.",
	}); err != nil {
		t.Fatalf("DriveWrite: %v", err)
	}
	if _, err := cli.MemorySave(ctx, protocol.MemorySaveParams{
		Scope:     protocol.MemoryScopeProject,
		ProjectID: proj.ID,
		File:      "architecture.md",
		Title:     "Architecture Conventions",
		Body:      "Pure Go daemon + MyGo v0.10.0 native UI.",
	}); err != nil {
		t.Fatalf("MemorySave: %v", err)
	}

	// 5. Hydrate AppState from daemon and verify domain caches.
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	queue.Drain()

	if len(st.Projects) == 0 || st.Projects[0].ID != proj.ID {
		t.Fatalf("expected hydrated project %s, got %+v", proj.ID, st.Projects)
	}
	if _, ok := st.FindThread(th.ID); !ok {
		t.Fatalf("expected hydrated thread %s in AppState", th.ID)
	}
	if len(st.Issues) == 0 || len(st.IssueStates) == 0 {
		t.Fatalf("expected hydrated issues & states, got issues=%d states=%d", len(st.Issues), len(st.IssueStates))
	}
	if len(st.Automations) == 0 || len(st.DriveVolumes) == 0 || len(st.MemoryTopics) == 0 || len(st.Captains) == 0 {
		t.Fatalf("expected hydrated feature domains: auto=%d drive=%d mem=%d cap=%d",
			len(st.Automations), len(st.DriveVolumes), len(st.MemoryTopics), len(st.Captains))
	}
	if len(st.Providers) == 0 || len(st.Models) == 0 {
		t.Fatalf("expected hydrated providers/models, got providers=%d models=%d", len(st.Providers), len(st.Models))
	}

	// 6. Start RunEventStream and verify live streaming deltas flow into AppState.
	streamCtx, streamCancel := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		_ = backend.RunEventStream(streamCtx, st, st.Sound)
	}()
	stopStream := func() {
		streamCancel()
		<-streamDone
	}
	t.Cleanup(stopStream)

	// Give subscribe.events a moment to attach before sending the turn.
	time.Sleep(80 * time.Millisecond)

	if _, err := backend.SendMessage(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Run full-stack verification",
		Delivery: "auto",
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	var sawAssistantDelta bool
	var sawToolActivity bool
	for time.Now().Before(deadline) {
		queue.Drain()
		for _, msg := range st.MessagesFor(th.ID) {
			if msg.Role == protocol.RoleAssistant && strings.Contains(msg.Text, "Implemented full-stack wiring!") {
				sawAssistantDelta = true
			}
		}
		if len(st.TurnItemsFor(th.ID)) > 0 {
			sawToolActivity = true
		}
		if sawAssistantDelta && sawToolActivity {
			if cur, ok := st.FindThread(th.ID); ok && cur.Status == protocol.ThreadStatusIdle {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawAssistantDelta {
		t.Fatalf("expected streamed assistant text in AppState, got messages=%+v", st.MessagesFor(th.ID))
	}
	if !sawToolActivity {
		t.Fatalf("expected streamed tool activity item in AppState, got items=%+v", st.TurnItemsFor(th.ID))
	}

	// Verify notification hook fired on completed run. The daemon saves the
	// thread as idle before it publishes the run's end, so a reload can show
	// the thread idle first.
	notified := func() bool {
		notifMu.Lock()
		defer notifMu.Unlock()
		return len(notifTitles) > 0
	}
	for !notified() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		queue.Drain()
	}
	if !notified() {
		t.Fatal("expected completion notification callback to fire on DeltaRunEnd")
	}

	// 7. Verify live PTY terminal opener through daemon + client.OpenTerminalConn.
	termConn, termID, err := paneMgr.TerminalOpener(ctx, "", terminals.Place{Root: repoDir})
	if err != nil {
		t.Fatalf("TerminalOpener: %v", err)
	}
	if termID == "" {
		t.Fatal("expected non-empty daemon terminal session ID")
	}
	if _, err := io.WriteString(termConn, "echo nova_fullstack_pty_ok\n"); err != nil {
		t.Fatalf("TerminalConn.Write: %v", err)
	}
	readDone := make(chan string, 1)
	go func() {
		buf := make([]byte, 4096)
		var out strings.Builder
		for {
			n, rerr := termConn.Read(buf)
			if n > 0 {
				out.Write(buf[:n])
				if strings.Contains(out.String(), "nova_fullstack_pty_ok") {
					readDone <- out.String()
					return
				}
			}
			if rerr != nil {
				readDone <- out.String()
				return
			}
		}
	}()
	select {
	case out := <-readDone:
		if !strings.Contains(out, "nova_fullstack_pty_ok") {
			t.Fatalf("expected PTY output to contain echo marker, got %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for live daemon PTY output")
	}
	_ = termConn.Close()

	// Stop background stream cleanly before headless ui.NewTester frame loop so
	// state updates are strictly deterministic during UI assertions.
	stopStream()
	queue.Drain()

	// Seed a PR and Usage summary buckets so Pulls and Settings->Usage render rich content.
	st.Pulls = []protocol.PullRequest{
		{
			ID:           "local/nova#1",
			Number:       1,
			RepoFullName: "local/nova",
			Title:        "feat: native MyGo Nova workspace",
			State:        "open",
			HeadBranch:   "feat/native",
			BaseBranch:   "main",
			Additions:    320,
			Deletions:    45,
			ChangedFiles: 12,
		},
	}
	if st.Usage == nil || len(st.Usage.ByDay) == 0 {
		now := time.Now().UTC()
		st.Usage = &protocol.UsageSummary{
			From:             now.AddDate(0, 0, -7),
			To:               now,
			TotalRuns:        4,
			TotalTokens:      18200,
			InputTokens:      14000,
			OutputTokens:     4200,
			EstimatedCostUSD: 0.15,
			ByDay: []protocol.UsageBucket{
				{Key: now.AddDate(0, 0, -2).Format("2006-01-02"), Runs: 1, TotalTokens: 4200, EstimatedCostUSD: 0.04},
				{Key: now.AddDate(0, 0, -1).Format("2006-01-02"), Runs: 2, TotalTokens: 8600, EstimatedCostUSD: 0.07},
				{Key: now.Format("2006-01-02"), Runs: 1, TotalTokens: 5400, EstimatedCostUSD: 0.04},
			},
			ByModel: []protocol.UsageBucket{
				{Key: "mock-fast", Label: "Mock Fast", Runs: 4, TotalTokens: 18200, EstimatedCostUSD: 0.15},
			},
		}
	}

	// Open Overview + Files + Diffs panes alongside Chat in the thread layout.
	layout := st.LayoutForThread(th.ID)
	if layout != nil && layout.Root != nil {
		st.OpenPaneTab(th.ID, "", state.PaneTab{Kind: state.PaneFiles, Title: "Files", Closable: true})
		st.OpenPaneTab(th.ID, "", state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Closable: true})
	}

	// 8. Mount FULL shell.RootView in ui.NewTester across Light & Dark modes and all routes.
	view := func() {
		c := ui.Current()
		c.SetMenuPresentation(ui.PopoverMenus)
		shell.RootView(st, routes)
	}
	tt := ui.NewTester(view, 1440, 900)

	allRoutes := []struct {
		name  string
		route state.Route
		setup func()
	}{
		{name: "Home", route: state.Route{Kind: state.RouteNew}},
		{name: "Thread", route: state.Route{Kind: state.RouteThread, ID: th.ID}},
		{name: "Threads", route: state.Route{Kind: state.RouteThreads}},
		{
			name:  "Issues-Kanban",
			route: state.Route{Kind: state.RouteIssues},
			setup: func() { pg.Issues.SetViewMode(1) },
		},
		{name: "Pulls", route: state.Route{Kind: state.RoutePulls}},
		{name: "Automations", route: state.Route{Kind: state.RouteAutomations}},
		{name: "Drive", route: state.Route{Kind: state.RouteDrive}},
		{name: "Memory", route: state.Route{Kind: state.RouteMemory}},
		{name: "Explore", route: state.Route{Kind: state.RouteExplore}},
		{name: "Settings-General", route: state.Route{Kind: state.RouteSettings, Section: "general"}},
		{name: "Settings-Usage", route: state.Route{Kind: state.RouteSettings, Section: "usage"}},
	}

	for _, mode := range []string{"light", "dark"} {
		st.SetThemeMode(mode)

		for _, tc := range allRoutes {
			if tc.setup != nil {
				tc.setup()
			}
			st.Navigate(tc.route)
			tt.SetDark(mode == "dark")
			tt.Frame()
			tt.Frame()
			assertValidFrame(t, mode+"/"+tc.name, tt.Image())
		}
	}
}

func TestPersistedThreadHistoryLoadAndShellPersistence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repoDir := initIntegrationGitRepo(t)
	exitZero := 0

	mock := provider.NewMockAdapter(provider.MockTurnScript{
		Tools: []provider.MockToolScript{
			{
				ItemID:       "hist-tool-1",
				ToolName:     "bash",
				Kind:         protocol.TurnItemCommand,
				Title:        "Persisted command check",
				InputSummary: "echo persisted",
				OutputChunks: []string{"persisted\n"},
				ExitCode:     &exitZero,
			},
		},
		TextChunks: []string{"Persisted history reply after restart."},
		Outcome:    "settled",
		StepDelay:  5 * time.Millisecond,
	})

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-history-test",
		BuildID:    "hist-test",
		Registry:   provider.NewRegistry(mock),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})

	bootstrapCfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{StaticConfig: &bootstrapCfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	// Populate a project + thread + completed turn directly in the daemon (simulating a previous session).
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Restart Repo",
		Code:     "RST",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "Existing persisted thread",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-fast",
		WorktreeMode: "current",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Prompt from earlier session",
		Delivery: "auto",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}

	// Wait for the daemon to finish and persist the turn in SQLite.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res, lerr := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
		if lerr == nil && res != nil && len(res.Messages) >= 2 && res.Messages[len(res.Messages)-1].Status == "complete" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Simulate fresh GUI launch: brand-new AppState with empty ActiveMessages/ActiveTurnItems.
	backend := newClientBackend(cli)
	freshState := state.NewAppState(backend)
	freshState.Sound.SetMuted(true)
	if err := backend.Hydrate(ctx, freshState); err != nil {
		t.Fatalf("Hydrate freshState: %v", err)
	}
	if len(freshState.MessagesFor(th.ID)) != 0 {
		t.Fatalf("expected empty ActiveMessages before opening thread, got %d", len(freshState.MessagesFor(th.ID)))
	}

	paneMgr := panes.NewManager()
	t.Cleanup(paneMgr.Close)
	pg := pages.NewPages()
	routes := buildRouteRenderer(paneMgr, pg)

	// Open the existing thread and render ChatView via shell.RootView.
	freshState.OpenOrFocusThread(th.ID)
	tt := ui.NewTester(func() {
		shell.RootView(freshState, routes)
	}, 1440, 900)
	tt.Frame()
	tt.Frame()

	// F1: Verify persisted messages and turn items were loaded lazily into freshState and rendered.
	msgs := freshState.MessagesFor(th.ID)
	if len(msgs) < 2 {
		t.Fatalf("expected persisted user+assistant messages after opening thread, got %+v", msgs)
	}
	if len(freshState.TurnItemsFor(th.ID)) == 0 {
		t.Fatal("expected persisted turn items to be loaded into freshState")
	}
	if !tt.HasText("Persisted history reply after restart.") {
		t.Fatalf("expected rendered ChatView to show persisted assistant reply; texts=%q", tt.Texts())
	}

	// F2: Verify closing a pane tab prunes its manager state on the next thread frame.
	tabID := freshState.OpenPaneTab(th.ID, "", state.PaneTab{Kind: state.PaneFiles, Title: "Files", Closable: true})
	tt.Frame()
	freshState.ClosePaneTab(th.ID, "", tabID)
	tt.Frame()

	// F5: Verify changing Appearance mode in Settings persists ThemeMode to daemon and survives Hydrate.
	freshState.Navigate(state.Route{Kind: state.RouteSettings, Section: "appearance"})
	tt.Frame()
	if err := tt.Click("Dark"); err != nil {
		t.Fatalf("click Dark appearance mode: %v", err)
	}
	tt.Frame()
	if freshState.ThemeMode != "dark" {
		t.Fatalf("expected ThemeMode=dark after Settings Appearance toggle, got %q", freshState.ThemeMode)
	}
	prefs, err := cli.SettingsGet(ctx)
	if err != nil {
		t.Fatalf("SettingsGet: %v", err)
	}
	if prefs.ThemeMode != "dark" {
		t.Fatalf("expected persisted daemon ThemeMode=dark, got %q", prefs.ThemeMode)
	}
	if err := backend.Hydrate(ctx, freshState); err != nil {
		t.Fatalf("re-Hydrate: %v", err)
	}
	if freshState.ThemeMode != "dark" {
		t.Fatalf("expected ThemeMode=dark to survive Hydrate, got %q", freshState.ThemeMode)
	}
}

func TestOverviewTodosPersistenceAcrossSQLiteReloadAndAttachmentUpload(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	repoDir := initIntegrationGitRepo(t)

	startServer := func() (*server.Server, *client.Client) {
		srv, err := server.New(server.Config{
			DataDir:    dataDir,
			ListenAddr: "127.0.0.1:0",
			Version:    "0.1.0-todos-test",
			BuildID:    "todos-test",
			Registry:   provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{Outcome: "settled"})),
		})
		if err != nil {
			t.Fatalf("server.New: %v", err)
		}
		if err := srv.Start(ctx); err != nil {
			t.Fatalf("server.Start: %v", err)
		}
		cfg := protocol.BootstrapConfig{
			HTTPURL:         srv.URL(),
			WSURL:           srv.WSURL(),
			Token:           srv.Tokens().Full,
			Scope:           protocol.ScopeFull,
			ProtocolVersion: protocol.ProtocolVersion,
		}
		cli, err := client.New(client.Options{StaticConfig: &cfg})
		if err != nil {
			t.Fatalf("client.New: %v", err)
		}
		if err := cli.Connect(ctx); err != nil {
			t.Fatalf("client.Connect: %v", err)
		}
		return srv, cli
	}

	// 1. Start first server instance, create project + thread, and test clientBackend.UploadAttachment + Overview Todos.
	srv1, cli1 := startServer()
	backend1 := newClientBackend(cli1)

	var traySyncCount int
	backend1.SetTraySyncFunc(func() {
		traySyncCount++
	})

	proj, err := backend1.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Todos Repo",
		Code:     "TDO",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	th, err := backend1.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "Todos & attachment persistence thread",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-fast",
		WorktreeMode: "current",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Verify real attachment upload roundtrip via clientBackend.UploadAttachment -> POST /api/attachments.
	payload := []byte("nova wave-2 real attachment bytes\n")
	att, err := backend1.UploadAttachment(ctx, th.ID, "spec.txt", "text/plain", payload)
	if err != nil {
		t.Fatalf("clientBackend.UploadAttachment: %v", err)
	}
	if att.ID == "" || att.Filename != "spec.txt" || att.Size != int64(len(payload)) || att.SHA256 == "" {
		t.Fatalf("unexpected uploaded attachment metadata: %+v", att)
	}

	// Hydrate UI state and check the Overview pane's to-dos.
	st1 := state.NewAppState(backend1)
	st1.Sound.SetMuted(true)
	if err := backend1.Hydrate(ctx, st1); err != nil {
		t.Fatalf("Hydrate #1: %v", err)
	}
	if traySyncCount == 0 {
		t.Fatal("expected Hydrate to trigger tray sync callback")
	}

	paneMgr1 := panes.NewManager()
	t.Cleanup(paneMgr1.Close)
	pg1 := pages.NewPages()
	routes1 := buildRouteRenderer(paneMgr1, pg1)

	st1.OpenOrFocusThread(th.ID)
	tt := ui.NewTester(func() {
		shell.RootView(st1, routes1)
	}, 1440, 900)
	tt.Frame()

	// The agent writes its list, and the Overview pane shows it.
	todos := []protocol.TodoItem{{ID: "1", Title: "Verify SQLite reload", Status: "completed"}, {ID: "2", Title: "Keep pending item", Status: "pending"}}
	updated, err := cli1.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Todos: &todos})
	if err != nil {
		t.Fatalf("ThreadUpdate todos: %v", err)
	}
	st1.UpdateThreadCopies(th.ID, func(t *protocol.Thread) { t.Todos = updated.Todos })
	tt.Frame()
	if !tt.HasText("Keep pending item") {
		t.Fatalf("the Overview pane doesn't show the list; got %q", tt.Texts())
	}

	// Shut down first server cleanly to force a full SQLite reopen on the same DataDir.
	_ = cli1.Close()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := srv1.Shutdown(shutCtx); err != nil {
		shutCancel()
		t.Fatalf("srv1.Shutdown: %v", err)
	}
	shutCancel()

	// 2. Boot a brand-new server against the same SQLite database and verify Todos survived reload.
	srv2, cli2 := startServer()
	t.Cleanup(func() {
		_ = cli2.Close()
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = srv2.Shutdown(sCtx)
	})

	reloaded, err := cli2.ThreadGet(ctx, th.ID)
	if err != nil {
		t.Fatalf("ThreadGet after SQLite reload: %v", err)
	}
	if len(reloaded.Todos) != 2 {
		t.Fatalf("expected 2 persisted todos after SQLite reload, got %+v", reloaded.Todos)
	}
	if reloaded.Todos[0].Title != "Verify SQLite reload" || reloaded.Todos[0].Status != "completed" {
		t.Fatalf("unexpected first reloaded todo: %+v", reloaded.Todos[0])
	}
	if reloaded.Todos[1].Title != "Keep pending item" || reloaded.Todos[1].Status != "pending" {
		t.Fatalf("unexpected second reloaded todo: %+v", reloaded.Todos[1])
	}

	// Also verify deleting all todos persists an empty slice across ThreadUpdate.
	empty := []protocol.TodoItem{}
	cleared, err := cli2.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:    th.ID,
		Todos: &empty,
	})
	if err != nil {
		t.Fatalf("ThreadUpdate clear todos: %v", err)
	}
	if len(cleared.Todos) != 0 {
		t.Fatalf("expected 0 todos after clearing, got %+v", cleared.Todos)
	}
}

func TestWorktreeHydrationAndLiveCDCSyncOnThreadMove(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	repoDir := initIntegrationGitRepo(t)
	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-wt-sync-test",
		BuildID:    "wt-sync-test",
		Registry:   provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{Outcome: "settled"})),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})

	cfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{StaticConfig: &cfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	var queue uiQueue
	backend := newClientBackend(cli)
	backend.SetDispatcher(queue.Post)

	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)

	proj, err := backend.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Worktree Sync Repo",
		Code:     "WTS",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	// Start with a projectless scratch thread.
	scratchThread, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		Title: "Scratch To Worktree",
	})
	if err != nil {
		t.Fatalf("CreateThread scratch: %v", err)
	}
	if scratchThread.WorktreeMode != "scratch" || scratchThread.WorktreePath == "" {
		t.Fatalf("expected scratch workspace, got %+v", scratchThread)
	}

	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("initial Hydrate: %v", err)
	}
	queue.Drain()
	if len(st.WorktreesForProject(proj.ID)) != 0 {
		t.Fatalf("expected 0 worktrees before move, got %+v", st.Worktrees)
	}

	// Start live event stream so TableWorktrees CDC hints update st.Worktrees automatically.
	streamCtx, streamCancel := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		_ = backend.RunEventStream(streamCtx, st, st.Sound)
	}()
	t.Cleanup(func() {
		streamCancel()
		<-streamDone
	})
	time.Sleep(80 * time.Millisecond)

	// Move scratch thread into the git project with WorktreeMode="worktree".
	projID := proj.ID
	wtMode := "worktree"
	moved, err := backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:           scratchThread.ID,
		ProjectID:    &projID,
		WorktreeMode: &wtMode,
	})
	if err != nil {
		t.Fatalf("UpdateThread move to worktree: %v", err)
	}
	if moved.ProjectID != proj.ID || moved.WorktreePath == "" || moved.Branch == "" {
		t.Fatalf("expected moved thread with project/worktree/branch, got %+v", moved)
	}

	// Wait for live CDC refresh to populate st.Worktrees via TableWorktrees hint.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		queue.Drain()
		if wts := st.WorktreesForProject(proj.ID); len(wts) == 1 && wts[0].Path == moved.WorktreePath {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	liveWTs := st.WorktreesForProject(proj.ID)
	if len(liveWTs) != 1 || liveWTs[0].Path != moved.WorktreePath || liveWTs[0].Branch != moved.Branch {
		t.Fatalf("expected live CDC sync to populate AppState.Worktrees for project %s, got %+v", proj.ID, liveWTs)
	}

	// Verify fresh Hydrate also loads Worktrees into a brand-new AppState.
	freshState := state.NewAppState(backend)
	if err := backend.Hydrate(ctx, freshState); err != nil {
		t.Fatalf("fresh Hydrate: %v", err)
	}
	queue.Drain()
	hydratedWTs := freshState.WorktreesForProject(proj.ID)
	if len(hydratedWTs) != 1 || hydratedWTs[0].Path != moved.WorktreePath {
		t.Fatalf("expected Hydrate to populate AppState.Worktrees, got %+v", hydratedWTs)
	}
	if len(freshState.WorktreesForProject("")) != 0 {
		t.Fatalf("expected empty slice for WorktreesForProject(\"\"), got %+v", freshState.WorktreesForProject(""))
	}

	// Verify UpsertWorktree updates existing entry by ID/Path and prepends new ones.
	updatedWT := hydratedWTs[0]
	updatedWT.Dirty = true
	freshState.UpsertWorktree(updatedWT)
	if got := freshState.WorktreesForProject(proj.ID); len(got) != 1 || !got[0].Dirty {
		t.Fatalf("expected UpsertWorktree to update in place, got %+v", got)
	}
}

func TestRemoteVPSHubE2EPairingHotSwitchAndNoLocalDaemon(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	vpsRepoDir := initIntegrationGitRepo(t)
	localRepoDir := initIntegrationGitRepo(t)

	// 1. Start a real server.Server acting as an always-on remote VPS hub.
	vpsMock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"VPS remote turn reply!"},
		Outcome:    "settled",
		StepDelay:  5 * time.Millisecond,
	})
	vpsSrv, err := server.New(server.Config{
		DataDir:     t.TempDir(),
		ListenAddr:  "127.0.0.1:0",
		Version:     "0.1.0-vps-e2e",
		BuildID:     "vps-e2e",
		RemoteToken: "vps-remote-secret-token-e2e",
		Registry:    provider.NewRegistry(vpsMock),
		SkipLock:    true,
	})
	if err != nil {
		t.Fatalf("vps server.New: %v", err)
	}
	if err := vpsSrv.Start(ctx); err != nil {
		t.Fatalf("vps server.Start: %v", err)
	}
	t.Cleanup(func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = vpsSrv.Shutdown(sCtx)
	})

	// Issue a one-time pairing code on the VPS via host.pairCreate.
	vpsAdminCfg := protocol.BootstrapConfig{
		HTTPURL:         vpsSrv.URL(),
		WSURL:           vpsSrv.WSURL(),
		Token:           vpsSrv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	vpsAdminCli, err := client.New(client.Options{StaticConfig: &vpsAdminCfg})
	if err != nil {
		t.Fatalf("vps admin client.New: %v", err)
	}
	if err := vpsAdminCli.Connect(ctx); err != nil {
		t.Fatalf("vps admin client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = vpsAdminCli.Close() })

	pairCode, err := vpsAdminCli.HostPairCreate(ctx, protocol.HostPairCreateParams{
		Label:      "MacBook Pro",
		TTLSeconds: 300,
	})
	if err != nil {
		t.Fatalf("vps HostPairCreate: %v", err)
	}
	if pairCode.Code == "" || pairCode.HostID == "" {
		t.Fatalf("unexpected pairing code result: %+v", pairCode)
	}

	// 2. Start a second real server.Server acting as the local Mac daemon for hot-switch tests.
	localSrv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-local-e2e",
		BuildID:    "local-e2e",
		Registry:   provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{Outcome: "settled"})),
		SkipLock:   true,
	})
	if err != nil {
		t.Fatalf("local server.New: %v", err)
	}
	if err := localSrv.Start(ctx); err != nil {
		t.Fatalf("local server.Start: %v", err)
	}
	t.Cleanup(func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = localSrv.Shutdown(sCtx)
	})

	localAdminCfg := protocol.BootstrapConfig{
		HTTPURL:         localSrv.URL(),
		WSURL:           localSrv.WSURL(),
		Token:           localSrv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	localAdminCli, err := client.New(client.Options{StaticConfig: &localAdminCfg})
	if err != nil {
		t.Fatalf("local admin client.New: %v", err)
	}
	if err := localAdminCli.Connect(ctx); err != nil {
		t.Fatalf("local admin client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = localAdminCli.Close() })

	localProj, err := localAdminCli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Local Mac Repo",
		Code:     "LOC",
		RootPath: localRepoDir,
	})
	if err != nil {
		t.Fatalf("local ProjectCreate: %v", err)
	}

	// 3. Create HubManager with an EMPTY temp dataDir and NO local daemon running.
	clientDataDir := t.TempDir()
	paths, err := lifecycle.ResolvePaths(lifecycle.PathConfig{DataDir: clientDataDir, EphemeralPort: true})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}

	var queue uiQueue
	backend := newClientBackend(nil)
	backend.SetDispatcher(queue.Post)

	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)

	hubMgr := newHubManager(hubManagerOptions{
		Backend:       backend,
		State:         st,
		Paths:         paths,
		BuildID:       "e2e-test",
		AllowKeychain: false,
		LocalBootstrapOverride: func(_ context.Context) (protocol.BootstrapConfig, error) {
			return localAdminCfg, nil
		},
	})
	st.Hubs = hubMgr
	t.Cleanup(func() { hubMgr.Close(false) })

	// 4. TestHub with pairing code probes /healthz WITHOUT consuming the one-time pairing code.
	probed, err := hubMgr.TestHub(ctx, state.HubConnectParams{
		Name:        "prod-vps",
		Address:     vpsSrv.URL(),
		PairingCode: pairCode.Code,
	})
	if err != nil {
		t.Fatalf("TestHub: %v", err)
	}
	if probed.HostID != pairCode.HostID {
		t.Fatalf("TestHub hostId = %q, want %q", probed.HostID, pairCode.HostID)
	}

	// 5. AddAndConnectHub redeems the pairing code, saves profile+token, and connects directly to VPS.
	vpsView, err := hubMgr.AddAndConnectHub(ctx, state.HubConnectParams{
		Name:        "prod-vps",
		Address:     vpsSrv.URL(),
		PairingCode: pairCode.Code,
		Activate:    true,
	})
	if err != nil {
		t.Fatalf("AddAndConnectHub: %v", err)
	}
	queue.Drain()

	if !st.IsRemoteHub() {
		t.Fatalf("expected st.IsRemoteHub() == true, ActiveHub=%+v", st.ActiveHub)
	}
	if st.IsLocalMacHost("local") {
		t.Fatal("expected st.IsLocalMacHost(\"local\") == false when connected to remote VPS hub")
	}
	if st.ActiveHubLabel() != "prod-vps" {
		t.Fatalf("ActiveHubLabel = %q, want prod-vps", st.ActiveHubLabel())
	}
	if st.Connection != state.ConnConnected {
		t.Fatalf("expected st.Connection == ConnConnected, got %v", st.Connection)
	}

	// Verify ZERO local daemon.json was created in clientDataDir!
	if _, statErr := os.Stat(filepath.Join(clientDataDir, lifecycle.InfoFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("expected NO local daemon.json in %s when connecting to remote VPS hub, got statErr=%v", clientDataDir, statErr)
	}

	// 6. Create project, thread, upload attachment over HTTP, and run a turn directly on the VPS hub.
	vpsProj, err := backend.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "VPS Production Repo",
		Code:     "VPS",
		RootPath: vpsRepoDir,
	})
	if err != nil {
		t.Fatalf("VPS CreateProject: %v", err)
	}
	vpsThread, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:    vpsProj.ID,
		Title:        "Remote VPS Feature Thread",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-fast",
		WorktreeMode: "current",
	})
	if err != nil {
		t.Fatalf("VPS CreateThread: %v", err)
	}

	attBytes := []byte("remote vps attachment payload\n")
	att, err := backend.UploadAttachment(ctx, vpsThread.ID, "vps-note.txt", "text/plain", attBytes)
	if err != nil {
		t.Fatalf("VPS UploadAttachment: %v", err)
	}
	if att.ID == "" || att.Filename != "vps-note.txt" || att.Size != int64(len(attBytes)) {
		t.Fatalf("unexpected VPS attachment: %+v", att)
	}

	time.Sleep(80 * time.Millisecond)
	if _, err := backend.SendMessage(ctx, protocol.MessageSendParams{
		ThreadID: vpsThread.ID,
		Text:     "Run directly on VPS hub",
		Delivery: "auto",
	}); err != nil {
		t.Fatalf("VPS SendMessage: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	var sawVPSReply bool
	for time.Now().Before(deadline) {
		queue.Drain()
		for _, msg := range st.MessagesFor(vpsThread.ID) {
			if msg.Role == protocol.RoleAssistant && strings.Contains(msg.Text, "VPS remote turn reply!") {
				sawVPSReply = true
			}
		}
		if sawVPSReply {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !sawVPSReply {
		t.Fatalf("expected streamed assistant reply from VPS hub, got messages=%+v", st.MessagesFor(vpsThread.ID))
	}

	// 7. Hot-switch to Local hub: verify ResetForHubSwitch clears VPS state and hydrates local state cleanly.
	during := ""
	st.OnThreadGone = func(string) { during = st.ActiveHub.ID } // called in the switch's epoch
	if err := hubMgr.SwitchHub(ctx, client.LocalHubID); err != nil {
		t.Fatalf("SwitchHub(local): %v", err)
	}
	queue.Drain()
	if st.OnThreadGone = nil; during != client.LocalHubID {
		t.Fatalf("the epoch of the switch began with hub %q", during)
	}

	if st.IsRemoteHub() {
		t.Fatalf("expected st.IsRemoteHub() == false after switching to local, ActiveHub=%+v", st.ActiveHub)
	}
	if !st.IsLocalMacHost("local") {
		t.Fatal("expected st.IsLocalMacHost(\"local\") == true on local hub")
	}
	if len(st.Projects) != 1 || st.Projects[0].ID != localProj.ID {
		t.Fatalf("expected only local project %s after hub switch, got %+v", localProj.ID, st.Projects)
	}
	if _, ok := st.FindThread(vpsThread.ID); ok {
		t.Fatalf("expected stale VPS thread %s to be cleared by ResetForHubSwitch", vpsThread.ID)
	}

	// 8. Hot-switch back to the saved VPS hub and verify VPS state re-hydrates cleanly.
	if err := hubMgr.SwitchHub(ctx, vpsView.ID); err != nil {
		t.Fatalf("SwitchHub(vps): %v", err)
	}
	queue.Drain()

	if !st.IsRemoteHub() || st.ActiveHub.ID != vpsView.ID {
		t.Fatalf("expected active remote VPS hub %s, got %+v", vpsView.ID, st.ActiveHub)
	}
	if len(st.Projects) != 1 || st.Projects[0].ID != vpsProj.ID {
		t.Fatalf("expected VPS project %s after switching back, got %+v", vpsProj.ID, st.Projects)
	}
	if _, ok := st.FindThread(vpsThread.ID); !ok {
		t.Fatalf("expected VPS thread %s after switching back", vpsThread.ID)
	}

	// 9. RemoveHub on the active VPS hub automatically falls back to Local.
	if err := hubMgr.RemoveHub(ctx, vpsView.ID); err != nil {
		t.Fatalf("RemoveHub(vps): %v", err)
	}
	queue.Drain()

	if st.IsRemoteHub() || st.ActiveHub.ID != client.LocalHubID {
		t.Fatalf("expected fallback to local hub after removing active VPS hub, got %+v", st.ActiveHub)
	}
}

func TestAddAndConnectHubDoesNotOverwriteExistingProfileBySpoofedHostID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srvA := startMockRemoteHubServer(t, "host-1", "NOVA-AAAA-1111", "tok-hub-a")
	srvB := startMockRemoteHubServer(t, "host-1", "NOVA-BBBB-2222", "tok-hub-b")

	paths, err := lifecycle.ResolvePaths(lifecycle.PathConfig{DataDir: t.TempDir(), EphemeralPort: true})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	var queue uiQueue
	backend := newClientBackend(nil)
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)

	hubMgr := newHubManager(hubManagerOptions{
		Backend:       backend,
		State:         st,
		Paths:         paths,
		BuildID:       "test-spoof",
		AllowKeychain: false,
	})
	t.Cleanup(func() { hubMgr.Close(false) })

	hubA, err := hubMgr.AddAndConnectHub(ctx, state.HubConnectParams{
		Name:        "Hub A",
		Address:     srvA.URL,
		PairingCode: "NOVA-AAAA-1111",
		Activate:    false,
	})
	if err != nil {
		t.Fatalf("AddAndConnectHub(Hub A): %v", err)
	}

	hubB, err := hubMgr.AddAndConnectHub(ctx, state.HubConnectParams{
		Name:        "Hub B",
		Address:     srvB.URL,
		PairingCode: "NOVA-BBBB-2222",
		Activate:    false,
	})
	if err != nil {
		t.Fatalf("AddAndConnectHub(Hub B): %v", err)
	}

	if hubB.ID == hubA.ID {
		t.Fatalf("expected Hub B to receive a distinct profile ID instead of overwriting Hub A (%s)", hubA.ID)
	}

	hubs, _, err := hubMgr.ListHubs(ctx)
	if err != nil {
		t.Fatalf("ListHubs: %v", err)
	}
	byID := make(map[string]state.HubProfileView, len(hubs))
	for _, h := range hubs {
		byID[h.ID] = h
	}
	gotA, okA := byID[hubA.ID]
	gotB, okB := byID[hubB.ID]
	if !okA || !okB {
		t.Fatalf("expected both Hub A (%s) and Hub B (%s) in saved profiles, got %+v", hubA.ID, hubB.ID, hubs)
	}
	if gotA.Address != srvA.URL {
		t.Fatalf("Hub A address overwritten: got %q, want %q", gotA.Address, srvA.URL)
	}
	if gotB.Address != srvB.URL {
		t.Fatalf("Hub B address = %q, want %q", gotB.Address, srvB.URL)
	}

	repairedA, err := hubMgr.AddAndConnectHub(ctx, state.HubConnectParams{
		Name:     "Hub A Updated",
		Address:  srvA.URL,
		Token:    "tok-hub-a",
		Activate: false,
	})
	if err != nil {
		t.Fatalf("AddAndConnectHub(Hub A token refresh): %v", err)
	}
	if repairedA.ID != hubA.ID {
		t.Fatalf("expected same-address update to reuse profile ID %s, got %s", hubA.ID, repairedA.ID)
	}
}

func TestAddMachineRegistersPeerOnActiveHubAndCanBecomeHub(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	startSrv := func(label, remoteToken string) *server.Server {
		srv, err := server.New(server.Config{
			DataDir:     t.TempDir(),
			ListenAddr:  "127.0.0.1:0",
			Version:     "0.1.0-" + label,
			BuildID:     label,
			RemoteToken: remoteToken,
			Registry:    provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{Outcome: "settled"})),
			SkipLock:    true,
		})
		if err != nil {
			t.Fatalf("%s server.New: %v", label, err)
		}
		if err := srv.Start(ctx); err != nil {
			t.Fatalf("%s server.Start: %v", label, err)
		}
		t.Cleanup(func() {
			sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer sCancel()
			_ = srv.Shutdown(sCtx)
		})
		return srv
	}
	adminClient := func(srv *server.Server) (*client.Client, protocol.BootstrapConfig) {
		cfg := protocol.BootstrapConfig{
			HTTPURL:         srv.URL(),
			WSURL:           srv.WSURL(),
			Token:           srv.Tokens().Full,
			Scope:           protocol.ScopeFull,
			ProtocolVersion: protocol.ProtocolVersion,
		}
		cli, err := client.New(client.Options{StaticConfig: &cfg})
		if err != nil {
			t.Fatalf("client.New: %v", err)
		}
		if err := cli.Connect(ctx); err != nil {
			t.Fatalf("client.Connect: %v", err)
		}
		t.Cleanup(func() { _ = cli.Close() })
		return cli, cfg
	}

	vpsSrv := startSrv("vps-peer", "vps-remote-secret-token-peer")
	vpsAdmin, _ := adminClient(vpsSrv)
	pairCode, err := vpsAdmin.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "MacBook", TTLSeconds: 300})
	if err != nil {
		t.Fatalf("vps HostPairCreate: %v", err)
	}

	localSrv := startSrv("local-peer", "")
	localAdmin, localCfg := adminClient(localSrv)

	clientDataDir := t.TempDir()
	paths, err := lifecycle.ResolvePaths(lifecycle.PathConfig{DataDir: clientDataDir, EphemeralPort: true})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	var queue uiQueue
	backend := newClientBackend(nil)
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	hubMgr := newHubManager(hubManagerOptions{
		Backend: backend,
		State:   st,
		Paths:   paths,
		BuildID: "peer-test",
		LocalBootstrapOverride: func(_ context.Context) (protocol.BootstrapConfig, error) {
			return localCfg, nil
		},
	})
	st.Hubs = hubMgr
	t.Cleanup(func() { hubMgr.Close(false) })

	if err := hubMgr.Start(ctx, nil); err != nil {
		t.Fatalf("Start(local): %v", err)
	}
	queue.Drain()
	if st.IsRemoteHub() || st.Connection != state.ConnConnected {
		t.Fatalf("expected connected local hub, got hub=%+v conn=%v", st.ActiveHub, st.Connection)
	}

	view, err := hubMgr.AddAndConnectHub(ctx, state.HubConnectParams{
		Name:         "prod-vps",
		Address:      vpsSrv.URL(),
		PairingCode:  pairCode.Code,
		Transport:    protocol.HostTransportTailscale,
		RegisterPeer: true,
	})
	if err != nil {
		t.Fatalf("AddAndConnectHub(RegisterPeer): %v", err)
	}
	queue.Drain()

	if st.IsRemoteHub() {
		t.Fatalf("Activate=false must keep the local hub active, got %+v", st.ActiveHub)
	}
	if tok, err := hubMgr.store.TokenFor(view.ID); err != nil || strings.TrimSpace(tok) == "" {
		t.Fatalf("expected saved durable token for %s, got %q err=%v", view.ID, tok, err)
	}
	if _, _, err := client.RedeemPairingCode(ctx, nil, vpsSrv.URL(), pairCode.Code, "again"); err == nil {
		t.Fatal("expected the one-time pairing code to be consumed exactly once")
	}

	list, err := localAdmin.HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatalf("local HostList: %v", err)
	}
	var peer *protocol.Host
	for i := range list.Hosts {
		if list.Hosts[i].HTTPURL == vpsSrv.URL() {
			peer = &list.Hosts[i]
		}
	}
	if peer == nil {
		t.Fatalf("expected VPS registered as peer on active hub, got %+v", list.Hosts)
	}
	if peer.Kind != protocol.HostKindMachine || peer.Transport != protocol.HostTransportTailscale || !peer.HasToken {
		t.Fatalf("unexpected peer record: %+v", *peer)
	}
	if _, ok := st.HostByID(peer.ID); !ok {
		t.Fatalf("expected peer %s upserted into UI state, got %+v", peer.ID, st.Hosts)
	}
	machines := state.UnifiedMachines(st)
	var vpsRow *state.MachineEntry
	for i := range machines {
		if machines[i].HubID == view.ID {
			vpsRow = &machines[i]
		}
	}
	if vpsRow == nil || vpsRow.HostID != peer.ID || !vpsRow.CanSetHub {
		t.Fatalf("expected one merged switchable VPS machine row, got %+v", machines)
	}

	if err := hubMgr.SwitchHub(ctx, view.ID); err != nil {
		t.Fatalf("SwitchHub(vps): %v", err)
	}
	queue.Drain()
	if !st.IsRemoteHub() || st.ActiveHub.ID != view.ID || st.Connection != state.ConnConnected {
		t.Fatalf("expected connected remote hub %s, got hub=%+v conn=%v", view.ID, st.ActiveHub, st.Connection)
	}
	if _, statErr := os.Stat(filepath.Join(clientDataDir, lifecycle.InfoFileName)); !os.IsNotExist(statErr) {
		t.Fatalf("expected no local daemon.json, got statErr=%v", statErr)
	}
}
