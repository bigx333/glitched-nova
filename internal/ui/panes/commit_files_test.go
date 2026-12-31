package panes_test

import (
	"slices"
	"testing"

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
	if p := submit(1); !slices.Equal(p.Paths, []string{"/srv/repo/app/a.go", "/srv/repo/new.go", "/srv/repo/old.go"}) || p.WorktreePath != "/srv/repo/app" {
		t.Errorf("the hub was asked for %+v", p)
	}

	open() // The next one takes all again.
	if p := submit(2); p.Paths != nil {
		t.Errorf("the hub was asked for %+v", p)
	}
	if want := []string{protocol.MethodGitCommitFiles, protocol.MethodGitCommit}; !slices.Equal(bk.commitBy, want) {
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
}
