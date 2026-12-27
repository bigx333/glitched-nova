package diffpatch

import (
	"strings"
	"testing"
)

const whole = "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1,4 +1,4 @@ func\n one\n-two\n+TWO\n three\n four\n@@ -20,3 +20,4 @@\n x\n+new\n y\n z\n"

// Wherever a patch is cut off, what came of its hunks shows.
func TestParseCutOffPatch(t *testing.T) {
	first := strings.Index(whole, "\n one") + 1
	for n := first + 4; n <= len(whole); n++ {
		files, err := Parse(whole[:n])
		if err != nil || len(files) != 1 || len(files[0].Hunks) == 0 {
			t.Fatalf("cut at %d (%q): %v, %d files", n, whole[max(0, n-12):n], err, len(files))
		}
		shown := 0
		for _, h := range files[0].Hunks {
			shown += len(h.Lines)
		}
		came := 0
		for _, l := range strings.Split(strings.TrimSuffix(whole[first:n], "\n"), "\n") {
			if !strings.HasPrefix(l, "@") {
				came++
			}
		}
		if shown != came {
			t.Errorf("cut at %d: %d lines show, %d came", n, shown, came)
		}
	}
}

func TestParseWholePatchAsItIs(t *testing.T) {
	files, err := Parse(whole)
	if err != nil || len(files) != 1 || len(files[0].Hunks) != 2 || files[0].Hunks[0].OldLines != 4 || files[0].Hunks[1].NewLines != 4 {
		t.Fatalf("%v, %+v", err, files)
	}
	if _, err := Parse("no patch"); err == nil {
		if files, _ := Parse("no patch"); len(files) != 0 {
			t.Error("a text is taken for a patch")
		}
	}
}
