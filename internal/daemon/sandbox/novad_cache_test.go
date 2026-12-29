package sandbox

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// novadSource is a stand-in for the source of Nova with two commits. The cache
// of the hub is empty, and nothing else on this computer is found.
func novadSource(t *testing.T) (repo, first, second, cached string) {
	t.Helper()
	run := func(dir, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v: %s", name, args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	t.Setenv("GOCACHE", run("", "go", "env", "GOCACHE")) // Before HOME changes.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("NOVA_LINUX_NOVAD_BIN", "")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))

	repo = t.TempDir()
	t.Setenv("NOVA_REPO_DIR", repo)
	t.Chdir(repo)
	if err := os.MkdirAll(filepath.Join(repo, "cmd", "novad"), 0o755); err != nil {
		t.Fatal(err)
	}
	commit := func(text string) string {
		writeSource(t, repo, text)
		if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module nova\n\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		run(repo, "git", "add", "-A")
		run(repo, "git", "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", text)
		return run(repo, "git", "rev-parse", "HEAD")
	}
	run(repo, "git", "init", "-q")
	first, second = commit("text of the first"), commit("text of the second")
	return repo, first, second, filepath.Join(home, ".glitched-nova", "bin", "novad-linux-amd64")
}

func writeSource(t *testing.T, repo, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "cmd", "novad", "main.go"), []byte("package main\n\nfunc main() { println(\""+text+"\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setHubCommit(t *testing.T, commit string) {
	old := hubCommit
	hubCommit = func() string { return commit }
	t.Cleanup(func() { hubCommit = old })
}

func wantNovad(t *testing.T, path, text string) {
	t.Helper()
	got, err := BuildOrCacheLinuxNovad(context.Background(), "", "", "amd64")
	if err != nil || got != path {
		t.Fatalf("novad = %q, %v; want %q", got, err, path)
	}
	if data, err := os.ReadFile(got); err != nil || !bytes.Contains(data, []byte(text)) {
		t.Errorf("%s isn't the build with %q: %v", got, text, err)
	}
}

// The cache may hold a novad from before the hub was updated, and the source may
// be of any version. A VM gets the hub's.
func TestCachedNovadIsOfTheHubsVersion(t *testing.T) {
	repo, first, second, cached := novadSource(t)
	setHubCommit(t, second)
	wantNovad(t, cached, "text of the second")
	before, err := os.Stat(cached)
	if err != nil {
		t.Fatal(err)
	}
	wantNovad(t, cached, "text of the second")
	if after, err := os.Stat(cached); err != nil || !os.SameFile(before, after) {
		t.Errorf("the right one was built again: %v", err)
	}

	// Another version of the hub, with a source that has moved on.
	writeSource(t, repo, "text being written")
	setHubCommit(t, first)
	wantNovad(t, cached, "text of the first")
	if out, err := exec.Command("git", "-C", repo, "worktree", "list").Output(); err != nil || strings.Count(string(out), "\n") != 1 {
		t.Errorf("worktrees left behind: %s, %v", out, err)
	}

	// A hub that doesn't know its commit takes the source as it is, once.
	setHubCommit(t, "")
	delete(novadBuiltHere, cached) // As after a restart.
	wantNovad(t, cached, "text being written")
	writeSource(t, repo, "text for the next hub")
	wantNovad(t, cached, "text being written")
}

func TestNoNovadOfTheHubsVersion(t *testing.T) {
	repo, first, _, cached := novadSource(t)
	setHubCommit(t, first)
	wantNovad(t, cached, "text of the first")
	setHubCommit(t, strings.Repeat("ab", 20)) // Newer than the source.
	refused := func(name string) {
		t.Helper()
		got, err := BuildOrCacheLinuxNovad(context.Background(), "", "", "amd64")
		if err == nil || !strings.Contains(err.Error(), "set NOVA_LINUX_NOVAD_BIN to it") || !strings.Contains(err.Error(), "abab") {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	refused("commit not in the source")
	if err := os.RemoveAll(filepath.Join(repo, "cmd")); err != nil {
		t.Fatal(err)
	}
	refused("no source")

	chosen := filepath.Join(t.TempDir(), "chosen")
	if err := os.WriteFile(chosen, []byte("chosen by the user"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_LINUX_NOVAD_BIN", chosen)
	wantNovad(t, chosen, "chosen by the user")
}
