//go:build !android && !ios

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

// Threads from the phone each get a worktree of their own, also when they
// start with the same words. Where Git can't make one, they still start.
func TestPhoneThreadsGetTheirOwnWorktree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repo, empty, plain := filepath.Join(base, "repo"), filepath.Join(base, "empty"), filepath.Join(base, "plain")
	git("init", "-b", "trunk", repo)
	git("-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "init")
	git("init", "-b", "main", empty)
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}

	hub := startMockDaemon(t)
	backend := newClientBackend(dialDaemon(t, hub, strings.TrimPrefix(hub.URL(), "http://")))
	backend.cliUpdateInitialDelay = -1
	var queue uiQueue
	backend.SetDispatcher(queue.Post)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatal(err)
	}
	queue.Drain()

	projects, seen := map[string]protocol.Project{}, map[string]bool{}
	start := func(root, note string) protocol.Thread {
		t.Helper()
		proj, ok := projects[root]
		if !ok {
			var err error
			if proj, err = backend.CreateProject(ctx, protocol.ProjectCreateParams{Name: filepath.Base(root), RootPath: root}); err != nil {
				t.Fatal(err)
			}
			st.UpsertProject(proj)
			projects[root] = proj
		}
		sh := mobile.NewShell()
		sh.ComposingNew = true
		sh.DraftProviderID, sh.DraftModelID = "mock", "mock-sonnet"
		sh.DraftProjectID, sh.DraftText = proj.ID, "Say hello"
		sh.Sync()
		tt := ui.NewTester(func() { mobile.RootView(st, sh) }, 390, 844)
		wait := func(what string, done func() bool) {
			t.Helper()
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				queue.Drain()
				st.Notify()
				tt.Frame()
				if done() {
					return
				}
			}
			t.Fatalf("no %s: %q", what, tt.Texts())
		}
		wait(note, func() bool { return tt.HasText(note) })
		if err := tt.Click("Send message"); err != nil {
			t.Fatal(err)
		}
		var th protocol.Thread
		wait("thread", func() bool {
			res, err := backend.ListThreads(ctx, protocol.ThreadListParams{})
			for _, got := range res.Threads {
				if err == nil && !seen[got.ID] {
					th = got
				}
			}
			return th.ID != ""
		})
		seen[th.ID] = true
		return th
	}

	first, second := start(repo, "New worktree · Ask for approval"), start(repo, "New worktree · Ask for approval")
	for _, th := range []protocol.Thread{first, second} {
		if th.WorktreeMode != "worktree" || th.WorktreePath == "" || th.WorktreePath == repo {
			t.Errorf("a thread works in %q (%s)", th.WorktreePath, th.WorktreeMode)
		}
	}
	if first.WorktreePath == second.WorktreePath {
		t.Errorf("both threads work in %s", first.WorktreePath)
	}
	for _, root := range []string{empty, plain} {
		if th := start(root, "Current checkout · Ask for approval"); th.WorktreeMode != "checkout" || th.WorktreePath != root {
			t.Errorf("the thread of %s works in %q (%s)", root, th.WorktreePath, th.WorktreeMode)
		}
	}
}
