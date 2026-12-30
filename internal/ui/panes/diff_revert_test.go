package panes_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const revertPatch = "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1,3 +1,3 @@\n-one\n+ONE\n two\n-three\n+THREE\n"

// Revert asks, has the hub change the file, and can be undone (294).
func TestRevertInTheDiff(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []protocol.GitRevertParams
		fail  error
		diffs int
	)
	st, _, tt := newPane(t, state.PaneTab{ID: "d", Kind: state.PaneDiffs}, protocol.Thread{ID: "t", WorktreePath: "/w", Status: protocol.ThreadStatusWorking},
		func(method string, params any) (any, error) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case protocol.MethodGitDiff:
				diffs++
				return protocol.GitDiffResult{Files: []protocol.DiffFile{{Path: "a.txt", Status: "modified", Patch: revertPatch, Additions: 2, Deletions: 2}}}, nil
			case protocol.MethodGitRevert:
				calls = append(calls, params.(protocol.GitRevertParams))
				return protocol.GitRevertResult{Undo: "u1"}, fail
			}
			return nil, nil
		})
	seen := func() ([]protocol.GitRevertParams, int) {
		mu.Lock()
		defer mu.Unlock()
		return append([]protocol.GitRevertParams(nil), calls...), diffs
	}
	waitUntil(t, tt, "the diff", func() bool { return tt.HasText("a.txt") })
	// The button is on the change under the pointer: go down the pane to the second.
	var found *ui.AccessInfo
	for y := float32(60); y < 400 && found == nil; y += 4 {
		tt.MoveTo(ui.Point{X: 700, Y: y})
		tt.Frame()
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleButton && a.Name == "Revert this change" && a.Bounds.Center().Y > 130 {
				found = &a
			}
		}
	}
	if found == nil {
		t.Fatalf("no Revert on a change: %q", tt.Texts())
	}
	tt.ClickAt(found.Bounds.Center())
	tt.Frame()
	if st.Modal == nil || !strings.Contains(st.Modal.Body, "1 line goes and 1 line comes back") || !strings.Contains(st.Modal.Body, "still working") {
		t.Fatalf("it asks %+v", st.Modal)
	}
	if got, _ := seen(); len(got) != 0 {
		t.Fatal("it didn't wait for the answer")
	}
	_, before := seen()
	st.Modal.OnConfirm()
	waitUntil(t, tt, "the toast", func() bool { return len(st.Toasts) == 1 })
	sum := sha256.Sum256([]byte(revertPatch))
	got, _ := seen()
	if len(got) != 1 || got[0].Path != "a.txt" || got[0].PatchSHA != hex.EncodeToString(sum[:]) || got[0].WorktreePath != "/w" {
		t.Fatalf("the hub is asked %+v", got)
	}
	waitUntil(t, tt, "the diff again", func() bool { _, n := seen(); return n > before })
	if st.Toasts[0].ActionLabel != "Undo" {
		t.Fatalf("the toast is %+v", st.Toasts[0])
	}
	mu.Lock()
	fail = protocol.NewRPCError(protocol.ErrCodeConflict, "moved", false)
	mu.Unlock()
	undo := st.Toasts[0].OnAction
	undo()
	waitUntil(t, tt, "why it isn't undone", func() bool { return st.Toasts[len(st.Toasts)-1].Title == "File has changed" })
	if got, _ := seen(); len(got) != 2 || got[1].Undo != "u1" || got[1].PatchSHA != "" {
		t.Errorf("undo asks %+v", got)
	}

	// Undo may still be on the screen when the user has gone to another hub.
	time.Sleep(50 * time.Millisecond) // The diff is loaded again after the answer.
	tt.Frame()
	st.ResetForHubSwitch()
	_, before = seen()
	undo()
	if last := st.Toasts[len(st.Toasts)-1]; last.Title != "Undo failed" {
		t.Errorf("on another hub, Undo says %+v", last)
	}
	time.Sleep(50 * time.Millisecond)
	if got, n := seen(); len(got) != 2 || n != before {
		t.Errorf("the other hub is asked %+v, and for %d diffs", got[2:], n-before)
	}
}
