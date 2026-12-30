package panes_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// answersBackend answers calls with a function.
type answersBackend struct {
	state.BaseBackend
	mu     sync.Mutex
	answer func(method string, params any) (any, error)
}

func (b *answersBackend) Call(_ context.Context, method string, params, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	res, err := b.answer(method, params)
	if err != nil {
		return err
	}
	if res == nil {
		return state.ErrBackendUnavailable
	}
	raw, _ := json.Marshal(res)
	return json.Unmarshal(raw, result)
}

func newPane(t *testing.T, tab state.PaneTab, thread protocol.Thread, answer func(method string, params any) (any, error)) (*state.AppState, *panes.Manager, *ui.Tester) {
	t.Helper()
	st := state.NewAppState(&answersBackend{answer: answer})
	st.Sound.SetMuted(true)
	st.UpsertThread(thread)
	mgr := panes.NewManager()
	t.Cleanup(mgr.Close)
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, thread.ID, tab, "leaf", true)
	}, 900, 700)
	t.Cleanup(tt.Close)
	tt.Frame()
	return st, mgr, tt
}

func TestSavingKeepsWindowsLineEnds(t *testing.T) {
	var saved atomic.Value
	_, mgr, tt := newPane(t, state.PaneTab{ID: "f", Kind: state.PaneFile, Path: "a.txt", Title: "a.txt"}, protocol.Thread{ID: "t", WorktreePath: "/w"},
		func(method string, params any) (any, error) {
			switch method {
			case protocol.MethodFSRead:
				return protocol.FileContent{Path: "a.txt", Kind: "text", Content: "one\r\ntwo\r\n", SHA256: "x"}, nil
			case protocol.MethodFSWrite:
				saved.Store(params.(protocol.FSWriteParams).Content)
				return protocol.FSWriteResult{}, nil
			}
			return nil, nil
		})
	waitUntil(t, tt, "the file", func() bool { return panes.FileBufferForTest(mgr, "t", "f").String() == "one\ntwo\n" })
	panes.FileBufferForTest(mgr, "t", "f").Edit(editor.Edit{Text: "x"})
	tt.Frame()
	if err := tt.Click("Save"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the save", func() bool { return saved.Load() != nil })
	if got := saved.Load(); got != "xone\r\ntwo\r\n" {
		t.Fatalf("saved %q", got)
	}
}

func TestLongFileShowsAsItsBeginning(t *testing.T) {
	saves := 0
	_, _, tt := newPane(t, state.PaneTab{ID: "f", Kind: state.PaneFile, Path: "a.log", Title: "a.log"}, protocol.Thread{ID: "t", WorktreePath: "/w"},
		func(method string, _ any) (any, error) {
			switch method {
			case protocol.MethodFSRead:
				return protocol.FileContent{Path: "a.log", Kind: "text", Content: "the beginning", Truncated: true, SHA256: "x"}, nil
			case protocol.MethodFSWrite:
				saves++
			}
			return nil, nil
		})
	waitUntil(t, tt, "the notice", func() bool { return tt.HasText("This file is too long to show whole.") })
	if err := tt.Click("Save"); err == nil || saves != 0 {
		t.Fatal("the beginning of a file can be saved over it")
	}
}

func filesBackend(asked *atomic.Int32) func(string, any) (any, error) {
	return func(method string, params any) (any, error) {
		switch p := params.(type) {
		case protocol.FSListParams:
			asked.Add(1)
			if p.RelPath == "alpha/beta/gamma/delta" {
				return protocol.FSListResult{Entries: []protocol.FileEntry{{Path: "alpha/beta/gamma/delta/e.txt"}}}, nil
			}
			return protocol.FSListResult{Entries: []protocol.FileEntry{
				{Path: "alpha", IsDir: true}, {Path: "alpha/beta", IsDir: true}, {Path: "alpha/beta/gamma", IsDir: true}, {Path: "alpha/beta/gamma/delta", IsDir: true}, {Path: "alpha/top.txt"},
			}}, nil
		case protocol.SearchFilesParams:
			return protocol.SearchResult{Files: []string{"alpha/beta/gamma/delta/x/deep.go"}}, nil
		}
		return nil, nil
	}
}

func TestFilesBelowTheFourthFolder(t *testing.T) {
	var asked atomic.Int32
	_, _, tt := newPane(t, state.PaneTab{ID: "files", Kind: state.PaneFiles}, protocol.Thread{ID: "t", WorktreePath: "/w"}, filesBackend(&asked))
	waitUntil(t, tt, "the tree", func() bool { return tt.HasText("top.txt") })
	if err := tt.Click("delta"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the deep folder's content", func() bool { return tt.HasText("e.txt") })

	// A folder that the user shut stays shut.
	if err := tt.Click("beta"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the folder to shut", func() bool { return !tt.HasText("gamma") })
	before := asked.Load()
	if err := tt.Click("Refresh file tree"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the refresh", func() bool { return asked.Load() > before })
	tt.Frame()
	if tt.HasText("gamma") {
		t.Fatal("Refresh opened a folder that was shut")
	}
}

func TestFilesFilterFindsDeepFiles(t *testing.T) {
	var asked atomic.Int32
	_, mgr, tt := newPane(t, state.PaneTab{ID: "files", Kind: state.PaneFiles}, protocol.Thread{ID: "t", WorktreePath: "/w"}, filesBackend(&asked))
	waitUntil(t, tt, "the tree", func() bool { return tt.HasText("top.txt") })
	panes.SetFilesFilterForTest(mgr, "t", "files", "deep")
	waitUntil(t, tt, "the deep file", func() bool { return tt.HasText("alpha/beta/gamma/delta/x/deep.go") })
}

func TestTodosAreSentOneAfterTheOther(t *testing.T) {
	hub := protocol.Thread{ID: "t", Todos: []protocol.TodoItem{{ID: "1", Title: "First", Status: "pending"}}}
	refuse := false
	st, _, tt := newPane(t, state.PaneTab{ID: "o", Kind: state.PaneOverview}, protocol.Thread{ID: "t", Todos: slices.Clone(hub.Todos)},
		func(method string, params any) (any, error) {
			switch method {
			case protocol.MethodThreadUpdate:
				if refuse {
					return nil, errors.New("refused")
				}
				hub.Todos = params.(panes.ThreadTodosUpdateParams).Todos
				return hub, nil
			case protocol.MethodThreadGet:
				return hub, nil
			}
			return nil, nil
		})
	refuse = true
	if err := tt.Click("Toggle First"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(st.Toasts) == 0 {
		t.Fatal("nothing says that the change was refused")
	}
	if th, _ := st.FindThread("t"); th.Todos[0].Status != "pending" {
		t.Fatalf("a refused change stays on screen: %+v", th.Todos)
	}
}

func TestFailedSetupIsNotCalledCompleted(t *testing.T) {
	st, _, tt := newPane(t, state.PaneTab{ID: "s", Kind: state.PaneSetup}, protocol.Thread{ID: "t", ProjectID: "p", WorktreePath: "/w"},
		func(method string, _ any) (any, error) {
			switch method {
			case protocol.MethodProjectSetupGet, protocol.MethodProjectSetupRun:
				return protocol.ProjectSetup{ProjectID: "p", InstallScript: "false", LastStatus: "failed", LastLog: "exit 1"}, nil
			}
			return nil, nil
		})
	st.Projects = []protocol.Project{{ID: "p", Name: "P"}}
	if err := tt.Click("Run Setup again"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the toast", func() bool { return len(st.Toasts) > 0 })
	if got := st.Toasts[0].Title; got != "Setup failed" {
		t.Fatalf("a setup that failed says %q", got)
	}
}

func TestPortsOfStoppedServersAndOtherMachines(t *testing.T) {
	ports := []protocol.ListeningPort{{Port: 3123, URL: "http://127.0.0.1:3123", Command: "node"}}
	st, _, tt := newPane(t, state.PaneTab{ID: "p", Kind: state.PaneServicePreview}, protocol.Thread{ID: "t", HostID: "vps", WorktreePath: "/w"},
		func(method string, _ any) (any, error) {
			if method == protocol.MethodPortsList {
				return protocol.PortsListResult{Ports: ports}, nil
			}
			return nil, nil
		})
	st.UpsertHost(protocol.Host{ID: "vps", Name: "builder"})
	waitUntil(t, tt, "the port", func() bool { return tt.HasText(":3123 node") })
	if err := tt.Click(":3123 node"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), "\n"), "builder") || tt.HasText("http://127.0.0.1:3123") {
		t.Fatalf("a server on another machine shows as this one's: %q", tt.Texts())
	}
	ports = nil
	if err := tt.Click("Refresh listening ports"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "an empty list", func() bool { return !tt.HasText(":3123 node") })
}
