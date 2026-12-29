package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// While the rule is written, git doesn't show the folder as untracked.
func TestIgnoreRuleIsNotUntracked(t *testing.T) {
	work := t.TempDir()
	status := func(when string) {
		t.Helper()
		for _, mode := range []string{"normal", "all"} {
			out, err := exec.Command("git", "-C", work, "status", "--porcelain", "--untracked-files="+mode).CombinedOutput()
			if err != nil || len(out) != 0 {
				t.Errorf("git status (%s) %s = %q, %v", mode, when, out, err)
			}
		}
		if out, err := exec.Command("git", "-C", work, "add", "--all", "--dry-run").CombinedOutput(); err != nil || len(out) != 0 {
			t.Errorf("git add %s = %q, %v", when, out, err)
		}
	}
	if out, err := exec.Command("git", "init", "-q", work).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	folder := filepath.Join(work, ".nova", "drive")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	// Settings of the machine don't hide the folder already.
	plain := filepath.Join(folder, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", work, "status", "--porcelain").CombinedOutput(); err != nil || string(out) != "?? .nova/\n" {
		t.Fatalf("git status with a file and no rule = %q, %v", out, err)
	}
	if err := os.Remove(plain); err != nil {
		t.Fatal(err)
	}
	status("of an empty folder")
	tmp, err := stageIgnoreRule(dir)
	if err != nil {
		t.Fatal(err)
	}
	status("before the rule is in place")
	if err := tmp.publish(); err != nil {
		t.Fatal(err)
	}
	status("before the rest is removed")
	tmp.remove()
	if err := os.WriteFile(filepath.Join(folder, "notes.md"), []byte("n"), 0o600); err != nil {
		t.Fatal(err)
	}
	status("with a file in the folder")
}

func TestIgnoreRuleOfThreadsAtOnce(t *testing.T) {
	folder := t.TempDir()
	dir, err := os.OpenRoot(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if err := WriteIgnoreRule(dir); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if got, err := os.ReadFile(filepath.Join(folder, ".gitignore")); err != nil || string(got) != ignoreRule {
		t.Errorf("rule = %q, %v", got, err)
	}
	if left, err := os.ReadDir(folder); err != nil || len(left) != 1 {
		t.Errorf("left in the folder: %v, %v", left, err)
	}
}
