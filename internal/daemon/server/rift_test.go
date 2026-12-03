package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestServer_RiftWorktreesSettingAndDaemonInfo(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	fakeRift := filepath.Join(t.TempDir(), "rift")
	if err := os.WriteFile(fakeRift, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	wtMgr := git.NewWorktreeManager(git.NewRunner(), dataDir, "")
	wtMgr.SetRiftBinary(fakeRift)

	srv, err := server.New(server.Config{
		DataDir:                 dataDir,
		ListenAddr:              "127.0.0.1:0",
		Worktrees:               wtMgr,
		DisableCLIUpdateChecker: true,
		SkipLock:                true,
		SkipWriteFiles:          true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// DaemonInfo reports RiftAvailable=true when rift binary is resolvable.
	info, err := cli.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo: %v", err)
	}
	if !info.RiftAvailable {
		t.Fatalf("expected DaemonInfo.RiftAvailable=true, got %+v", info)
	}

	// Default UseRiftWorktrees is false.
	if wtMgr.UseRift() {
		t.Fatal("expected initial WorktreeManager.UseRift() == false")
	}

	// Live settings update enables UseRift on WorktreeManager immediately.
	prefs, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"useRiftWorktrees":true}`),
	})
	if err != nil {
		t.Fatalf("SettingsUpdate(true): %v", err)
	}
	if !prefs.UseRiftWorktrees || !wtMgr.UseRift() {
		t.Fatalf("expected UseRiftWorktrees=true live, prefs=%v wtMgr=%v", prefs.UseRiftWorktrees, wtMgr.UseRift())
	}

	// Shut down and restart with a fresh WorktreeManager to verify Start restores UseRiftWorktrees from store.
	_ = cli.Close()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("srv.Shutdown: %v", err)
	}

	wtMgr2 := git.NewWorktreeManager(git.NewRunner(), dataDir, "")
	wtMgr2.SetRiftBinary(filepath.Join(t.TempDir(), "missing-rift"))

	srv2, err := server.New(server.Config{
		DataDir:                 dataDir,
		ListenAddr:              "127.0.0.1:0",
		Worktrees:               wtMgr2,
		DisableCLIUpdateChecker: true,
		SkipLock:                true,
		SkipWriteFiles:          true,
	})
	if err != nil {
		t.Fatalf("server.New (restart): %v", err)
	}
	if err := srv2.Start(ctx); err != nil {
		t.Fatalf("srv2.Start: %v", err)
	}
	defer func() { _ = srv2.Shutdown(ctx) }()

	if !wtMgr2.UseRift() {
		t.Fatal("expected restarted Server.Start to restore UseRiftWorktrees=true on WorktreeManager")
	}

	cli2 := newConnectedClient(t, srv2, srv2.Tokens().Full, protocol.ScopeFull)

	info2, err := cli2.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo (restart): %v", err)
	}
	if info2.RiftAvailable {
		t.Fatalf("expected DaemonInfo.RiftAvailable=false with missing binary, got %+v", info2)
	}

	// Toggling back to false persists and updates WorktreeManager live.
	offPrefs, err := cli2.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"useRiftWorktrees":false}`),
	})
	if err != nil {
		t.Fatalf("SettingsUpdate(false): %v", err)
	}
	if offPrefs.UseRiftWorktrees || wtMgr2.UseRift() {
		t.Fatalf("expected UseRiftWorktrees=false after toggle off, prefs=%v wtMgr=%v", offPrefs.UseRiftWorktrees, wtMgr2.UseRift())
	}
}
