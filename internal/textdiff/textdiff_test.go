package textdiff

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHunks(t *testing.T) {
	got, added, deleted := Hunks([]Span{{OldLine: 10, NewLine: 12, Old: "a\nb\nc\nd\ne\n", New: "a\nb\nc\nd\nE"}})
	want := "@@ -11,4 +13,4 @@\n b\n c\n d\n-e\n+E\n\\ No newline at end of file\n"
	if got != want || added != 1 || deleted != 1 {
		t.Errorf("got +%d -%d\n%s\nwant\n%s", added, deleted, got, want)
	}
	if got, _, _ := Hunks([]Span{{OldLine: 1, NewLine: 1, Old: "a\n", New: "a\n"}}); got != "" {
		t.Errorf("equal texts have %q", got)
	}
	if got, _, _ := Hunks([]Span{{OldLine: 1, NewLine: 1, New: "a\n"}}); got != "@@ -0,0 +1,1 @@\n+a\n" {
		t.Errorf("a new file has %q", got)
	}
}

// Git makes the new text of the old one with the patch, and counts as many lines.
func TestHunksApply(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	text := func(n int) []string {
		var ls []string
		for range n {
			ls = append(ls, string(rune('a'+r.IntN(6)))+"\n")
		}
		return ls
	}
	for i := range 60 {
		old := text(1 + r.IntN(60))
		edited := append([]string(nil), old...)
		for range 1 + r.IntN(6) {
			at := r.IntN(len(edited) + 1)
			edited = append(edited[:at:at], append(text(r.IntN(3)), edited[min(len(edited), at+r.IntN(3)):]...)...)
		}
		before, after := strings.Join(old, ""), strings.Join(edited, "")
		if i%3 == 0 {
			after = strings.TrimSuffix(after, "\n")
		}
		patch, _, _ := Hunks([]Span{{OldLine: 1, NewLine: 1, Old: before, New: after}})
		if patch == "" || after == "" {
			continue
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "f"), []byte(before), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("git", "apply", "-")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader("--- a/f\n+++ b/f\n"+patch)
		out, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(filepath.Join(dir, "f"))
		if err != nil || string(got) != after {
			t.Fatalf("%v %s\nold %q\nnew %q\ngot %q\n%s", err, out, before, after, got, patch)
		}
	}
}

// Texts with nothing in common take no more than a moment.
func TestHunksOfTooManyEdits(t *testing.T) {
	old, new := strings.Repeat("a\nb\n", 20000), strings.Repeat("c\nd\n", 20000)
	if _, added, deleted := Hunks([]Span{{OldLine: 1, NewLine: 1, Old: old, New: new}}); added != 40000 || deleted != 40000 {
		t.Errorf("got +%d -%d", added, deleted)
	}
}
