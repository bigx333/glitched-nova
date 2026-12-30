package server_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// A checkout records its branch on the thread that asked, unless that thread has
// moved to another folder while git ran.
func TestServer_CheckoutRecordsBranchOnlyWhereTheThreadIs(t *testing.T) {
	ctx := context.Background()
	runGit := func(dir string, args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	repoOn := func(branch string) string {
		t.Helper()
		dir := t.TempDir()
		runGit(dir, "init", "-q", "-b", branch)
		runGit(dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first")
		return dir
	}
	repo, elsewhere := repoOn("main"), repoOn("other-place")

	srv, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", BuildID: "test-build-1",
		Registry: provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title: "Checkout", ProviderID: "mock", WorktreeMode: "existing_worktree", WorktreePath: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	checkout := func(path, branch string) error {
		return cli.Call(ctx, protocol.MethodGitCheckout, protocol.GitCheckoutParams{
			ThreadID: th.ID, WorktreePath: path, Branch: branch, Create: true,
		}, nil)
	}
	want := func(when, path, branch string) {
		t.Helper()
		got, err := cli.ThreadGet(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.WorktreePath != path || got.Branch != branch || got.WorktreeMode != "existing_worktree" {
			t.Errorf("%s, the thread is in %q on %q (%s), want %q on %q", when, got.WorktreePath, got.Branch, got.WorktreeMode, path, branch)
		}
	}

	if err := checkout("", "one"); err != nil {
		t.Fatal(err)
	}
	want("after a checkout", repo, "one")

	// The same folder by another name.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	if err := checkout(link, "two"); err != nil {
		t.Fatal(err)
	}
	want("after a checkout through a link", repo, "two")

	sub := filepath.Join(repo, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkout(sub, "two-and-a-half"); err != nil {
		t.Fatal(err)
	}
	want("after a checkout from a folder inside", repo, "two-and-a-half")

	// The hook holds the checkout until the thread has moved.
	flags := t.TempDir()
	started, moved := filepath.Join(flags, "started"), filepath.Join(flags, "moved")
	runGit(repo, "config", "core.hooksPath", filepath.Join(repo, ".git", "hooks"))
	hook := "#!/bin/sh\n: > '" + started + "'\ni=0\nwhile [ ! -e '" + moved + "' ] && [ $i -lt 300 ]; do sleep 0.1; i=$((i+1)); done\n[ -e '" + moved + "' ]\n"
	if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-checkout"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- checkout("", "three") }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the checkout didn't start")
		}
	}
	if _, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, WorktreePath: &elsewhere}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want("after moving during a checkout", elsewhere, "other-place")
}
