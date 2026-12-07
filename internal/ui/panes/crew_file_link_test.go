package panes_test

import (
	"context"
	"sync"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// rootedFSBackend serves fs.read per (root, relPath) and records reads/writes.
type rootedFSBackend struct {
	state.BaseBackend
	mu       sync.Mutex
	files    map[string]string // root + "|" + relPath -> content
	denied   map[string]bool   // roots whose reads fail with a non-not-found error
	crew     []protocol.Thread
	children []protocol.Thread
	reads    []protocol.FSReadParams
	writes   []protocol.FSWriteParams
}

func (b *rootedFSBackend) Call(_ context.Context, method string, params any, result any) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch method {
	case protocol.MethodCaptainCrewList:
		if len(b.crew) > 0 {
			*result.(*protocol.ThreadListResult) = protocol.ThreadListResult{
				Threads: append([]protocol.Thread(nil), b.crew...),
				Total:   len(b.crew),
			}
			return nil
		}
	case protocol.MethodThreadChildren:
		if len(b.children) > 0 {
			*result.(*protocol.ThreadChildrenResult) = protocol.ThreadChildrenResult{
				Children: append([]protocol.Thread(nil), b.children...),
			}
			return nil
		}
	case protocol.MethodFSRead:
		p := params.(protocol.FSReadParams)
		b.reads = append(b.reads, p)
		if b.denied[p.RootPath] {
			return protocol.NewRPCError(protocol.ErrCodeInternal, "open "+p.RootPath+"/"+p.RelPath+": permission denied", false)
		}
		content, ok := b.files[p.RootPath+"|"+p.RelPath]
		if !ok {
			return protocol.NewRPCError(protocol.ErrCodeNotFound, "lstat "+p.RootPath+"/"+p.RelPath+": no such file or directory", false)
		}
		*result.(*protocol.FileContent) = protocol.FileContent{Content: content, Kind: "text", SHA256: "sha-1"}
		return nil
	case protocol.MethodFSWrite:
		b.writes = append(b.writes, params.(protocol.FSWriteParams))
		if res, ok := result.(*protocol.FSWriteResult); ok {
			res.SHA256 = "sha-2"
		}
		return nil
	}
	return state.ErrBackendUnavailable
}

func TestFileTabFallsBackToCrewWorktree(t *testing.T) {
	const (
		captainID   = "thr-captain"
		captainRoot = "/wt/Cognium"
		crewRoot    = "/wt/Recommender"
		staleRoot   = "/wt/Old-crew"
	)
	backend := &rootedFSBackend{files: map[string]string{
		crewRoot + "|docs/recommendation.md":  "# Recommendation (crew)",
		staleRoot + "|docs/recommendation.md": "# stale copy",
	}}
	st := state.NewAppState(backend)
	now := time.Now()
	st.Threads = []protocol.Thread{
		{ID: captainID, Kind: protocol.ThreadKindCaptain, Title: "Cognium", WorktreePath: captainRoot},
		{ID: "thr-old", ParentThreadID: captainID, CaptainID: captainID, Title: "Old crew", WorktreePath: staleRoot, UpdatedAt: now.Add(-time.Hour)},
		{ID: "thr-rec", ParentThreadID: captainID, CaptainID: captainID, Title: "Recommender", WorktreePath: crewRoot, UpdatedAt: now},
		{ID: "thr-other", Title: "Unrelated", WorktreePath: "/wt/unrelated", UpdatedAt: now.Add(time.Hour)},
	}

	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-rec", Kind: state.PaneFile, Title: "recommendation.md", Path: "docs/recommendation.md", Closable: true}
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		mgr.RenderPane(st, captainID, tab, "side", true)
	}, 1000, 700)

	waitUntil(t, tt, "file loaded from crew worktree", func() bool {
		return tt.HasText("From crew worktree: Recommender")
	})
	if tt.HasText("no such file or directory") {
		t.Fatalf("error banner still shown; texts=%q", tt.Texts())
	}
	backend.mu.Lock()
	reads := append([]protocol.FSReadParams(nil), backend.reads...)
	backend.mu.Unlock()
	if len(reads) != 2 || reads[0].RootPath != captainRoot || reads[1].RootPath != crewRoot {
		t.Fatalf("expected the Captain's root then the most recently updated crew root, got %+v", reads)
	}

	// More frames must not reload in a loop just because the file's root
	// differs from the thread's root.
	for range 5 {
		tt.Frame()
	}
	backend.mu.Lock()
	n := len(backend.reads)
	backend.mu.Unlock()
	if n != 2 {
		t.Fatalf("file reloaded after the crew fallback: %d reads", n)
	}

	// Saving writes back to the crew worktree the file came from.
	if err := tt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	waitUntil(t, tt, "save", func() bool {
		backend.mu.Lock()
		defer backend.mu.Unlock()
		return len(backend.writes) == 1
	})
	backend.mu.Lock()
	w := backend.writes[0]
	backend.mu.Unlock()
	if w.RootPath != crewRoot || w.RelPath != "docs/recommendation.md" {
		t.Fatalf("save went to %q/%q, want the crew worktree", w.RootPath, w.RelPath)
	}
}

func TestFileTabKeepsErrorWhenNoCrewHasTheFile(t *testing.T) {
	backend := &rootedFSBackend{files: map[string]string{}}
	st := state.NewAppState(backend)
	st.Threads = []protocol.Thread{
		{ID: "thr-cap", Kind: protocol.ThreadKindCaptain, WorktreePath: "/wt/cap"},
		{ID: "thr-crew", ParentThreadID: "thr-cap", Title: "Crew", WorktreePath: "/wt/crew"},
	}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-missing", Kind: state.PaneFile, Title: "missing.md", Path: "docs/missing.md", Closable: true}
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		mgr.RenderPane(st, "thr-cap", tab, "side", true)
	}, 1000, 700)
	waitUntil(t, tt, "error shown", func() bool {
		return tt.HasText("not_found: lstat /wt/cap/docs/missing.md: no such file or directory")
	})
	if tt.HasText("From crew worktree") {
		t.Fatalf("must not claim a crew source when no crew has the file; texts=%q", tt.Texts())
	}
}

func TestFileTabDoesNotFallBackOnNonNotFoundErrors(t *testing.T) {
	backend := &rootedFSBackend{
		files:  map[string]string{"/wt/crew|docs/plan.md": "crew copy"},
		denied: map[string]bool{"/wt/cap": true},
	}
	st := state.NewAppState(backend)
	st.Threads = []protocol.Thread{
		{ID: "thr-cap", Kind: protocol.ThreadKindCaptain, WorktreePath: "/wt/cap"},
		{ID: "thr-crew", ParentThreadID: "thr-cap", Title: "Crew", WorktreePath: "/wt/crew"},
	}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-denied", Kind: state.PaneFile, Title: "plan.md", Path: "docs/plan.md", Closable: true}
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		mgr.RenderPane(st, "thr-cap", tab, "side", true)
	}, 1000, 700)
	waitUntil(t, tt, "permission error shown", func() bool {
		return tt.HasText("internal: open /wt/cap/docs/plan.md: permission denied")
	})
	if tt.HasText("From crew worktree") || tt.HasText("crew copy") {
		t.Fatalf("a non-not-found error must not open the crew's copy; texts=%q", tt.Texts())
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.reads) != 1 {
		t.Fatalf("expected only the Captain read, got %+v", backend.reads)
	}
}

func TestFileTabStopsOnNonNotFoundCrewError(t *testing.T) {
	now := time.Now()
	backend := &rootedFSBackend{
		files:  map[string]string{"/wt/old|docs/plan.md": "stale copy"},
		denied: map[string]bool{"/wt/new": true},
	}
	st := state.NewAppState(backend)
	st.Threads = []protocol.Thread{
		{ID: "thr-cap", Kind: protocol.ThreadKindCaptain, WorktreePath: "/wt/cap"},
		{ID: "thr-old", ParentThreadID: "thr-cap", Title: "Old crew", WorktreePath: "/wt/old", UpdatedAt: now.Add(-time.Hour)},
		{ID: "thr-new", ParentThreadID: "thr-cap", Title: "New crew", WorktreePath: "/wt/new", UpdatedAt: now},
	}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-crew-denied", Kind: state.PaneFile, Title: "plan.md", Path: "docs/plan.md", Closable: true}
	tt := ui.NewTester(func() {
		c := ui.Current()
		theme.ApplyTheme(c.Theme().Dark, s.Color{})
		mgr.RenderPane(st, "thr-cap", tab, "side", true)
	}, 1000, 700)
	waitUntil(t, tt, "crew permission error shown", func() bool {
		return tt.HasText("internal: open /wt/new/docs/plan.md: permission denied")
	})
	if tt.HasText("From crew worktree") || tt.HasText("stale copy") {
		t.Fatalf("a crew read error must not fall through to an older worktree; texts=%q", tt.Texts())
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.reads) != 2 || backend.reads[1].RootPath != "/wt/new" {
		t.Fatalf("expected Captain read then the newest crew read only, got %+v", backend.reads)
	}
}

func TestFileTabFallsBackToSubagentCrewWorktreeViaRPC(t *testing.T) {
	t.Run("captain_subagent_crew_via_crew_list", func(t *testing.T) {
		const (
			captainID   = "thr-captain"
			captainRoot = "/wt/Cognium"
			subCrewRoot = "/wt/SubRec"
		)
		now := time.Now()
		backend := &rootedFSBackend{
			files: map[string]string{
				subCrewRoot + "|docs/rec.md": "# Subagent recommendation",
			},
			crew: []protocol.Thread{{
				ID:             "thr-sub-crew",
				Kind:           protocol.ThreadKindSubagent,
				CaptainID:      captainID,
				ParentThreadID: captainID,
				Title:          "Subagent Recommender",
				WorktreePath:   subCrewRoot,
				UpdatedAt:      now,
			}},
		}
		st := state.NewAppState(backend)
		st.Threads = []protocol.Thread{
			{ID: captainID, Kind: protocol.ThreadKindCaptain, Title: "Cognium", WorktreePath: captainRoot},
		}

		mgr := panes.NewManager()
		defer mgr.Close()
		tab := state.PaneTab{ID: "tab-sub-rec", Kind: state.PaneFile, Title: "rec.md", Path: "docs/rec.md", Closable: true}
		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, s.Color{})
			mgr.RenderPane(st, captainID, tab, "side", true)
		}, 1000, 700)

		waitUntil(t, tt, "file loaded from subagent crew worktree", func() bool {
			return tt.HasText("From crew worktree: Subagent Recommender")
		})
		if tt.HasText("no such file or directory") {
			t.Fatalf("error banner still shown; texts=%q", tt.Texts())
		}

		if err := tt.Click("Save"); err != nil {
			t.Fatalf("click Save: %v", err)
		}
		waitUntil(t, tt, "save", func() bool {
			backend.mu.Lock()
			defer backend.mu.Unlock()
			return len(backend.writes) == 1
		})
		backend.mu.Lock()
		w := backend.writes[0]
		backend.mu.Unlock()
		if w.RootPath != subCrewRoot || w.RelPath != "docs/rec.md" {
			t.Fatalf("save went to %q/%q, want subagent crew worktree %q", w.RootPath, w.RelPath, subCrewRoot)
		}
	})

	t.Run("non_captain_subagent_child_via_thread_children", func(t *testing.T) {
		const (
			parentID     = "thr-parent"
			parentRoot   = "/wt/parent"
			subChildRoot = "/wt/subchild"
		)
		now := time.Now()
		backend := &rootedFSBackend{
			files: map[string]string{
				subChildRoot + "|notes.md": "# Subagent child notes",
			},
			children: []protocol.Thread{{
				ID:             "thr-sub-child",
				Kind:           protocol.ThreadKindSubagent,
				ParentThreadID: parentID,
				Title:          "Subagent Child",
				WorktreePath:   subChildRoot,
				UpdatedAt:      now,
			}},
		}
		st := state.NewAppState(backend)
		st.Threads = []protocol.Thread{
			{ID: parentID, Kind: protocol.ThreadKindThread, Title: "Parent Thread", WorktreePath: parentRoot},
		}

		mgr := panes.NewManager()
		defer mgr.Close()
		tab := state.PaneTab{ID: "tab-sub-child", Kind: state.PaneFile, Title: "notes.md", Path: "notes.md", Closable: true}
		tt := ui.NewTester(func() {
			c := ui.Current()
			theme.ApplyTheme(c.Theme().Dark, s.Color{})
			mgr.RenderPane(st, parentID, tab, "side", true)
		}, 1000, 700)

		waitUntil(t, tt, "file loaded from subagent child worktree", func() bool {
			return tt.HasText("From crew worktree: Subagent Child")
		})
		if tt.HasText("no such file or directory") {
			t.Fatalf("error banner still shown; texts=%q", tt.Texts())
		}
	})
}
