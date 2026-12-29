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
func novadSource(t *testing.T) (repo, first, second, cache string) {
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
	return repo, first, second, filepath.Join(home, ".glitched-nova", "bin")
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

func wantNovad(t *testing.T, text string) (path string) {
	t.Helper()
	path, err := BuildOrCacheLinuxNovad(context.Background(), "", "", "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Contains(data, []byte(text)) {
		t.Errorf("%s isn't the build with %q: %v", path, text, err)
	}
	return path
}

// The cache may hold a novad from before the hub was updated, and the source may
// be of any version. A VM gets the hub's.
func TestCachedNovadIsOfTheHubsVersion(t *testing.T) {
	repo, first, second, cache := novadSource(t)
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "novad-linux-amd64"), []byte("from an older hub"), 0o755); err != nil {
		t.Fatal(err)
	}
	setHubCommit(t, second)
	path := wantNovad(t, "text of the second")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	clear(novadBuiltHere) // As after a restart.
	if again := wantNovad(t, "text of the second"); again != path {
		t.Errorf("novad = %s, then %s", path, again)
	}
	if after, err := os.Stat(path); err != nil || !os.SameFile(before, after) {
		t.Errorf("the right one was built again: %v", err)
	}

	// Another hub that shares the cache, with a source that has moved on.
	writeSource(t, repo, "text being written")
	setHubCommit(t, first)
	if other := wantNovad(t, "text of the first"); other == path {
		t.Errorf("two versions have the same file %s", path)
	}
	if out, err := exec.Command("git", "-C", repo, "worktree", "list").Output(); err != nil || strings.Count(string(out), "\n") != 1 {
		t.Errorf("worktrees left behind: %s, %v", out, err)
	}

	// A hub that doesn't know its commit takes the source as it is, once.
	setHubCommit(t, "")
	wantNovad(t, "text being written")
	writeSource(t, repo, "text for the next hub")
	wantNovad(t, "text being written")
	clear(novadBuiltHere)
	wantNovad(t, "text for the next hub")
}

func TestNoNovadOfTheHubsVersion(t *testing.T) {
	repo, first, _, _ := novadSource(t)
	setHubCommit(t, first)
	wantNovad(t, "text of the first")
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
}
