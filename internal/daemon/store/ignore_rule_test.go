package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// At no moment may git show .nova as untracked.
func TestIgnoreRuleIsNeverUntracked(t *testing.T) {
	work := t.TempDir()
	status := func(when string) {
		t.Helper()
		out, err := exec.Command("git", "-C", work, "status", "--porcelain", "--untracked-files=all").CombinedOutput()
		if err != nil || len(out) != 0 {
			t.Errorf("git status %s = %q, %v", when, out, err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(work, ".nova", "drive"), 0o700); err != nil {
		t.Fatal(err)
	}
	nova, err := os.OpenRoot(filepath.Join(work, ".nova"))
	if err != nil {
		t.Fatal(err)
	}
	defer nova.Close()
	status("with empty folders")
	tmp, err := stageIgnoreRule(nova)
	if err != nil {
		t.Fatal(err)
	}
	status("before the rule is in place")
	if err := nova.Remove(tmp); err != nil {
		t.Fatal(err)
	}
	if err := WriteIgnoreRule(nova, "drive"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".nova", "drive", "notes.md"), []byte("n"), 0o600); err != nil {
		t.Fatal(err)
	}
	status("with the rule in place")
	if _, err := os.Lstat(filepath.Join(work, ".nova", ".git")); !os.IsNotExist(err) {
		t.Errorf("the folder for the new file is left: %v", err)
	}
}

func TestIgnoreRuleOfThreadsAtOnce(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "drive"), 0o700); err != nil {
		t.Fatal(err)
	}
	nova, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer nova.Close()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				if err := WriteIgnoreRule(nova, "drive"); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if got, err := os.ReadFile(filepath.Join(dir, "drive", ".gitignore")); err != nil || string(got) != "*\n" {
		t.Errorf("rule = %q, %v", got, err)
	}
}
