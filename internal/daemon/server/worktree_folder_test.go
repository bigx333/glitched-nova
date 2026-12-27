package server_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// The hub looks at a worktree folder before it saves it, and a switch that
// comes later doesn't fail for one that is stored already (150).
func TestWorktreeFolderIsRefusedBeforeItIsSaved(t *testing.T) {
	ctx := context.Background()
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", DisableCLIUpdateChecker: true, SkipLock: true, SkipWriteFiles: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(ctx) })
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	save := func(patch map[string]any) error {
		raw, _ := json.Marshal(patch)
		_, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: raw})
		return err
	}
	if err := save(map[string]any{"worktreeFolder": "trees", "keepAwake": true}); err == nil || !strings.Contains(err.Error(), "full path") {
		t.Fatalf("a bad folder: %v", err)
	}
	if prefs, _ := cli.SettingsGet(ctx); prefs.WorktreeFolder != "" {
		t.Fatalf("it is saved as %q", prefs.WorktreeFolder)
	}
	dir := filepath.Join(t.TempDir(), "trees")
	if err := save(map[string]any{"worktreeFolder": dir}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
	_ = os.RemoveAll(dir)
	if err := os.WriteFile(dir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := save(map[string]any{"worktreeFolder": dir, "keepAwake": false}); err != nil {
		t.Errorf("another switch: %v", err)
	}
}
