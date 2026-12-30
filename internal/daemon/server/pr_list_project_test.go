package server_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// pr.list for a project the store cannot load must fail, not run gh in the
// daemon's own directory (listing some other repo's PRs, or failing with
// "not a git repository", which clients treat as permanent).
func TestPRListUnknownProjectFailsWithoutRunningGH(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ran := filepath.Join(t.TempDir(), "gh-ran")
	gh := filepath.Join(t.TempDir(), "gh")
	testscript.Write(t, gh, "#!/bin/sh\ntouch '"+ran+"'\necho '[]'\n")
	srv, err := server.New(server.Config{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		SkipLock:       true,
		SkipWriteFiles: true,
		Pulls:          git.NewPullsClient(git.NewRunner(), git.WithGHBinary(gh)),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	_, err = cli.PRList(ctx, protocol.PRListParams{ProjectID: "proj-missing"})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeNotFound {
		t.Fatalf("pr.list for an unknown project: err = %v, want not_found", err)
	}
	if _, statErr := os.Stat(ran); statErr == nil {
		t.Fatal("gh ran without the project's repository path")
	}

	gone := filepath.Join(t.TempDir(), "gone")
	_, err = cli.PRList(ctx, protocol.PRListParams{RepoPath: gone})
	if err == nil || !strings.Contains(err.Error(), protocol.ProjectFolderMissing+": "+gone) {
		t.Fatalf("pr.list for a missing folder: err = %v", err)
	}
	if _, statErr := os.Stat(ran); statErr == nil {
		t.Fatal("gh ran for a missing folder")
	}

	cloudProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:    "Cloud Only",
		RepoURL: "https://github.com/acme/cloud-only",
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	_, err = cli.PRList(ctx, protocol.PRListParams{ProjectID: cloudProj.ID})
	rpcErr = nil
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeUnavailable || rpcErr.Retryable {
		t.Fatalf("pr.list for cloud-only project (empty RootPath): err = %v, want non-retryable unavailable", err)
	}
	if _, statErr := os.Stat(ran); statErr == nil {
		t.Fatal("gh ran for a cloud-only project with empty RootPath")
	}
}
