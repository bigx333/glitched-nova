package server_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestServer_RiftWorktreesSettingAndDaemonInfo(t *testing.T) {
	t.Parallel()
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

// hideSystemRift keeps a rift CLI on this machine from satisfying resolution.
func hideSystemRift(t *testing.T) {
	t.Helper()
	for _, p := range []string{"/opt/homebrew/bin/rift", "/usr/local/bin/rift"} {
		if _, err := os.Stat(p); err == nil {
			t.Skipf("system rift at %s would satisfy resolution", p)
		}
	}
	t.Setenv("HOME", t.TempDir())
	var keep []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if _, err := os.Stat(filepath.Join(dir, "rift")); err != nil {
			keep = append(keep, dir)
		}
	}
	t.Setenv("PATH", strings.Join(keep, string(os.PathListSeparator)))
}

// fakeRiftReleaseServer serves a latest release with a linux/amd64 rift tarball
// and a matching SHA256SUMS.
func fakeRiftReleaseServer(t *testing.T) *httptest.Server {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	body := []byte("#!/bin/sh\nexit 0\n")
	if err := tw.WriteHeader(&tar.Header{Name: "rift", Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	_, _ = tw.Write(body)
	_ = tw.Close()
	_ = gz.Close()
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	asset := "rift-v1.0.0-x86_64-unknown-linux-gnu.tar.gz"

	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/anomalyco/rift/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v1.0.0",
			"assets": []map[string]string{
				{"name": asset, "browser_download_url": srv.URL + "/dl/archive"},
				{"name": "SHA256SUMS", "browser_download_url": srv.URL + "/dl/sums"},
			},
		})
	})
	mux.HandleFunc("/dl/archive", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("/dl/sums", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), asset)
	})
	srv = httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func startRiftInstallServer(t *testing.T, installer *git.RiftInstaller) (*server.Server, *git.WorktreeManager, string) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	wtMgr := git.NewWorktreeManager(git.NewRunner(), dataDir, "")
	wtMgr.SetRiftInstaller(installer)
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
	t.Cleanup(func() { _ = srv.Shutdown(ctx) })
	return srv, wtMgr, dataDir
}

func TestServer_WorktreeInstallRiftFlipsDaemonInfo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake release ships a unix rift binary")
	}
	hideSystemRift(t)
	ctx := context.Background()
	rel := fakeRiftReleaseServer(t)
	srv, _, dataDir := startRiftInstallServer(t, &git.RiftInstaller{
		APIBase:    rel.URL,
		GOOS:       "linux",
		GOARCH:     "amd64",
		HTTPClient: rel.Client(),
		Verify:     func(context.Context, string) error { return nil },
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	before, err := cli.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo: %v", err)
	}
	if before.RiftAvailable {
		t.Fatal("expected RiftAvailable=false before install")
	}

	res, err := cli.WorktreeInstallRift(ctx, protocol.WorktreeInstallRiftParams{})
	if err != nil {
		t.Fatalf("WorktreeInstallRift: %v", err)
	}
	want := filepath.Join(dataDir, "bin", "rift")
	if !res.Installed || res.AlreadyExists || res.Version != "v1.0.0" || res.BinaryPath != want || res.Method != "github-release" {
		t.Fatalf("unexpected result %+v", res)
	}

	after, err := cli.DaemonInfo(ctx)
	if err != nil {
		t.Fatalf("DaemonInfo after install: %v", err)
	}
	if !after.RiftAvailable {
		t.Fatal("expected RiftAvailable=true after install")
	}
}

func TestServer_WorktreeInstallRiftUnsupportedPlatform(t *testing.T) {
	hideSystemRift(t)
	srv, _, _ := startRiftInstallServer(t, &git.RiftInstaller{GOOS: "linux", GOARCH: "arm64"})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	_, err := cli.WorktreeInstallRift(context.Background(), protocol.WorktreeInstallRiftParams{})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeUnsupported {
		t.Fatalf("err = %v, want RPC code %q", err, protocol.ErrCodeUnsupported)
	}
	if !strings.Contains(rpcErr.Message, "npm install -g rift-snapshot") {
		t.Fatalf("message = %q, want manual command", rpcErr.Message)
	}
}
