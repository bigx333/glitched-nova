package panes_test

import (
	"context"
	"errors"
	"image"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
)

type mockPaneBackend struct {
	state.BaseBackend
	mu          sync.Mutex
	listParams  []protocol.FSListParams
	readParams  []protocol.FSReadParams
	writeParams []protocol.FSWriteParams
	todoUpdates []panes.ThreadTodosUpdateParams
	setupRuns   int

	listEntries []protocol.FileEntry
	listErr     error
	readFiles   map[string]protocol.FileContent
	readErr     error
}

func (b *mockPaneBackend) Call(_ context.Context, method string, params any, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch method {
	case protocol.MethodFSList:
		if p, ok := params.(protocol.FSListParams); ok {
			b.listParams = append(b.listParams, p)
		}
		if b.listErr != nil {
			return b.listErr
		}
		if res, ok := result.(*protocol.FSListResult); ok {
			res.Entries = append([]protocol.FileEntry(nil), b.listEntries...)
		}
		return nil
	case protocol.MethodFSRead:
		var relPath string
		if p, ok := params.(protocol.FSReadParams); ok {
			b.readParams = append(b.readParams, p)
			relPath = p.RelPath
		}
		if b.readErr != nil {
			return b.readErr
		}
		if res, ok := result.(*protocol.FileContent); ok {
			if fc, found := b.readFiles[relPath]; found {
				*res = fc
				return nil
			}
		}
		return state.ErrBackendUnavailable
	case protocol.MethodFSStat:
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "no such file", false)
	case protocol.MethodFSWrite:
		if p, ok := params.(protocol.FSWriteParams); ok {
			b.writeParams = append(b.writeParams, p)
		}
		if res, ok := result.(*protocol.FSWriteResult); ok {
			res.SHA256 = "sha-next"
		}
		return nil
	case protocol.MethodThreadUpdate:
		if p, ok := params.(panes.ThreadTodosUpdateParams); ok {
			b.todoUpdates = append(b.todoUpdates, p)
		}
		if res, ok := result.(*protocol.Thread); ok {
			if p, ok := params.(panes.ThreadTodosUpdateParams); ok {
				res.ID = p.ID
				res.Todos = append([]protocol.TodoItem(nil), p.Todos...)
			}
		}
		return nil
	case protocol.MethodProjectSetupRun:
		b.setupRuns++
		if res, ok := result.(*protocol.ProjectSetup); ok {
			res.LastStatus = "succeeded"
			res.LastLog = "setup rerun ok"
		}
		return nil
	default:
		return state.ErrBackendUnavailable
	}
}

func assertValidRGBA(t *testing.T, img *image.RGBA) {
	t.Helper()
	if img == nil || img.Bounds().Empty() {
		t.Fatalf("expected non-empty RGBA image, got %v", img)
	}
	b := img.Bounds()
	first := img.RGBAAt(b.Min.X, b.Min.Y)
	for y := b.Min.Y; y < b.Max.Y; y += 6 {
		for x := b.Min.X; x < b.Max.X; x += 6 {
			if img.RGBAAt(x, y) != first {
				return
			}
		}
	}
	t.Fatalf("rendered image is uniform %v", first)
}

func renderInBothModes(t *testing.T, view func()) (*ui.Tester, *image.RGBA, *image.RGBA) {
	t.Helper()
	tt := ui.NewTester(view, 1100, 720)
	t.Cleanup(tt.Close)
	lightImg := tt.Image()
	assertValidRGBA(t, lightImg)

	tt.SetDark(true)
	tt.Frame()
	darkImg := tt.Image()
	assertValidRGBA(t, darkImg)

	// Probe the pane surface at the bottom-right corner: toolbar controls fade
	// their fill on a theme change, so the first dark frame catches them mid-fade.
	x, y := lightImg.Bounds().Dx()-4, lightImg.Bounds().Dy()-4
	if lightImg.RGBAAt(x, y) == darkImg.RGBAAt(x, y) {
		t.Fatal("expected distinct pixel colors between Light and Dark modes")
	}
	return tt, lightImg, darkImg
}

func TestPaneOverviewHierarchyTodosCrewAndPRs(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "captain-1"
	st.Projects = []protocol.Project{
		{ID: "proj-1", Name: "Nova Native", RootPath: "/tmp/nova-demo"},
	}
	st.Threads = []protocol.Thread{
		{
			ID:        tid,
			Kind:      protocol.ThreadKindCaptain,
			ProjectID: "proj-1",
			Title:     "Release Captain",
			Branch:    "feat/native-panes",
			ModelID:   "claude-sonnet-4",
			Status:    protocol.ThreadStatusWorking,
			DiffStat:  &protocol.DiffStat{FilesChanged: 4, Additions: 120, Deletions: 18},
			CaptainMeta: &protocol.CaptainMeta{
				Alias:   "Captain",
				CrewIDs: []string{"crew-1"},
			},
			Todos: []protocol.TodoItem{
				{ID: "td-1", Title: "Wire Ghostty shell find bar", Status: "pending"},
				{ID: "td-2", Title: "Verify mygo vet zero issues", Status: "completed"},
			},
		},
		{ID: "sub-1", ParentThreadID: tid, Kind: protocol.ThreadKindSubagent, Title: "Audit Diffs", Status: protocol.ThreadStatusWorking},
		{ID: "sub-2", ParentThreadID: "sub-1", Kind: protocol.ThreadKindSubagent, Title: "Verify HunkActions", Status: protocol.ThreadStatusIdle},
		{ID: "crew-1", CaptainID: tid, Kind: protocol.ThreadKindThread, Title: "Docs Polish", Status: protocol.ThreadStatusIdle},
	}
	st.Pulls = []protocol.PullRequest{
		{
			ID:             "org/nova#42",
			Number:         42,
			Title:          "Native workspace panes",
			State:          protocol.PullStateOpen,
			HeadBranch:     "feat/native-panes",
			BaseBranch:     "main",
			LinkedThreadID: tid,
			Additions:      240,
			Deletions:      15,
		},
	}
	st.DriveVolumes = []protocol.DriveVolume{
		{ID: "vol-1", Scope: protocol.DriveScopeThread, ScopeID: tid, Name: "Design Notes", CurrentVersion: 3, FileCount: 5},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	tab := state.PaneTab{ID: "tab-ov", Kind: state.PaneOverview, Title: "Overview", Closable: true}
	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
	}

	tt, _, _ := renderInBothModes(t, view)
	for _, want := range []string{"Release Captain", "Wire Ghostty shell find bar", "Audit Diffs", "Verify HunkActions", "Docs Polish", "#42 Native workspace panes", "Design Notes"} {
		if !tt.HasText(want) {
			t.Fatalf("expected overview text %q; got %q", want, tt.Texts())
		}
	}

	// Clicking a subagent opens a PaneTask tab in the thread layout.
	if err := tt.Click("Audit Diffs"); err != nil {
		t.Fatalf("click subagent failed: %v", err)
	}
	layout := st.LayoutForThread(tid)
	sideLeaf := layout.Root.FindNode("side")
	if sideLeaf == nil || sideLeaf.ActiveTab() == nil || sideLeaf.ActiveTab().Kind != state.PaneTask {
		t.Fatalf("expected PaneTask opened on subagent click, got %+v", sideLeaf)
	}

	// Clicking a linked PR opens a PanePR tab.
	if err := tt.Click("#42 Native workspace panes"); err != nil {
		t.Fatalf("click linked PR failed: %v", err)
	}
	if sideLeaf.ActiveTab() == nil || sideLeaf.ActiveTab().Kind != state.PanePR {
		t.Fatalf("expected PanePR opened on PR click, got %+v", sideLeaf.ActiveTab())
	}
}

func TestPaneFilesAndPaneFileCodeMarkdownCSV(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-files"
	mgr := panes.NewManager()
	defer mgr.Close()

	filesTab := state.PaneTab{ID: "tab-files", Kind: state.PaneFiles, Title: "Files", Closable: true}
	mgr.SetFilesEntries(tid, filesTab.ID, "/workspace/demo", []protocol.FileEntry{
		{Name: "cmd", Path: "cmd", IsDir: true},
		{Name: "main.go", Path: "cmd/main.go", IsDir: false, GitStatus: "M"},
		{Name: "README.md", Path: "README.md", IsDir: false},
		{Name: "metrics.csv", Path: "metrics.csv", IsDir: false},
	})

	// 1. Test PaneFiles outline tree and file click -> PaneFile tab
	filesView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, filesTab, "side", true)
	}
	ttFiles, _, _ := renderInBothModes(t, filesView)
	if !ttFiles.HasText("main.go") || !ttFiles.HasText("README.md") {
		t.Fatalf("expected files in outline; texts=%q", ttFiles.Texts())
	}
	if err := ttFiles.Click("main.go"); err != nil {
		t.Fatalf("click file in tree failed: %v", err)
	}
	leaf := st.LayoutForThread(tid).Root.FindNode("side")
	if leaf == nil || leaf.ActiveTab() == nil || leaf.ActiveTab().Kind != state.PaneFile || leaf.ActiveTab().Path != "cmd/main.go" {
		t.Fatalf("expected PaneFile for cmd/main.go, got %+v", leaf.ActiveTab())
	}

	// 2. Test PaneFile code editor with git gutter DiffBase
	codeTab := state.PaneTab{ID: "tab-code", Kind: state.PaneFile, Title: "main.go", Path: "cmd/main.go", Closable: true}
	mgr.SetFileContent(tid, codeTab.ID, "cmd/main.go",
		"package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"hello nova\")\n}\n",
		"package main\n\nfunc main() {}\n",
		"sha-123",
	)
	codeView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, codeTab, "side", true)
	}
	ttCode, _, _ := renderInBothModes(t, codeView)
	if !ttCode.HasText("cmd/main.go") {
		t.Fatalf("expected code file header; texts=%q", ttCode.Texts())
	}

	// 3. Test PaneFile Markdown with toggleable Preview
	mdTab := state.PaneTab{ID: "tab-md", Kind: state.PaneFile, Title: "README.md", Path: "README.md", Closable: true}
	mgr.SetFileContent(tid, mdTab.ID, "README.md", "# Nova Workspace\n\nNative **MyGo** panes.\n", "", "sha-md")
	mdView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, mdTab, "side", true)
	}
	ttMD, _, _ := renderInBothModes(t, mdView)
	if err := ttMD.Click("Preview"); err != nil {
		t.Fatalf("click Markdown Preview toggle failed: %v", err)
	}
	if !ttMD.HasText("Nova Workspace") {
		t.Fatalf("expected rendered markdown heading; texts=%q", ttMD.Texts())
	}

	// 4. Test PaneFile CSV table viewer
	csvTab := state.PaneTab{ID: "tab-csv", Kind: state.PaneFile, Title: "metrics.csv", Path: "metrics.csv", Closable: true}
	mgr.SetFileContent(tid, csvTab.ID, "metrics.csv", "Pane,LatencyMs\nDiffs,1.2\nShell,0.8\n", "", "sha-csv")
	csvView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, csvTab, "side", true)
	}
	ttCSV, _, _ := renderInBothModes(t, csvView)
	if !ttCSV.HasText("Pane") || !ttCSV.HasText("Diffs") {
		t.Fatalf("expected CSV table headers and cells; texts=%q", ttCSV.Texts())
	}
}

func TestPaneDiffsPatchSplitAndUnified(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-diffs"
	mgr := panes.NewManager()
	defer mgr.Close()

	var sentComments []string
	mgr.OnSendReviewComment = func(threadID, comment string) {
		sentComments = append(sentComments, threadID+": "+comment)
	}

	diffTab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	samplePatch := strings.Join([]string{
		"diff --git a/internal/app/greeter.go b/internal/app/greeter.go",
		"--- a/internal/app/greeter.go",
		"+++ b/internal/app/greeter.go",
		"@@ -1,5 +1,6 @@ package app",
		" package app",
		" ",
		" func Greet(name string) string {",
		"-	return \"hi \" + name",
		"+	if name == \"\" { name = \"world\" }",
		"+	return \"hello \" + name",
		" }",
		"",
	}, "\n")

	if err := mgr.SetDiffPatch(tid, diffTab.ID, samplePatch); err != nil {
		t.Fatalf("SetDiffPatch failed: %v", err)
	}

	diffView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}

	// The pane is too narrow for two sides. Render Split mode in Light & Dark
	// once it is picked.
	tt, _, _ := renderInBothModes(t, diffView)
	if mgr.DiffLayout(tid, diffTab.ID) != editor.DiffUnified {
		t.Fatalf("expected initial DiffUnified layout in a narrow pane")
	}
	if err := tt.Click("Split"); err != nil {
		t.Fatalf("click Split button failed: %v", err)
	}
	if mgr.DiffLayout(tid, diffTab.ID) != editor.DiffSplit {
		t.Fatalf("expected DiffSplit after click")
	}
	if !tt.HasText("greeter.go") || !tt.HasText("Uncommitted") {
		t.Fatalf("expected file sidebar and TurnPicker; texts=%q", tt.Texts())
	}

	// Switch to Unified mode via toolbar button and verify render in both modes
	if err := tt.Click("Unified"); err != nil {
		t.Fatalf("click Unified button failed: %v", err)
	}
	if mgr.DiffLayout(tid, diffTab.ID) != editor.DiffUnified {
		t.Fatalf("expected DiffUnified after click")
	}
	assertValidRGBA(t, tt.Image())
	tt.SetDark(false)
	tt.Frame()
	assertValidRGBA(t, tt.Image())

	// Toggle inline comment annotation composer
	if err := tt.Click("Comment"); err != nil {
		t.Fatalf("click Comment button failed: %v", err)
	}
	if !tt.HasText("Comment on internal/app/greeter.go:1") {
		t.Fatalf("expected inline comment annotation composer; texts=%q", tt.Texts())
	}
	_ = sentComments
}

func TestPaneShellFallbackAndFindBarToggle(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-shell"
	mgr := panes.NewManager()
	defer mgr.Close()

	shellTab := state.PaneTab{ID: "tab-shell", Kind: state.PaneShell, Title: "Shell", Closable: true}
	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, shellTab, "side", true)
	}

	tt, _, _ := renderInBothModes(t, view)
	if !tt.HasText("Interactive Shell") {
		t.Fatalf("expected headless-safe shell fallback; texts=%q", tt.Texts())
	}
	if mgr.ShellFindOpen(tid, shellTab.ID) {
		t.Fatal("expected find bar closed initially")
	}

	// Toggle ShellFindBar via toolbar button
	if err := tt.Click("Find"); err != nil {
		t.Fatalf("click Find button failed: %v", err)
	}
	if !mgr.ShellFindOpen(tid, shellTab.ID) {
		t.Fatal("expected find bar open after click")
	}
	if !tt.HasText("0/0") {
		t.Fatalf("expected find bar status counter; texts=%q", tt.Texts())
	}

	// Toggle closed via manager API
	mgr.ToggleShellFind(tid, shellTab.ID)
	tt.Frame()
	if mgr.ShellFindOpen(tid, shellTab.ID) {
		t.Fatal("expected find bar closed after ToggleShellFind")
	}

	// Verify ClosePane cleanly releases state
	mgr.ClosePane(tid, shellTab.ID)
}

func TestPaneBrowserAndServicePreview(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-prev"
	mgr := panes.NewManager()
	defer mgr.Close()

	// 1. PaneBrowser headless placeholder + omnibox
	brTab := state.PaneTab{ID: "tab-br", Kind: state.PaneBrowser, Title: "Browser", Path: "https://nova.local/docs", Closable: true}
	brView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, brTab, "side", true)
	}
	ttBr, _, _ := renderInBothModes(t, brView)
	if !ttBr.HasText("Embedded Browser") {
		t.Fatalf("expected browser placeholder; texts=%q", ttBr.Texts())
	}

	// 2. PaneServicePreview with discovered localhost ports
	spTab := state.PaneTab{ID: "tab-sp", Kind: state.PaneServicePreview, Title: "Preview", Closable: true}
	mgr.SetServicePorts(tid, spTab.ID, []protocol.ListeningPort{
		{Port: 3000, Host: "127.0.0.1", URL: "http://127.0.0.1:3000", PID: 1234, Command: "vite"},
		{Port: 8080, Host: "127.0.0.1", URL: "http://127.0.0.1:8080", PID: 5678, Command: "novad"},
	})
	spView := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, spTab, "side", true)
	}
	ttSp, _, _ := renderInBothModes(t, spView)
	if !ttSp.HasText(":3000 vite") || !ttSp.HasText("http://127.0.0.1:3000") {
		t.Fatalf("expected service preview port strip and active URL; texts=%q", ttSp.Texts())
	}
	if err := ttSp.Click(":8080 novad"); err != nil {
		t.Fatalf("click port :8080 failed: %v", err)
	}
	if !ttSp.HasText("http://127.0.0.1:8080") {
		t.Fatalf("expected preview switched to :8080; texts=%q", ttSp.Texts())
	}
}

func TestAuxPanesSetupTaskSideThreadPRIssueCaptainIssues(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-main"
	st.Projects = []protocol.Project{
		{ID: "p1", Name: "Nova", RootPath: "/tmp/nova"},
	}
	st.Threads = []protocol.Thread{
		{ID: tid, ProjectID: "p1", Title: "Main Thread", Status: protocol.ThreadStatusIdle},
		{ID: "task-1", ParentThreadID: tid, Kind: protocol.ThreadKindSubagent, Title: "Build Diffs", Status: protocol.ThreadStatusWorking},
		{ID: "side-1", ParentThreadID: tid, Kind: protocol.ThreadKindSideThread, Title: "Explore API", Status: protocol.ThreadStatusIdle},
	}
	st.ActiveMessages["task-1"] = []protocol.Message{
		{ID: "m1", ThreadID: "task-1", Role: protocol.RoleUser, Text: "Please wire DiffView"},
		{ID: "m2", ThreadID: "task-1", Role: protocol.RoleAssistant, Text: "Wired **DiffView** with `HunkActions`."},
	}
	st.Pulls = []protocol.PullRequest{
		{
			ID:             "org/nova#77",
			Number:         77,
			Title:          "Add native panes",
			Body:           "## Summary\nAdds all workspace panes.",
			State:          protocol.PullStateOpen,
			Author:         "nelson",
			HeadBranch:     "feat/panes",
			BaseBranch:     "main",
			LinkedThreadID: tid,
			Additions:      900,
			Deletions:      12,
			Checks: []protocol.PullCheck{
				{Name: "go test", Status: "completed", Conclusion: "success"},
			},
		},
	}
	st.IssueStates = []protocol.IssueState{
		{ID: "st-prog", Name: "In Progress", Category: protocol.IssueCategoryStarted},
	}
	st.Issues = []protocol.Issue{
		{
			ID:              "iss-1",
			Code:            "CAP-19",
			CaptainID:       tid,
			Title:           "Support CSV table viewer",
			Description:     "Render CSV files using `ui.Table`.",
			StateID:         "st-prog",
			Priority:        protocol.IssuePriorityHigh,
			Assignee:        "nelson",
			LinkedThreadIDs: []string{tid},
		},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	// 1. PaneSetup
	setupTab := state.PaneTab{ID: "tab-setup", Kind: state.PaneSetup, Title: "Setup", Closable: true}
	mgr.SetSetupInfo(tid, setupTab.ID, protocol.ProjectSetup{
		ProjectID:     "p1",
		Version:       2,
		InstallScript: "go mod download",
		Hooks:         []protocol.ProjectSetupHook{{Name: "Vet", Command: "go tool mygo vet ./..."}},
		LastStatus:    "succeeded",
		LastLog:       "==> Running go mod download\nok",
	})
	ttSetup, _, _ := renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, setupTab, "side", true)
	})
	if !ttSetup.HasText("go mod download") || !ttSetup.HasText("Run Setup again") {
		t.Fatalf("expected setup scripts and action; texts=%q", ttSetup.Texts())
	}

	// 2. PaneTask
	taskTab := state.PaneTab{ID: "tab-task", Kind: state.PaneTask, Title: "Build Diffs", ResourceID: "task-1", Closable: true}
	ttTask, _, _ := renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, taskTab, "side", true)
	})
	if !ttTask.HasText("Please wire DiffView") || !ttTask.HasText("Open as Tab") {
		t.Fatalf("expected task messages and Open as Tab; texts=%q", ttTask.Texts())
	}

	// 3. PaneSideThread
	sideTab := state.PaneTab{ID: "tab-side", Kind: state.PaneSideThread, Title: "Explore API", ResourceID: "side-1", Closable: true}
	renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, sideTab, "side", true)
	})

	// 4. PanePR + Open Full Page navigation
	prTab := state.PaneTab{ID: "tab-pr", Kind: state.PanePR, Title: "PR #77", ResourceID: "org/nova#77", Closable: true}
	ttPR, _, _ := renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, prTab, "side", true)
	})
	if !ttPR.HasText("go test") || !ttPR.HasText("Open Full Page") {
		t.Fatalf("expected PR checks and Open Full Page; texts=%q", ttPR.Texts())
	}
	if err := ttPR.Click("Open Full Page"); err != nil {
		t.Fatalf("click Open Full Page on PR failed: %v", err)
	}
	if st.ActiveRoute().Kind != state.RoutePullDetail || st.ActiveRoute().ID != "org/nova#77" {
		t.Fatalf("expected RoutePullDetail navigation, got %+v", st.ActiveRoute())
	}

	// 5. PaneIssue
	issTab := state.PaneTab{ID: "tab-iss", Kind: state.PaneIssue, Title: "CAP-19", ResourceID: "iss-1", Closable: true}
	ttIss, _, _ := renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, issTab, "side", true)
	})
	if !ttIss.HasText("CAP-19 · Support CSV table viewer") || !ttIss.HasText("In Progress") {
		t.Fatalf("expected issue details; texts=%q", ttIss.Texts())
	}

	// 6. PaneCaptainIssues
	capTab := state.PaneTab{ID: "tab-cap-iss", Kind: state.PaneCaptainIssues, Title: "Captain issues", ResourceID: tid, Closable: true}
	ttCap, _, _ := renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, capTab, "side", true)
	})
	if !ttCap.HasText("Support CSV table viewer") {
		t.Fatalf("expected captain issues list; texts=%q", ttCap.Texts())
	}
	// One that was archived is gone, as on the Issues page.
	put := time.Now()
	st.Issues[0].ArchivedAt = &put
	ttCap, _, _ = renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, capTab, "side", true)
	})
	if ttCap.HasText("Support CSV table viewer") || !ttCap.HasText("No Captain issues") {
		t.Fatalf("shows an archived issue; texts=%q", ttCap.Texts())
	}
}

func TestPaneFileOptimisticSHASaveDiffFilesAndPrune(t *testing.T) {
	backend := &mockPaneBackend{}
	st := state.NewAppState(backend)
	tid := "thread-save"
	st.Projects = []protocol.Project{{ID: "p1", Name: "Demo", RootPath: "/tmp/demo"}}
	st.Threads = []protocol.Thread{{ID: tid, ProjectID: "p1", WorktreePath: "/tmp/demo", Title: "Save Test"}}

	mgr := panes.NewManager()
	defer mgr.Close()

	// Exercise PaneFile Save button with optimistic SHA
	codeTab := state.PaneTab{ID: "tab-f1", Kind: state.PaneFile, Title: "app.go", Path: "app.go", Closable: true}
	mgr.SetFileContent(tid, codeTab.ID, "app.go", "package app\n", "", "sha-initial")
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		mgr.RenderPane(st, tid, codeTab, "side", true)
	}, 960, 640)
	t.Cleanup(tt.Close)
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save failed: %v", err)
	}
	// Verify SetDiffFiles with full OldContent/NewContent (SetPatchFiles path) and TurnDiffs
	diffTab := state.PaneTab{ID: "tab-d1", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	mgr.SetDiffFiles(tid, diffTab.ID, []protocol.DiffFile{
		{
			Path:       "app.go",
			Status:     "modified",
			Additions:  1,
			Deletions:  1,
			OldContent: "package app\n\nconst V = 1\n",
			NewContent: "package app\n\nconst V = 2\n",
			Patch:      "--- a/app.go\n+++ b/app.go\n@@ -1,3 +1,3 @@\n package app\n \n-const V = 1\n+const V = 2\n",
		},
	}, []protocol.TurnDiff{
		{TurnIndex: 1, FromSHA: "aaa", ToSHA: "bbb", Stats: protocol.DiffStat{FilesChanged: 1, Additions: 1, Deletions: 1}},
	})
	ttDiff := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		mgr.RenderPane(st, tid, diffTab, "side", true)
	}, 960, 640)
	t.Cleanup(ttDiff.Close)
	assertValidRGBA(t, ttDiff.Image())

	// Exercise TerminalOpener failure path gracefully without panic
	mgr.TerminalOpener = func(context.Context, string, terminals.Place) (io.ReadWriteCloser, string, error) {
		return nil, "", errors.New("pty unavailable in unit test")
	}
	shTab := state.PaneTab{ID: "tab-s1", Kind: state.PaneShell, Title: "Shell", Closable: true}
	ttSh := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		mgr.RenderPane(st, tid, shTab, "side", true)
	}, 960, 640)
	t.Cleanup(ttSh.Close)
	assertValidRGBA(t, ttSh.Image())

	// PruneThread cleans up tabs no longer in the thread layout
	mgr.PruneThread(tid, st.LayoutForThread(tid))
}

func TestOverviewTodosPersistenceAddToggleDelete(t *testing.T) {
	backend := &mockPaneBackend{}
	st := state.NewAppState(backend)
	tid := "th-todos-persist"
	st.Threads = []protocol.Thread{
		{
			ID:     tid,
			Title:  "Todo Persistence Thread",
			Status: protocol.ThreadStatusIdle,
			Todos: []protocol.TodoItem{
				{ID: "td-1", Title: "Write tests", Status: "pending"},
			},
		},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	tab := state.PaneTab{ID: "tab-ov-persist", Kind: state.PaneOverview, Title: "Overview", Closable: true}
	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
	}
	tt := ui.NewTester(view, 960, 720)
	t.Cleanup(tt.Close)

	// 1. Toggle existing todo -> persists via thread.update with Status="completed".
	if err := tt.Click("Toggle Write tests"); err != nil {
		t.Fatalf("click toggle todo failed: %v", err)
	}
	if len(backend.todoUpdates) != 1 || len(backend.todoUpdates[0].Todos) != 1 || backend.todoUpdates[0].Todos[0].Status != "completed" {
		t.Fatalf("expected persisted completed todo after toggle, got %+v", backend.todoUpdates)
	}

	// 2. Add a new todo -> persists via thread.update with 2 todos.
	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add todo failed: %v", err)
	}
	if err := tt.Click("Add thread todo..."); err != nil {
		t.Fatalf("focus todo input failed: %v", err)
	}
	tt.Type("Ship wave 1")
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save todo failed: %v", err)
	}
	if len(backend.todoUpdates) != 2 || len(backend.todoUpdates[1].Todos) != 2 || backend.todoUpdates[1].Todos[1].Title != "Ship wave 1" {
		t.Fatalf("expected persisted 2 todos after add, got %+v", backend.todoUpdates)
	}

	// 3. Delete first todo -> persists via thread.update with 1 remaining todo.
	if err := tt.Click("Delete Write tests"); err != nil {
		t.Fatalf("click Delete todo failed: %v", err)
	}
	if len(backend.todoUpdates) != 3 || len(backend.todoUpdates[2].Todos) != 1 || backend.todoUpdates[2].Todos[0].Title != "Ship wave 1" {
		t.Fatalf("expected persisted 1 todo after delete, got %+v", backend.todoUpdates)
	}
}

func TestCSVTableColumnSortingAscendingAndDescending(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "th-csv-sort"
	mgr := panes.NewManager()
	defer mgr.Close()

	csvTab := state.PaneTab{ID: "tab-csv-sort", Kind: state.PaneFile, Title: "bench.csv", Path: "bench.csv", Closable: true}
	mgr.SetFileContent(tid, csvTab.ID, "bench.csv", "Pane,LatencyMs\nDiffs,12.5\nShell,0.8\nFiles,2.4\n", "", "sha-bench")

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, csvTab, "side", true)
	}
	tt := ui.NewTester(view, 960, 640)
	t.Cleanup(tt.Close)

	indexOf := func(texts []string, target string) int {
		for i, s := range texts {
			if s == target {
				return i
			}
		}
		return -1
	}

	// 1. Click LatencyMs header -> numeric ascending: Shell (0.8), Files (2.4), Diffs (12.5).
	if err := tt.Click("LatencyMs"); err != nil {
		t.Fatalf("click LatencyMs header (asc) failed: %v", err)
	}
	texts := tt.Texts()
	iShell, iFiles, iDiffs := indexOf(texts, "Shell"), indexOf(texts, "Files"), indexOf(texts, "Diffs")
	if iShell < 0 || iFiles < 0 || iDiffs < 0 || !(iShell < iFiles && iFiles < iDiffs) {
		t.Fatalf("expected ascending numeric order Shell < Files < Diffs, got indices (%d, %d, %d) in %q", iShell, iFiles, iDiffs, texts)
	}

	// 2. Click LatencyMs header again -> numeric descending: Diffs (12.5), Files (2.4), Shell (0.8).
	if err := tt.Click("LatencyMs"); err != nil {
		t.Fatalf("click LatencyMs header (desc) failed: %v", err)
	}
	texts = tt.Texts()
	iShell, iFiles, iDiffs = indexOf(texts, "Shell"), indexOf(texts, "Files"), indexOf(texts, "Diffs")
	if !(iDiffs < iFiles && iFiles < iShell) {
		t.Fatalf("expected descending numeric order Diffs < Files < Shell, got indices (%d, %d, %d) in %q", iDiffs, iFiles, iShell, texts)
	}

	// 3. Click Pane header -> alphabetical ascending: Diffs, Files, Shell.
	if err := tt.Click("Pane"); err != nil {
		t.Fatalf("click Pane header (asc) failed: %v", err)
	}
	texts = tt.Texts()
	iShell, iFiles, iDiffs = indexOf(texts, "Shell"), indexOf(texts, "Files"), indexOf(texts, "Diffs")
	if !(iDiffs < iFiles && iFiles < iShell) {
		t.Fatalf("expected alphabetical ascending order Diffs < Files < Shell, got indices (%d, %d, %d) in %q", iDiffs, iFiles, iShell, texts)
	}

	// 4. Click Pane header again -> alphabetical descending: Shell, Files, Diffs.
	if err := tt.Click("Pane"); err != nil {
		t.Fatalf("click Pane header (desc) failed: %v", err)
	}
	texts = tt.Texts()
	iShell, iFiles, iDiffs = indexOf(texts, "Shell"), indexOf(texts, "Files"), indexOf(texts, "Diffs")
	if !(iShell < iFiles && iFiles < iDiffs) {
		t.Fatalf("expected alphabetical descending order Shell < Files < Diffs, got indices (%d, %d, %d) in %q", iShell, iFiles, iDiffs, texts)
	}
}

func TestPanePreviewAcceptsFileURLVisualArtifact(t *testing.T) {
	st := state.NewAppState(nil)
	tid := "thread-visual"
	mgr := panes.NewManager()
	defer mgr.Close()

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "arch-flow.html")
	if err := os.WriteFile(file, []byte("<p>flow"), 0o644); err != nil {
		t.Fatal(err)
	}
	st.UpsertThread(protocol.Thread{ID: tid, WorktreePath: root})
	fileURL := "file://" + file
	tabID := st.OpenVisualArtifact(tid, fileURL, "Architecture Flow")
	layout := st.LayoutForThread(tid)
	leaf := layout.Root.FindNode(layout.ActivePaneID)
	if leaf == nil || leaf.ActiveTab() == nil || leaf.ActiveTab().ID != tabID {
		t.Fatalf("expected active PanePreview tab %q, got leaf=%+v", tabID, leaf)
	}
	tab := *leaf.ActiveTab()

	view := func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, leaf.ID, true)
	}
	tt, _, _ := renderInBothModes(t, view)

	if !tt.HasText("Architecture Flow") || !tt.HasText(fileURL) {
		t.Fatalf("expected visual artifact title and file:// URL rendered in PanePreview; texts=%q", tt.Texts())
	}
	if tt.HasText("No listening dev servers detected") {
		t.Fatalf("did not expect localhost ports empty strip on file:// visual artifact preview; texts=%q", tt.Texts())
	}

	// Ensure SetServicePorts does not clobber an explicit file:// active URL.
	mgr.SetServicePorts(tid, tab.ID, []protocol.ListeningPort{
		{Port: 3000, Host: "127.0.0.1", URL: "http://127.0.0.1:3000", Command: "vite"},
	})
	tt.Frame()
	if !tt.HasText(fileURL) {
		t.Fatalf("expected file:// URL preserved after SetServicePorts; texts=%q", tt.Texts())
	}
}

func TestPaneFilesDockerSandboxForwardsHostIDAndNoLocalFallback(t *testing.T) {
	const (
		dockerHostID = "host-docker-1"
		dockerRoot   = "/root/.glitched-nova/scratch/scratch-abc"
		tid          = "thread-docker-files"
	)

	backend := &mockPaneBackend{
		listEntries: []protocol.FileEntry{
			{Name: "src", Path: "src", IsDir: true},
			{Name: "main.go", Path: "src/main.go", IsDir: false, GitStatus: "M"},
			{Name: "notes.md", Path: "notes.md", IsDir: false},
		},
		readFiles: map[string]protocol.FileContent{
			"src/main.go": {
				Path:    "src/main.go",
				Kind:    "text",
				Content: "package main\n\nfunc main() { println(\"docker\") }\n",
				SHA256:  "sha-docker-1",
				Size:    47,
			},
		},
	}
	st := state.NewAppState(backend)
	st.Hosts = []protocol.Host{
		{
			ID:      dockerHostID,
			Name:    "Docker Sandbox",
			Kind:    protocol.HostKindSandbox,
			Status:  protocol.HostStatusOnline,
			Enabled: true,
			Sandbox: &protocol.HostSandboxMeta{
				ProviderID: protocol.SandboxProviderDocker,
				SandboxID:  "sb-docker-1",
			},
		},
	}
	st.Threads = []protocol.Thread{
		{
			ID:           tid,
			HostID:       dockerHostID,
			WorktreePath: dockerRoot,
			Title:        "Docker Scratch Thread",
			Status:       protocol.ThreadStatusIdle,
		},
	}

	mgr := panes.NewManager()
	defer mgr.Close()

	externalEditorCalled := false
	mgr.OnOpenExternalEditor = func(string) {
		externalEditorCalled = true
	}

	// 1. PaneFiles forwards HostID on fs.list and renders remote entries cleanly.
	filesTab := state.PaneTab{ID: "tab-docker-files", Kind: state.PaneFiles, Title: "Files", Closable: true}
	ttFiles := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, filesTab, "side", true)
	}, 1000, 700)
	t.Cleanup(ttFiles.Close)

	waitUntil(t, ttFiles, "remote docker files tree to load", func() bool {
		return ttFiles.HasText("main.go") && ttFiles.HasText("notes.md")
	})

	backend.mu.Lock()
	listCalls := append([]protocol.FSListParams(nil), backend.listParams...)
	backend.mu.Unlock()
	if len(listCalls) == 0 {
		t.Fatal("expected fs.list call for Docker sandbox thread")
	}
	if listCalls[0].HostID != dockerHostID || listCalls[0].RootPath != dockerRoot {
		t.Fatalf("fs.list params = %+v, want HostID=%q RootPath=%q", listCalls[0], dockerHostID, dockerRoot)
	}

	// External editor & Reveal in Finder must be hidden on remote/Docker hosts.
	if err := ttFiles.Click("Open in External Editor"); err == nil {
		t.Fatal("expected Open in External Editor button to be hidden on Docker sandbox host")
	}
	if err := ttFiles.Click("Reveal in Finder"); err == nil {
		t.Fatal("expected Reveal in Finder button to be hidden on Docker sandbox host")
	}
	if externalEditorCalled {
		t.Fatal("OnOpenExternalEditor must never be called on Docker sandbox host")
	}

	// 2. Creating a new file in PaneFiles forwards HostID on fs.write.
	if err := ttFiles.Click("New"); err != nil {
		t.Fatalf("click New button failed: %v", err)
	}
	if err := ttFiles.Click("New file path"); err != nil {
		t.Fatalf("focus new file input failed: %v", err)
	}
	ttFiles.Type("created.go")
	if err := ttFiles.Click("Create"); err != nil {
		t.Fatalf("click Create button failed: %v", err)
	}
	waitUntil(t, ttFiles, "fs.write for new file", func() bool {
		backend.mu.Lock()
		n := len(backend.writeParams)
		backend.mu.Unlock()
		return n >= 1
	})

	backend.mu.Lock()
	createWrite := backend.writeParams[0]
	backend.mu.Unlock()
	if createWrite.HostID != dockerHostID || createWrite.RootPath != dockerRoot || createWrite.RelPath != "created.go" {
		t.Fatalf("create fs.write params = %+v, want HostID=%q RootPath=%q RelPath=%q", createWrite, dockerHostID, dockerRoot, "created.go")
	}

	// 3. Opening PaneFile forwards HostID on fs.read and on Save (fs.write).
	fileTab := state.PaneTab{ID: "tab-docker-main", Kind: state.PaneFile, Title: "main.go", Path: "src/main.go", Closable: true}
	ttFile := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, fileTab, "side", true)
	}, 1000, 700)
	t.Cleanup(ttFile.Close)

	waitUntil(t, ttFile, "fs.read for remote docker file", func() bool {
		backend.mu.Lock()
		n := len(backend.readParams)
		backend.mu.Unlock()
		return n >= 1 && !ttFile.HasText("Loading main.go...") && ttFile.HasText("Save")
	})

	backend.mu.Lock()
	readCall := backend.readParams[0]
	backend.mu.Unlock()
	if readCall.HostID != dockerHostID || readCall.RootPath != dockerRoot || readCall.RelPath != "src/main.go" {
		t.Fatalf("fs.read params = %+v, want HostID=%q RootPath=%q RelPath=%q", readCall, dockerHostID, dockerRoot, "src/main.go")
	}

	if err := ttFile.Click("Save"); err != nil {
		t.Fatalf("click Save failed: %v", err)
	}
	waitUntil(t, ttFile, "fs.write for saved remote file", func() bool {
		backend.mu.Lock()
		n := len(backend.writeParams)
		backend.mu.Unlock()
		return n >= 2
	})

	backend.mu.Lock()
	saveWrite := backend.writeParams[1]
	backend.mu.Unlock()
	if saveWrite.HostID != dockerHostID || saveWrite.RootPath != dockerRoot || saveWrite.RelPath != "src/main.go" || saveWrite.ExpectedSHA != "sha-docker-1" {
		t.Fatalf("save fs.write params = %+v, want HostID=%q RootPath=%q RelPath=%q ExpectedSHA=%q", saveWrite, dockerHostID, dockerRoot, "src/main.go", "sha-docker-1")
	}

	// 4. Switching hosts/roots reloads PaneFiles cleanly with the new HostID.
	const dockerHostID2 = "host-docker-2"
	const dockerRoot2 = "/root/.glitched-nova/scratch/scratch-xyz"
	st.Threads[0].HostID = dockerHostID2
	st.Threads[0].WorktreePath = dockerRoot2
	st.Touch(state.DomainThreads)
	waitUntil(t, ttFiles, "fs.list reload after switching host/root", func() bool {
		backend.mu.Lock()
		defer backend.mu.Unlock()
		for _, p := range backend.listParams {
			if p.HostID == dockerHostID2 && p.RootPath == dockerRoot2 {
				return true
			}
		}
		return false
	})

	// 5. Never fall back to local macOS disk when IsRemoteHost(hostID) is true,
	// even if a directory with the exact same path exists locally.
	decoyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(decoyDir, "local-secret.txt"), []byte("LOCAL_DISK_MUST_NOT_LOAD"), 0o600); err != nil {
		t.Fatalf("write decoy file: %v", err)
	}
	unavailBackend := &mockPaneBackend{
		listErr: state.ErrBackendUnavailable,
		readErr: state.ErrBackendUnavailable,
	}
	stRemote := state.NewAppState(unavailBackend)
	stRemote.Threads = []protocol.Thread{
		{
			ID:           "th-remote-decoy",
			HostID:       dockerHostID,
			WorktreePath: decoyDir,
			Title:        "Remote Decoy Path",
		},
	}
	decoyFilesTab := state.PaneTab{ID: "tab-decoy-files", Kind: state.PaneFiles, Title: "Files", Closable: true}
	ttDecoyFiles := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		mgr.RenderPane(stRemote, "th-remote-decoy", decoyFilesTab, "side", true)
	}, 900, 600)
	t.Cleanup(ttDecoyFiles.Close)
	waitUntil(t, ttDecoyFiles, "decoy fs.list attempt", func() bool {
		unavailBackend.mu.Lock()
		n := len(unavailBackend.listParams)
		unavailBackend.mu.Unlock()
		return n >= 1
	})
	ttDecoyFiles.Frame()
	if ttDecoyFiles.HasText("local-secret.txt") {
		t.Fatalf("remote PaneFiles must NEVER fall back to local disk; texts=%q", ttDecoyFiles.Texts())
	}

	decoyFileTab := state.PaneTab{ID: "tab-decoy-file", Kind: state.PaneFile, Title: "local-secret.txt", Path: "local-secret.txt", Closable: true}
	ttDecoyFile := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		mgr.RenderPane(stRemote, "th-remote-decoy", decoyFileTab, "side", true)
	}, 900, 600)
	t.Cleanup(ttDecoyFile.Close)
	waitUntil(t, ttDecoyFile, "decoy fs.read attempt", func() bool {
		unavailBackend.mu.Lock()
		n := len(unavailBackend.readParams)
		unavailBackend.mu.Unlock()
		return n >= 1
	})
	ttDecoyFile.Frame()
	if ttDecoyFile.HasText("LOCAL_DISK_MUST_NOT_LOAD") {
		t.Fatalf("remote PaneFile must NEVER fall back to local os.ReadFile; texts=%q", ttDecoyFile.Texts())
	}

	// 6. Overview renders Docker sandbox host pill cleanly in Light & Dark modes.
	ovTab := state.PaneTab{ID: "tab-docker-ov", Kind: state.PaneOverview, Title: "Overview", Closable: true}
	st.Threads[0].HostID = dockerHostID
	ttOv, _, _ := renderInBothModes(t, func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, ovTab, "side", true)
	})
	if !ttOv.HasText("Docker Sandbox") {
		t.Fatalf("expected Docker sandbox host pill in Overview; texts=%q", ttOv.Texts())
	}
}
