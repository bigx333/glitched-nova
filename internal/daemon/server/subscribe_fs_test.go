package server_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// Watching a folder tells the names of its files, so the daemon's private
// folders must be as closed to it as they are to fs.list.
func TestSubscribeFSRefusesPrivateFolders(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	secrets := filepath.Join(dataDir, "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(secrets, link); err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	for _, root := range []string{dataDir, secrets, link} {
		stream, err := cli.SubscribeFS(ctx, protocol.SubscribeFSParams{RootPath: root})
		if err == nil {
			var ev protocol.RealtimeEvent
			_, err = stream.NextContext(ctx, &ev)
			_ = stream.Cancel()
		}
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
			t.Errorf("subscribe.fs of %q = %v, want forbidden", root, err)
		}
	}
}
