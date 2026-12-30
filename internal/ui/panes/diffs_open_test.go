package panes_test

import (
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A diff opened from the chat shows that file as it is now, also in a pane that
// is open on another file or another scope. If it isn't changed any more, the
// pane says so and shows no other in its place.
func TestDiffFromTheChatOpensItsFile(t *testing.T) {
	const tid = "th-diffs"
	file := func(path string) protocol.DiffFile {
		return protocol.DiffFile{Path: path, Additions: 1, OldContent: "a\n", NewContent: "a\nnew in " + path + "\n"}
	}
	a, b := file("web/a.go"), file("web/b.go")
	bk := &diffReviewMockBackend{diffFiles: []protocol.DiffFile{a, b}}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/srv/work"}}
	mgr := panes.NewManager()
	defer mgr.Close()

	st.OpenDiffs(tid, "/srv/work/web/b.go")
	tabs := func() (out []state.PaneTab) {
		var walk func(n *state.TileNode)
		walk = func(n *state.TileNode) {
			if n == nil {
				return
			}
			for _, tab := range n.Tabs {
				if tab.Kind == state.PaneDiffs {
					out = append(out, tab)
				}
			}
			walk(n.First)
			walk(n.Second)
		}
		walk(st.LayoutForThread(tid).Root)
		return out
	}
	if got := tabs(); len(got) != 1 {
		t.Fatalf("Diffs tabs: %+v", got)
	}
	tab := tabs()[0]
	mount := func() *ui.Tester {
		return ui.NewTester(func() {
			theme.ApplySystemTheme(theme.Overrides{})
			mgr.RenderPane(st, tid, tab, "side", true)
			ui.Button("Card of b.go").OnClick(func() { st.OpenDiffs(tid, "web/b.go") })
		}, 1200, 760)
	}
	tt := mount()
	shows := func(desc, text, not string) {
		t.Helper()
		waitUntil(t, tt, desc, func() bool { return tt.HasText(text) })
		if tt.HasText(not) {
			t.Fatalf("%s: shows %q; texts=%q", desc, not, tt.Texts())
		}
	}
	const gone = "This file isn't changed any more"
	shows("the file", "web/b.go", "web/a.go")

	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	click("a.go")
	shows("another file", "web/a.go", "web/b.go")
	click("Card of b.go")
	shows("the same card again", "web/b.go", "web/a.go")
	click("a.go")
	click("Uncommitted")
	tt.Frame()
	click("PR Preview")
	waitUntil(t, tt, "the other scope", func() bool {
		asked := bk.snapshotDiffs()
		return asked[len(asked)-1].Scope == protocol.DiffScopePRPreview
	})
	st.OpenDiffs(tid, "web/b.go") // the same file again
	st.Notify()
	shows("the file again", "web/b.go", "web/a.go")
	if asked := bk.snapshotDiffs(); asked[len(asked)-1].Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("asked for %+v", asked[len(asked)-1])
	}
	if got := tabs(); len(got) != 1 {
		t.Fatalf("Diffs tabs: %+v", got)
	}

	bk.mu.Lock()
	bk.diffFiles = []protocol.DiffFile{a}
	bk.mu.Unlock()
	st.OpenDiffs(tid, "web/b.go")
	st.Notify()
	shows("a file that is gone", gone, "web/a.go")
	click("a.go")
	shows("the user's choice", "web/a.go", gone)

	st.OpenDiffs(tid, "/srv/other/a.go")
	st.Notify()
	shows("a file outside the repository", "This file isn’t among this thread’s changes.", gone)
	st.OpenDiffs(tid, "web/../b.go")
	st.Notify()
	shows("a name with .. in it", "This file isn’t among this thread’s changes.", gone)

	// The thread's folder is one of the repository.
	bk.mu.Lock()
	bk.diffTop, bk.diffFolder, bk.diffFiles = "/srv", "web", []protocol.DiffFile{file("b.go"), b}
	bk.mu.Unlock()
	st.OpenDiffs(tid, "/srv/work/b.go")
	st.Notify()
	shows("a file below the top", "web/b.go", gone)

	// The pane mounted anew keeps the user's choice.
	click("b.go")
	tt = mount()
	shows("mounted anew", "b.go", gone)
	if tt.HasText("web/b.go") {
		t.Fatalf("the chat's file is back; texts=%q", tt.Texts())
	}
}

// An older hub doesn't say where the thread's folder is in the repository. A
// file that the chat opened may be another one then, so Revert is only offered
// once the user has chosen it in the list.
func TestDiffFromTheChatRevertsOnlyWhatIsSure(t *testing.T) {
	const tid = "th-revert"
	st := state.NewAppState(nil)
	bk := &diffReviewMockBackend{diffFiles: []protocol.DiffFile{{Path: "a.txt", Status: "modified", Patch: revertPatch, Additions: 2, Deletions: 2}}}
	st.Backend = bk
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	var tt *ui.Tester
	offered := func() bool {
		for y := float32(60); y < 400; y += 4 {
			tt.MoveTo(ui.Point{X: 700, Y: y})
			tt.Frame()
			if _, ok := tt.AccessNamed("Revert this change"); ok {
				return true
			}
		}
		return false
	}
	open := func(top string) {
		t.Helper()
		bk.mu.Lock()
		bk.diffTop = top
		n := len(bk.diffCalls)
		bk.mu.Unlock()
		st.OpenDiffs(tid, "a.txt")
		if tt == nil {
			tt = ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, tid, tab, "side", true)
			}, 1200, 760)
		}
		st.Notify()
		waitUntil(t, tt, "the diff", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("New text") })
		advance(tt)
	}
	open("")
	if offered() {
		t.Error("Revert is offered for a file that may be another one")
	}
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !offered() {
		t.Error("Revert isn't offered for a file of the list")
	}
	open("/w")
	if !offered() {
		t.Error("Revert isn't offered though the hub says which file it is")
	}
}

// Until the hub has answered, nobody knows which file the chat means: the thread
// may have moved to another folder since the pane was loaded. The pane shows no
// other file in the meantime, and nothing to revert.
func TestDiffFromTheChatWaitsForTheAnswer(t *testing.T) {
	const tid = "th-wait"
	file := func(path string) protocol.DiffFile {
		return protocol.DiffFile{Path: path, Status: "modified", Patch: revertPatch, Additions: 2, Deletions: 2}
	}
	bk := &diffReviewMockBackend{diffTop: "/w", diffFiles: []protocol.DiffFile{file("a.txt"), file("web/a.txt")}}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
		ui.Button("The card").OnClick(func() { st.OpenDiffs(tid, "a.txt") })
	}, 1200, 760)
	offered := func() bool {
		for y := float32(60); y < 400; y += 4 {
			tt.MoveTo(ui.Point{X: 700, Y: y})
			tt.Frame()
			if _, ok := tt.AccessNamed("Revert this change"); ok {
				return true
			}
		}
		return false
	}
	const loading, refresh = "Computing diffs...", "Refresh"
	// hold has the hub answer with err, once the function it returns is called.
	hold := func(err error) func() {
		gate := make(chan struct{})
		bk.mu.Lock()
		bk.diffGate, bk.diffErr = gate, err
		bk.mu.Unlock()
		return func() {
			bk.mu.Lock()
			bk.diffGate = nil
			bk.mu.Unlock()
			close(gate)
		}
	}
	open := func() {
		t.Helper()
		if err := tt.Click("The card"); err != nil {
			t.Fatal(err)
		}
		advance(tt)
	}
	waitUntil(t, tt, "the first diff", func() bool { return tt.HasText("New text") })
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !offered() {
		t.Fatal("Revert isn't offered for a file of the list")
	}

	bk.mu.Lock()
	bk.diffFolder = "web"
	bk.mu.Unlock()
	answer := hold(nil)
	open()
	if !tt.HasText(loading) || tt.HasText("New text") || offered() {
		t.Fatalf("a diff is there before the answer; texts=%q", tt.Texts())
	}
	answer()
	waitUntil(t, tt, "the thread's file", func() bool { return tt.HasText("web/a.txt") && !tt.HasText(loading) })
	if !offered() {
		t.Error("Revert isn't offered once the hub has said which file it is")
	}

	// The list is the user's own choice, also while the hub is busy.
	answer = hold(nil)
	open()
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(loading) || !offered() {
		t.Errorf("the user's choice isn't shown; texts=%q", tt.Texts())
	}
	answer()
	advance(tt)
	if tt.HasText("web/a.txt") {
		t.Errorf("the chat's file is back; texts=%q", tt.Texts())
	}

	for _, err := range []error{errors.New("git is stuck"), state.ErrBackendUnavailable} {
		answer = hold(err)
		open()
		answer()
		waitUntil(t, tt, "the failure", func() bool { return tt.HasText("Couldn’t load the diff") })
		if tt.HasText("New text") || offered() {
			t.Errorf("%v: another diff is there; texts=%q", err, tt.Texts())
		}
		hold(nil)()
		if err := tt.Click(refresh); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "the file after all", func() bool { return tt.HasText("web/a.txt") })
	}

	// A click counts while the answer of the one before is on its way, also after
	// another file was picked.
	answer = hold(nil)
	open()
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	open()
	if !tt.HasText(loading) || tt.HasText("New text") {
		t.Fatalf("the second click on the card is lost; texts=%q", tt.Texts())
	}
	answer()
	waitUntil(t, tt, "the file of the second click", func() bool { return tt.HasText("web/a.txt") && tt.HasText("New text") })

	// The answer is about the folder that the thread was in, and it has moved.
	answer = hold(nil)
	st.Threads[0].WorktreePath = "/w/web"
	st.OpenDiffs(tid, "/w/web/a.txt")
	st.Notify()
	advance(tt)
	n := len(bk.snapshotDiffs())
	st.Threads[0].WorktreePath = "/w"
	bk.mu.Lock()
	bk.diffFolder = ""
	bk.mu.Unlock()
	answer()
	waitUntil(t, tt, "the answer about the new folder", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("web/a.txt") })
	if tt.HasText("web/web/a.txt") {
		t.Errorf("the old answer went with the new folder; texts=%q", tt.Texts())
	}

	// Another scope ends the click's request, also if it can't be read.
	set := func(files ...protocol.DiffFile) {
		bk.mu.Lock()
		bk.diffFiles = files
		bk.mu.Unlock()
	}
	const gone = "This file isn't changed any more"
	files := bk.diffFiles
	// What a refresh from before the click brings is too old.
	answer = hold(nil)
	if err := tt.Click("Refresh diffs"); err != nil {
		t.Fatal(err)
	}
	advance(tt)
	set()
	open()
	answer()
	waitUntil(t, tt, "that the file is gone", func() bool { return tt.HasText(gone) })
	answer = hold(errors.New("git is stuck"))
	if err := tt.Click("Uncommitted"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("PR Preview"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(gone) {
		t.Errorf("the other scope shows the old message; texts=%q", tt.Texts())
	}
	answer()
	waitUntil(t, tt, "the failure of the other scope", func() bool { return tt.HasText("Couldn’t load the changes") })
	if tt.HasText(gone) {
		t.Errorf("the other scope shows the old message once it failed; texts=%q", tt.Texts())
	}
	set(files...)
	hold(nil)()

	// A sleeping machine is asked once it is awake.
	open()
	waitUntil(t, tt, "the file again", func() bool { return tt.HasText("New text") })
	answer = hold(nil)
	if err := tt.Click("Refresh diffs"); err != nil {
		t.Fatal(err)
	}
	advance(tt)
	n = len(bk.snapshotDiffs())
	st.Threads[0].HostID = "box"
	st.Hosts = []protocol.Host{{ID: "box", Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "stopped"}}}
	st.Touch(state.DomainData)
	open()
	if tt.HasText("New text") || len(bk.snapshotDiffs()) != n {
		t.Fatalf("on a sleeping machine: %q", tt.Texts())
	}
	answer() // of the refresh, which was before
	advance(tt)
	if !tt.HasText("Sleeping") || len(bk.snapshotDiffs()) != n {
		t.Fatalf("a sleeping machine was asked: %q", tt.Texts())
	}
	st.Hosts[0].Status, st.Hosts[0].Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	st.Touch(state.DomainData)
	st.Notify()
	waitUntil(t, tt, "the file on the woken machine", func() bool { return tt.HasText("a.txt") && tt.HasText("New text") })

	// Once awake, it is asked again though the call from before failed.
	answer = hold(errors.New("git is stuck"))
	if err := tt.Click("Refresh diffs"); err != nil {
		t.Fatal(err)
	}
	advance(tt)
	st.Hosts[0].Status, st.Hosts[0].Sandbox.SandboxState = protocol.HostStatusStopped, "stopped"
	st.Touch(state.DomainData)
	st.Notify()
	advance(tt)
	st.Hosts[0].Status, st.Hosts[0].Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	st.Touch(state.DomainData)
	st.Notify()
	advance(tt)
	n = len(bk.snapshotDiffs())
	bk.mu.Lock()
	bk.diffErr = nil
	bk.mu.Unlock()
	answer()
	waitUntil(t, tt, "the next answer", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("New text") })
	if tt.HasText("git is stuck") {
		t.Errorf("the failure from before is shown; texts=%q", tt.Texts())
	}
}

// The file that the chat opened stays the one asked for, also when it was the
// last change and others come after it.
func TestDiffFromTheChatOfTheLastChange(t *testing.T) {
	const tid, gone = "th-last", "This file isn't changed any more"
	bk := &diffReviewMockBackend{}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	st.OpenDiffs(tid, "a.txt")
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)
	waitUntil(t, tt, "that the file is gone", func() bool { return tt.HasText(gone) })
	set := func(names ...string) {
		t.Helper()
		bk.mu.Lock()
		bk.diffFiles = nil
		for _, name := range names {
			bk.diffFiles = append(bk.diffFiles, protocol.DiffFile{Path: name, Status: "modified", Patch: revertPatch})
		}
		n := len(bk.diffCalls)
		bk.mu.Unlock()
		if err := tt.Click("Refresh diffs"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "the refresh", func() bool { return len(bk.snapshotDiffs()) > n })
		advance(tt)
	}
	set("b.txt")
	if !tt.HasText(gone) || !tt.HasText("b.txt") || tt.HasText("New text") {
		t.Fatalf("after another file has changed: %q", tt.Texts())
	}
	set("a.txt", "b.txt")
	if tt.HasText(gone) || !tt.HasText("New text") {
		t.Fatalf("after the file has changed again: %q", tt.Texts())
	}
	set()
	if !tt.HasText(gone) {
		t.Fatalf("after the last change is gone: %q", tt.Texts())
	}
	fail := func(err error) {
		bk.mu.Lock()
		bk.diffErr = err
		bk.mu.Unlock()
	}
	fail(state.ErrBackendUnavailable)
	st.OpenDiffs(tid, "a.txt")
	st.Notify()
	waitUntil(t, tt, "that nobody answered", func() bool { return tt.HasText("Couldn’t load the diff") })
	fail(nil)
	st.OpenDiffs(tid, "/srv/other/a.txt")
	st.Notify()
	waitUntil(t, tt, "that the file is outside", func() bool { return tt.HasText("This file isn’t among this thread’s changes.") })

	// Another scope is about all of it again.
	choose := func(from, to string) {
		for _, label := range []string{from, to} {
			if err := tt.Click(label); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
		}
	}
	const clean = "Working tree is clean for the selected scope."
	for _, err := range []error{errors.New("git is stuck"), state.ErrBackendUnavailable} {
		// Without an answer, nothing says that there are no changes.
		fail(err)
		choose("Uncommitted", "PR Preview")
		waitUntil(t, tt, "that the other scope failed", func() bool {
			if tt.HasText(clean) {
				t.Fatalf("%v: it says that nothing changed; texts=%q", err, tt.Texts())
			}
			return tt.HasText("Couldn’t load the changes")
		})
		fail(nil)
		choose("PR Preview", "Uncommitted")
		waitUntil(t, tt, "the first scope", func() bool { return tt.HasText(clean) })
	}
	choose("Uncommitted", "PR Preview")
	waitUntil(t, tt, "the other scope", func() bool {
		asked := bk.snapshotDiffs()
		return asked[len(asked)-1].Scope == protocol.DiffScopePRPreview
	})
	st.OpenDiffs(tid, "web/b.go") // the same file again
	st.Notify()
	shows("the file again", "web/b.go", "web/a.go")
	if asked := bk.snapshotDiffs(); asked[len(asked)-1].Scope != protocol.DiffScopeUncommitted {
		t.Fatalf("asked for %+v", asked[len(asked)-1])
	}
	if got := tabs(); len(got) != 1 {
		t.Fatalf("Diffs tabs: %+v", got)
	}

	bk.mu.Lock()
	bk.diffFiles = []protocol.DiffFile{a}
	bk.mu.Unlock()
	st.OpenDiffs(tid, "web/b.go")
	st.Notify()
	shows("a file that is gone", gone, "web/a.go")
	click("a.go")
	shows("the user's choice", "web/a.go", gone)

	st.OpenDiffs(tid, "/srv/other/a.go")
	st.Notify()
	shows("a file outside the repository", "This file isn’t among this thread’s changes.", gone)
	st.OpenDiffs(tid, "web/../b.go")
	st.Notify()
	shows("a name with .. in it", "This file isn’t among this thread’s changes.", gone)

	// The thread's folder is one of the repository.
	bk.mu.Lock()
	bk.diffTop, bk.diffFolder, bk.diffFiles = "/srv", "web", []protocol.DiffFile{file("b.go"), b}
	bk.mu.Unlock()
	st.OpenDiffs(tid, "/srv/work/b.go")
	st.Notify()
	shows("a file below the top", "web/b.go", gone)

	// The pane mounted anew keeps the user's choice.
	click("b.go")
	tt = mount()
	shows("mounted anew", "b.go", gone)
	if tt.HasText("web/b.go") {
		t.Fatalf("the chat's file is back; texts=%q", tt.Texts())
	}
}

// An older hub doesn't say where the thread's folder is in the repository. A
// file that the chat opened may be another one then, so Revert is only offered
// once the user has chosen it in the list.
func TestDiffFromTheChatRevertsOnlyWhatIsSure(t *testing.T) {
	const tid = "th-revert"
	st := state.NewAppState(nil)
	bk := &diffReviewMockBackend{diffFiles: []protocol.DiffFile{{Path: "a.txt", Status: "modified", Patch: revertPatch, Additions: 2, Deletions: 2}}}
	st.Backend = bk
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	var tt *ui.Tester
	offered := func() bool {
		for y := float32(60); y < 400; y += 4 {
			tt.MoveTo(ui.Point{X: 700, Y: y})
			tt.Frame()
			if _, ok := tt.AccessNamed("Revert this change"); ok {
				return true
			}
		}
		return false
	}
	open := func(top string) {
		t.Helper()
		bk.mu.Lock()
		bk.diffTop = top
		n := len(bk.diffCalls)
		bk.mu.Unlock()
		st.OpenDiffs(tid, "a.txt")
		if tt == nil {
			tt = ui.NewTester(func() {
				theme.ApplySystemTheme(theme.Overrides{})
				mgr.RenderPane(st, tid, tab, "side", true)
			}, 1200, 760)
		}
		st.Notify()
		waitUntil(t, tt, "the diff", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("New text") })
		advance(tt)
	}
	open("")
	if offered() {
		t.Error("Revert is offered for a file that may be another one")
	}
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !offered() {
		t.Error("Revert isn't offered for a file of the list")
	}
	open("/w")
	if !offered() {
		t.Error("Revert isn't offered though the hub says which file it is")
	}
}

// Until the hub has answered, nobody knows which file the chat means: the thread
// may have moved to another folder since the pane was loaded. The pane shows no
// other file in the meantime, and nothing to revert.
func TestDiffFromTheChatWaitsForTheAnswer(t *testing.T) {
	const tid = "th-wait"
	file := func(path string) protocol.DiffFile {
		return protocol.DiffFile{Path: path, Status: "modified", Patch: revertPatch, Additions: 2, Deletions: 2}
	}
	bk := &diffReviewMockBackend{diffTop: "/w", diffFiles: []protocol.DiffFile{file("a.txt"), file("web/a.txt")}}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
		ui.Button("The card").OnClick(func() { st.OpenDiffs(tid, "a.txt") })
	}, 1200, 760)
	offered := func() bool {
		for y := float32(60); y < 400; y += 4 {
			tt.MoveTo(ui.Point{X: 700, Y: y})
			tt.Frame()
			if _, ok := tt.AccessNamed("Revert this change"); ok {
				return true
			}
		}
		return false
	}
	const loading, refresh = "Computing diffs...", "Refresh"
	// hold has the hub answer with err, once the function it returns is called.
	hold := func(err error) func() {
		gate := make(chan struct{})
		bk.mu.Lock()
		bk.diffGate, bk.diffErr = gate, err
		bk.mu.Unlock()
		return func() {
			bk.mu.Lock()
			bk.diffGate = nil
			bk.mu.Unlock()
			close(gate)
		}
	}
	open := func() {
		t.Helper()
		if err := tt.Click("The card"); err != nil {
			t.Fatal(err)
		}
		advance(tt)
	}
	waitUntil(t, tt, "the first diff", func() bool { return tt.HasText("New text") })
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !offered() {
		t.Fatal("Revert isn't offered for a file of the list")
	}

	bk.mu.Lock()
	bk.diffFolder = "web"
	bk.mu.Unlock()
	answer := hold(nil)
	open()
	if !tt.HasText(loading) || tt.HasText("New text") || offered() {
		t.Fatalf("a diff is there before the answer; texts=%q", tt.Texts())
	}
	answer()
	waitUntil(t, tt, "the thread's file", func() bool { return tt.HasText("web/a.txt") && !tt.HasText(loading) })
	if !offered() {
		t.Error("Revert isn't offered once the hub has said which file it is")
	}

	// The list is the user's own choice, also while the hub is busy.
	answer = hold(nil)
	open()
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(loading) || !offered() {
		t.Errorf("the user's choice isn't shown; texts=%q", tt.Texts())
	}
	answer()
	advance(tt)
	if tt.HasText("web/a.txt") {
		t.Errorf("the chat's file is back; texts=%q", tt.Texts())
	}

	for _, err := range []error{errors.New("git is stuck"), state.ErrBackendUnavailable} {
		answer = hold(err)
		open()
		answer()
		waitUntil(t, tt, "the failure", func() bool { return tt.HasText("Couldn’t load the diff") })
		if tt.HasText("New text") || offered() {
			t.Errorf("%v: another diff is there; texts=%q", err, tt.Texts())
		}
		hold(nil)()
		if err := tt.Click(refresh); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "the file after all", func() bool { return tt.HasText("web/a.txt") })
	}

	// A click counts while the answer of the one before is on its way, also after
	// another file was picked.
	answer = hold(nil)
	open()
	if err := tt.Click("a.txt"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	open()
	if !tt.HasText(loading) || tt.HasText("New text") {
		t.Fatalf("the second click on the card is lost; texts=%q", tt.Texts())
	}
	answer()
	waitUntil(t, tt, "the file of the second click", func() bool { return tt.HasText("web/a.txt") && tt.HasText("New text") })

	// The answer is about the folder that the thread was in, and it has moved.
	answer = hold(nil)
	st.Threads[0].WorktreePath = "/w/web"
	st.OpenDiffs(tid, "/w/web/a.txt")
	st.Notify()
	advance(tt)
	n := len(bk.snapshotDiffs())
	st.Threads[0].WorktreePath = "/w"
	bk.mu.Lock()
	bk.diffFolder = ""
	bk.mu.Unlock()
	answer()
	waitUntil(t, tt, "the answer about the new folder", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("web/a.txt") })
	if tt.HasText("web/web/a.txt") {
		t.Errorf("the old answer went with the new folder; texts=%q", tt.Texts())
	}

	// Another scope ends the click's request, also if it can't be read.
	set := func(files ...protocol.DiffFile) {
		bk.mu.Lock()
		bk.diffFiles = files
		bk.mu.Unlock()
	}
	const gone = "This file isn't changed any more"
	files := bk.diffFiles
	// What a refresh from before the click brings is too old.
	answer = hold(nil)
	if err := tt.Click("Refresh diffs"); err != nil {
		t.Fatal(err)
	}
	advance(tt)
	set()
	open()
	answer()
	waitUntil(t, tt, "that the file is gone", func() bool { return tt.HasText(gone) })
	answer = hold(errors.New("git is stuck"))
	if err := tt.Click("Uncommitted"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("PR Preview"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText(gone) {
		t.Errorf("the other scope shows the old message; texts=%q", tt.Texts())
	}
	answer()
	waitUntil(t, tt, "the failure of the other scope", func() bool { return tt.HasText("Couldn’t load the changes") })
	if tt.HasText(gone) {
		t.Errorf("the other scope shows the old message once it failed; texts=%q", tt.Texts())
	}
	set(files...)
	hold(nil)()

	// A sleeping machine is asked once it is awake.
	open()
	waitUntil(t, tt, "the file again", func() bool { return tt.HasText("New text") })
	answer = hold(nil)
	if err := tt.Click("Refresh diffs"); err != nil {
		t.Fatal(err)
	}
	advance(tt)
	n = len(bk.snapshotDiffs())
	st.Threads[0].HostID = "box"
	st.Hosts = []protocol.Host{{ID: "box", Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxState: "stopped"}}}
	st.Touch(state.DomainData)
	open()
	if tt.HasText("New text") || len(bk.snapshotDiffs()) != n {
		t.Fatalf("on a sleeping machine: %q", tt.Texts())
	}
	answer() // of the refresh, which was before
	advance(tt)
	if !tt.HasText("Sleeping") || len(bk.snapshotDiffs()) != n {
		t.Fatalf("a sleeping machine was asked: %q", tt.Texts())
	}
	st.Hosts[0].Status, st.Hosts[0].Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	st.Touch(state.DomainData)
	st.Notify()
	waitUntil(t, tt, "the file on the woken machine", func() bool { return tt.HasText("a.txt") && tt.HasText("New text") })

	// Once awake, it is asked again though the call from before failed.
	answer = hold(errors.New("git is stuck"))
	if err := tt.Click("Refresh diffs"); err != nil {
		t.Fatal(err)
	}
	advance(tt)
	st.Hosts[0].Status, st.Hosts[0].Sandbox.SandboxState = protocol.HostStatusStopped, "stopped"
	st.Touch(state.DomainData)
	st.Notify()
	advance(tt)
	st.Hosts[0].Status, st.Hosts[0].Sandbox.SandboxState = protocol.HostStatusOnline, "running"
	st.Touch(state.DomainData)
	st.Notify()
	advance(tt)
	n = len(bk.snapshotDiffs())
	bk.mu.Lock()
	bk.diffErr = nil
	bk.mu.Unlock()
	answer()
	waitUntil(t, tt, "the next answer", func() bool { return len(bk.snapshotDiffs()) > n && tt.HasText("New text") })
	if tt.HasText("git is stuck") {
		t.Errorf("the failure from before is shown; texts=%q", tt.Texts())
	}
}

// The file that the chat opened stays the one asked for, also when it was the
// last change and others come after it.
func TestDiffFromTheChatOfTheLastChange(t *testing.T) {
	const tid, gone = "th-last", "This file isn't changed any more"
	bk := &diffReviewMockBackend{}
	st := state.NewAppState(bk)
	st.Threads = []protocol.Thread{{ID: tid, Title: "Diffs", WorktreePath: "/w"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	st.OpenDiffs(tid, "a.txt")
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, tid, tab, "side", true)
	}, 1200, 760)
	waitUntil(t, tt, "that the file is gone", func() bool { return tt.HasText(gone) })
	set := func(names ...string) {
		t.Helper()
		bk.mu.Lock()
		bk.diffFiles = nil
		for _, name := range names {
			bk.diffFiles = append(bk.diffFiles, protocol.DiffFile{Path: name, Status: "modified", Patch: revertPatch})
		}
		n := len(bk.diffCalls)
		bk.mu.Unlock()
		if err := tt.Click("Refresh diffs"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "the refresh", func() bool { return len(bk.snapshotDiffs()) > n })
		advance(tt)
	}
	set("b.txt")
	if !tt.HasText(gone) || !tt.HasText("b.txt") || tt.HasText("New text") {
		t.Fatalf("after another file has changed: %q", tt.Texts())
	}
	set("a.txt", "b.txt")
	if tt.HasText(gone) || !tt.HasText("New text") {
		t.Fatalf("after the file has changed again: %q", tt.Texts())
	}
	set()
	if !tt.HasText(gone) {
		t.Fatalf("after the last change is gone: %q", tt.Texts())
	}
	fail := func(err error) {
		bk.mu.Lock()
		bk.diffErr = err
		bk.mu.Unlock()
	}
	fail(state.ErrBackendUnavailable)
	st.OpenDiffs(tid, "a.txt")
	st.Notify()
	waitUntil(t, tt, "that nobody answered", func() bool { return tt.HasText("Couldn’t load the diff") })
	fail(nil)
	st.OpenDiffs(tid, "/srv/other/a.txt")
	st.Notify()
	waitUntil(t, tt, "that the file is outside", func() bool { return tt.HasText("This file isn’t among this thread’s changes.") })

	// Another scope is about all of it again.
	if err := tt.Click("Uncommitted"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	const clean = "Working tree is clean for the selected scope."
	for _, err := range []error{errors.New("git is stuck"), state.ErrBackendUnavailable} {
		// Without an answer, nothing says that there are no changes.
		fail(err)
		if err := tt.Click("PR Preview"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "that the other scope failed", func() bool {
			if tt.HasText(clean) {
				t.Fatalf("%v: it says that nothing changed; texts=%q", err, tt.Texts())
			}
			return tt.HasText("Couldn’t load the changes")
		})
		fail(nil)
		if err := tt.Click("Uncommitted"); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, tt, "the first scope", func() bool { return tt.HasText(clean) || tt.HasText("a.txt") })
	}
	if err := tt.Click("PR Preview"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, tt, "the other scope", func() bool { return tt.HasText("Working tree is clean for the selected scope.") })
}

func advance(tt *ui.Tester) {
	for range 5 {
		time.Sleep(10 * time.Millisecond)
		tt.Frame()
	}
}
