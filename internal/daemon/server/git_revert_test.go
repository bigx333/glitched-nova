package server_test

import (
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/protocol"
)

// The hub takes a change back for the user, not for an agent (294).
func TestGitRevertChange(t *testing.T) {
	ctx := t.Context()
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
	var res protocol.GitRevertResult
	wantForbidden(t, "an agent", newAgentClient(t, e.srv, e.thread(t, protocol.PermissionFullAccess).ID).Call(ctx, protocol.MethodGitRevert, p, &res))
	if err := e.user.Call(ctx, protocol.MethodGitRevert, p, &res); err != nil {
		t.Fatal(err)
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
