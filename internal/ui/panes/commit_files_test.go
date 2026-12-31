package panes_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// A commit takes the files that are ticked: all of them at first, and never one
// that was left out.
func TestCommitTakesTheChosenFiles(t *testing.T) {
	bk := &diffReviewMockBackend{commitSHA: "a1b2c3d4e5f6", diffTop: "/srv/repo", diffFolder: "app", diffFiles: []protocol.DiffFile{
		{Path: "app/a.go", Status: "modified"}, {Path: "secret.env", Status: "added"}, {Path: "new.go", OldPath: "old.go", Status: "renamed"},
	}}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{{ID: "p", HostID: "h", RootPath: "/srv/repo"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p", HostID: "h", WorktreePath: "/srv/repo/app"}}
	mgr := panes.NewManager()
	defer mgr.Close()
	tab := state.PaneTab{ID: "tab-diffs", Kind: state.PaneDiffs, Title: "Diffs", Closable: true}
	tt := ui.NewTester(func() {
		theme.ApplySystemTheme(theme.Overrides{})
		mgr.RenderPane(st, "t", tab, "side", true)
	}, 1200, 760)
	t.Cleanup(tt.Close)
	click := func(what string) {
		t.Helper()
		if err := tt.Click(what); err != nil {
			t.Fatalf("%v; texts=%q", err, tt.Texts())
		}
		tt.Frame()
	}
	open := func() {
		t.Helper()
		waitUntil(t, tt, "the strip to close", func() bool { return !tt.HasText("Commit & Push") })
		click("Commit")
		waitUntil(t, tt, "the files", func() bool { return tt.HasText("All 3 files") })
		click("Commit message")
		tt.Type("some")
	}
	submit := func(n int) protocol.GitCommitParams {
		t.Helper()
		click("Submit commit")
		waitUntil(t, tt, "the commit", func() bool { return len(bk.snapshotCommits()) == n })
		return bk.snapshotCommits()[n-1]
	}

	open()
	tt.Resize(340, 760) // a narrow pane
	tt.Frame()
	for _, name := range []string{"Commit all files", "app/a.go", "secret.env", "new.go"} {
		if a, ok := tt.AccessByRole(ui.RoleCheckBox, name); !ok || !tt.Checked(name) || a.Bounds.X < 0 || a.Bounds.X+a.Bounds.W > 340 {
			t.Errorf("%s: %+v, there %v, ticked %v", name, a.Bounds, ok, tt.Checked(name))
		}
	}
	tt.Resize(1200, 760)
	click("secret.env")
	if !tt.HasText("2 of 3 files") || tt.Checked("Commit all files") {
		t.Errorf("texts=%q", tt.Texts())
	}
	if p := submit(1); !slices.Equal(p.Paths, []string{"app/a.go", "new.go"}) || !slices.Equal(p.Deleted, []string{"old.go"}) || p.WorktreePath != "/srv/repo/app" {
		t.Errorf("the hub was asked for %+v", p)
	}

	open() // The next one takes all again.
	if p := submit(2); !slices.Equal(p.Paths, []string{"app/a.go", "secret.env", "new.go"}) || !slices.Equal(p.Deleted, []string{"old.go"}) {
		t.Errorf("the hub was asked for %+v", p)
	}
	if want := []string{protocol.MethodGitCommitFiles, protocol.MethodGitCommitFiles}; !slices.Equal(bk.commitBy, want) {
		t.Errorf("asked by %q, want %q", bk.commitBy, want)
	}

	open()
	click("Commit all files")
	if !tt.HasText("0 of 3 files") {
		t.Errorf("texts=%q", tt.Texts())
	}
	_ = tt.Click("Submit commit")
	tt.Frame()
	if n := len(bk.snapshotCommits()); n != 2 {
		t.Fatalf("%d commits with nothing chosen", n)
	}

	// An older hub would commit everything, so it isn't asked to.
	click("app/a.go")
	bk.mu.Lock()
	bk.oldHub = true
	bk.mu.Unlock()
	click("Submit commit")
	waitUntil(t, tt, "the refusal", func() bool {
		return slices.ContainsFunc(tt.Texts(), func(s string) bool {
			return s == "the Nova on that machine is too old to commit only some files. Update it, or choose all files"
		})
	})
	if n := len(bk.snapshotCommits()); n != 2 || !tt.HasText("1 of 3 files") {
		t.Errorf("%d commits; texts=%q", n, tt.Texts())
	}
	click("Commit all files")
	if p := submit(3); p.Paths != nil || p.Deleted != nil || bk.commitBy[2] != protocol.MethodGitCommit {
		t.Errorf("an older hub was asked by %q for %+v", bk.commitBy[2], p)
	}
}

// What was left out stays so when the changes are read again, and a new file at the
// old name of a renamed one is a choice of its own.
func TestFilesLeftOutOfACommitStayOut(t *testing.T) {
	bk := &diffReviewMockBackend{commitSHA: "a1b2c3d4e5f6", diffTop: "/srv/repo"}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{{ID: "p", HostID: "h", RootPath: "/srv/repo"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p", HostID: "h", WorktreePath: "/srv/repo"}}
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(t.Context())) }
	var ch *panes.Changes
	tt := ui.NewTester(func() {
		if ch == nil {
			ch = panes.NewChanges()
		}
	}, 100, 100)
	t.Cleanup(tt.Close)
	secret := protocol.DiffFile{Path: "secret.env", Status: "modified"}
	moved := protocol.DiffFile{Path: "new.go", OldPath: "old.go", Status: "renamed"}
	ch.CommitMsg.Set("some")
	if ch.CanCommit() {
		t.Error("a commit is offered before the files are known")
	}
	load := func(files ...protocol.DiffFile) {
		bk.diffFiles = files
		ch.Load(st, run, "t")
	}
	load(moved, secret, protocol.DiffFile{Path: "old.go", Status: "added"})
	if !ch.CanCommit() {
		t.Error("no commit is offered")
	}
	ch.SetCommits("secret.env", false)
	ch.SetCommits("old.go", false)
	load(moved)
	ch.Commit(st, run, "t", false, func() {})
	if p := bk.snapshotCommits(); len(p) != 1 || bk.commitBy[0] != protocol.MethodGitCommitFiles || !slices.Equal(p[0].Paths, []string{"new.go"}) || p[0].Deleted != nil {
		t.Fatalf("with the others gone the hub was asked for %+v", p)
	}
	load(moved, secret, protocol.DiffFile{Path: "old.go", Status: "added"})
	ch.CommitMsg.Set("some")
	ch.SetCommits("secret.env", false)
	ch.SetCommits("old.go", false)
	load(moved)
	load(moved, secret, protocol.DiffFile{Path: "old.go", Status: "added"})
	ch.Commit(st, run, "t", false, func() {})
	if p := bk.snapshotCommits(); len(p) != 2 || !slices.Equal(p[1].Paths, []string{"new.go"}) || p[1].Deleted != nil {
		t.Fatalf("the hub was asked for %+v", p)
	}
}

// Without a list of the files nothing is committed, not with Enter either, and the
// form says why.
func TestNoCommitWithoutTheFiles(t *testing.T) {
	bk := &diffReviewMockBackend{commitSHA: "a1b2c3d4e5f6"}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{{ID: "p", HostID: "h", RootPath: "/srv/repo"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p", HostID: "h", WorktreePath: "/srv/repo"}}
	fail := errors.New("no")
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) {
		if err := work(t.Context()); fail == nil {
			done(err)
			return
		}
		done(fail)
	}
	var ch *panes.Changes
	tt := ui.NewTester(func() {
		if ch == nil {
			ch = panes.NewChanges()
		}
	}, 100, 100)
	t.Cleanup(tt.Close)
	ch.CommitMsg.Set("some")
	refused := func(want string) {
		t.Helper()
		ch.Commit(st, run, "t", false, func() {})
		if got := ch.ActionErr.Peek(); ch.CanCommit() || got != want || len(bk.snapshotCommits()) > 0 {
			t.Errorf("can commit %v, said %q, want %q; %d commits", ch.CanCommit(), got, want, len(bk.snapshotCommits()))
		}
	}
	refused("Reading the changed files…")
	ch.LoadCommitFiles(st, run, "t")
	refused("The changed files couldn't be read. Refresh the changes and try again.")
	fail = nil
	ch.LoadCommitFiles(st, run, "t")
	refused("There are no changes to commit.")
	bk.diffFiles = []protocol.DiffFile{{Path: "gone.go", Status: "deleted"}, {Path: "a.go", Status: "modified"}}
	ch.Load(st, run, "t")
	ch.SetCommits("", false)
	refused("Choose at least one file.")
	ch.SetCommits("gone.go", true)
	ch.Commit(st, run, "t", false, func() {})
	if p := bk.snapshotCommits(); len(p) != 1 || p[0].Paths != nil || !slices.Equal(p[0].Deleted, []string{"gone.go"}) {
		t.Errorf("the hub was asked for %+v", p)
	}
}

// What appears while the form is open isn't in the commit, until the user chooses it
// or opens the form again.
func TestCommitLeavesOutLateFiles(t *testing.T) {
	a, late := protocol.DiffFile{Path: "a.go", Status: "modified"}, protocol.DiffFile{Path: "late.go", Status: "added"}
	link := []protocol.DiffFile{{Path: "link", Status: "deleted"}, {Path: "link", Status: "added"}} // as git shows a file that became one
	bk := &diffReviewMockBackend{commitSHA: "a1b2c3d4e5f6", diffFiles: append(link, a)}
	st := state.NewAppState(bk)
	st.Projects = []protocol.Project{{ID: "p", HostID: "h", RootPath: "/srv/repo"}}
	st.Threads = []protocol.Thread{{ID: "t", ProjectID: "p", HostID: "h", WorktreePath: "/srv/repo"}}
	run := func(_ time.Duration, work func(context.Context) error, done func(error)) { done(work(t.Context())) }
	var ch *panes.Changes
	tt := ui.NewTester(func() {
		if ch == nil {
			ch = panes.NewChanges()
		}
	}, 100, 100)
	t.Cleanup(tt.Close)
	commit := func(want ...string) {
		t.Helper()
		ch.CommitMsg.Set("some")
		ch.Commit(st, run, "t", false, func() {})
		if p := bk.snapshotCommits(); len(p) == 0 || !slices.Equal(p[len(p)-1].Paths, want) || p[len(p)-1].Deleted != nil {
			t.Errorf("the hub was asked for %+v, want %q", p, want)
		}
	}
	ch.Load(st, run, "t")
	ch.LoadCommitFiles(st, run, "t")
	bk.diffFiles = append(bk.diffFiles, late)
	ch.Load(st, run, "t")
	if got := ch.CommitCount(); got != "2 of 3 files" {
		t.Errorf("the form says %q", got)
	}
	commit("link", "a.go")

	ch.LoadCommitFiles(st, run, "t")
	bk.diffFiles = []protocol.DiffFile{a, {Path: "late.go", OldPath: "old.go", Status: "renamed"}}
	ch.Load(st, run, "t") // It takes a deletion with it now.
	commit("a.go")
	bk.diffFiles = []protocol.DiffFile{a, late}
	ch.Load(st, run, "t")
	ch.LoadCommitFiles(st, run, "t")
	bk.diffFiles = []protocol.DiffFile{{Path: "a.go", Status: "deleted"}, late}
	ch.Load(st, run, "t")
	commit("late.go")
}
