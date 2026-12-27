package server_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// The hub takes a change back for the user, not for an agent (294).
func TestGitRevertChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	e := newAgentAccessEnv(t)
	file := filepath.Join(e.repo, "note.txt")
	if err := os.WriteFile(file, []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var diff protocol.GitDiffResult
	if err := e.user.Call(ctx, protocol.MethodGitDiff, protocol.GitDiffParams{WorktreePath: e.repo}, &diff); err != nil {
		t.Fatal(err)
	}
	p := protocol.GitRevertParams{WorktreePath: e.repo, Path: "note.txt"}
	for _, f := range diff.Files {
		if f.Path == "note.txt" {
			p.PatchSHA = git.PatchDigest(f.Patch)
		}
	}
	th := e.thread(t, protocol.PermissionSupervised)
	p.ThreadID, p.WorktreePath = th.ID, ""
	sub, err := e.user.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatal(err)
	}
	var res protocol.GitRevertResult
	wantForbidden(t, "an agent", newAgentClient(t, e.srv, e.thread(t, protocol.PermissionFullAccess).ID).Call(ctx, protocol.MethodGitRevert, p, &res))
	if err := e.user.Call(ctx, protocol.MethodGitRevert, p, &res); err != nil {
		t.Fatal(err)
	}
	// Everybody hears of it under the name that the thread has for its folder.
	want, _ := e.user.ThreadGet(ctx, th.ID)
	for told := false; !told; {
		var ev protocol.RealtimeEvent
		if ok, err := sub.NextContext(ctx, &ev); err != nil || !ok {
			t.Fatalf("nobody is told: %v", err)
		}
		if ev.Delta != nil && ev.Delta.GitChange != nil {
			if told = true; ev.Delta.GitChange.WorktreePath != want.WorktreePath {
				t.Errorf("told of %q, the thread has %q", ev.Delta.GitChange.WorktreePath, want.WorktreePath)
			}
		}
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("the file is there still: %v", err)
	}
	if err := e.user.Call(ctx, protocol.MethodGitRevert, protocol.GitRevertParams{WorktreePath: e.repo, Undo: res.Undo}, &res); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(file); string(raw) != "new\n" {
		t.Errorf("undone, it is %q", raw)
	}
}
