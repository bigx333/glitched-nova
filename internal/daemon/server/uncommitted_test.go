package server_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A thread shows as many changed lines as its Diffs, also those that its last
// turn didn't make, and those of the user.
func TestThreadCountsWhatDiffsShows(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	other := newAgentAccessEnvOn(t, e.srv).thread(t, protocol.PermissionFullAccess)
	th, neighbor := e.thread(t, protocol.PermissionFullAccess), e.thread(t, protocol.PermissionFullAccess)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	stat := func(id string) protocol.DiffStat {
		t.Helper()
		got, err := e.user.ThreadGet(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.DiffStat == nil {
			return protocol.DiffStat{}
		}
		return *got.DiffStat
	}
	want := func(when string, added int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for stat(th.ID).Additions != added || stat(neighbor.ID).Additions != added {
			if time.Now().After(deadline) {
				t.Fatalf("%s: the thread has %+v and its neighbor %+v, want %d added", when, stat(th.ID), stat(neighbor.ID), added)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	turn := func() {
		t.Helper()
		before, err := e.user.GitTurns(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Hello"}); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if now, err := e.user.GitTurns(ctx, th.ID); err == nil && len(now.Turns) > len(before.Turns) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the turn left no snapshot")
			}
		}
	}

	write("new.txt", "one\ntwo\nthree\n")
	turn()
	want("after the turn with the change", 3)
	turn()
	want("after a turn without edits", 3)

	if _, err := e.user.FSWrite(ctx, protocol.FSWriteParams{RootPath: th.WorktreePath, RelPath: "mine.txt", Content: "four\n"}); err != nil {
		t.Fatal(err)
	}
	want("after the user saved a file in Nova", 4)

	write("new.txt", "one\ntwo\n")
	if err := e.user.Call(ctx, protocol.MethodGitDiff, protocol.GitDiffParams{ThreadID: th.ID, WorktreePath: th.WorktreePath, Recount: true}, nil); err != nil {
		t.Fatal(err)
	}
	want("counted again", 3)

	write("new.txt", "one\n")
	diff, err := e.user.GitDiff(ctx, protocol.GitDiffParams{ThreadID: th.ID, WorktreePath: th.WorktreePath})
	if err != nil {
		t.Fatal(err)
	}
	want("after Diffs loaded", 2)
	if diff.DiffStat != stat(th.ID) {
		t.Errorf("Diffs shows %+v, the thread %+v", diff.DiffStat, stat(th.ID))
	}
	if _, err := e.user.GitDiff(ctx, protocol.GitDiffParams{ThreadID: th.ID, WorktreePath: th.WorktreePath, Path: "mine.txt"}); err != nil {
		t.Fatal(err)
	}
	want("after the diff of one file", 2)

	if _, err := e.user.GitCommit(ctx, protocol.GitCommitParams{ThreadID: th.ID, WorktreePath: th.WorktreePath, Message: "all", AuthorName: "T", AuthorEmail: "t@example.com"}); err != nil {
		t.Fatal(err)
	}
	want("after the commit", 0)
	if got := stat(other.ID); got != (protocol.DiffStat{}) {
		t.Errorf("a thread of another folder has %+v", got)
	}
}
