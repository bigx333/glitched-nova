package server

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
)

// A hub from before this feature relays accounts but knows no login path.
func TestSandboxTellsAnOldHubFromAMissingOne(t *testing.T) {
	pool := func() *accountpool.Service {
		st, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		svc, err := accountpool.NewService(accountpool.ServiceOptions{Store: st, DataDir: t.TempDir(), DisableUsagePolling: true})
		if err != nil {
			t.Fatal(err)
		}
		return svc
	}
	hub, s := pool(), &Server{pool: pool()}
	if r := s.askHubGitHub(t.Context(), 0, sandboxgithub.RelayLoginPath); r.Access.State != protocol.GitHubAccessDisconnected {
		t.Errorf("without a hub: %+v", r.Access)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	near, far := net.Pipe()
	attached := make(chan struct{})
	go func() { _ = hub.ServeRelay(ctx, near, "sbx", func() { close(attached) }) }()
	go func() {
		if adm, err := s.pool.AdmitRelay(ctx, accountpool.RelayHub{}); err == nil {
			_ = s.pool.AttachRelay(ctx, far, adm)
		}
	}()
	select {
	case <-attached:
	case <-time.After(5 * time.Second):
		t.Fatal("no relay")
	}
	r := s.askHubGitHub(t.Context(), time.Second, sandboxgithub.RelayLoginPath)
	if r.Access.State != protocol.GitHubAccessUnsupported || r.Access.Fix != "Update the Nova daemon on the hub." || r.Token != "" {
		t.Errorf("old hub: %+v", r.Access)
	}
	if !strings.Contains(r.Access.Message, "connected as this machine's hub since ") || !strings.Contains(r.Access.Message, "another novad may be running with a copy") {
		t.Errorf("it doesn't say who the hub is: %q", r.Access.Message)
	}
}
