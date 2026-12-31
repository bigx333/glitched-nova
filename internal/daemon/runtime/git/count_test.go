package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"glitched-nova/internal/protocol"
)

// The count of a thread is that of its Diffs, whatever the files are.
func TestCountUncommittedIsThatOfDiffs(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := NewRunner()
	check := func(when string, want protocol.DiffStat) {
		t.Helper()
		diff, err := r.DiffUncommitted(t.Context(), dir, "")
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.CountUncommitted(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if diff.DiffStat != want || got != want {
			t.Errorf("%s: Diffs shows %+v and the count is %+v, want %+v", when, diff.DiffStat, got, want)
		}
	}
	run("init", "-q")
	write("a.sql", "-- one\n")
	run("add", "a.sql")
	write("a.sql", "-- one\n++ two\n")
	write("new.txt", "x\ny\n")
	check("before the first commit, partly staged", protocol.DiffStat{FilesChanged: 2, Additions: 3})
	run("add", "-A")
	run("commit", "-qm", "first")
	check("clean", protocol.DiffStat{})
	write("a.sql", "++ three\n")
	run("mv", "new.txt", "moved.txt")
	write("bin", "\x00\x01")
	check("comments deleted, a move and a binary file", protocol.DiffStat{FilesChanged: 3, Additions: 1, Deletions: 2})
}
