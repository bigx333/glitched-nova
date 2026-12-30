package server_test

import (
	"context"
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// wakingAdapter calls during while it starts a sandbox.
type wakingAdapter struct {
	*mockSandboxAdapter
	during func()
}

func (a *wakingAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	a.during()
	return a.mockSandboxAdapter.Start(ctx, creds, id)
}

// A wake takes a while. What the user changes meanwhile stays, except for the
// address, which the provider decides.
func TestWakeKeepsChangesMadeMeanwhile(t *testing.T) {
	_, cli, adapter, made := stoppedSandbox(t)
	name, at := "New name", "http://127.0.0.1:1"
	adapter.during = func() {
		if _, err := cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: made.Host.ID, Name: &name, HTTPURL: &at, ExtraHeaders: map[string]string{"X-Mine": "new"}}); err != nil {
			t.Error(err)
		}
	}
	if _, err := cli.HostConnect(t.Context(), made.Host.ID); err != nil {
		t.Fatal(err)
	}
	h, err := cli.HostGet(t.Context(), protocol.HostGetParams{ID: made.Host.ID})
	if err != nil {
		t.Fatal(err)
	}
	if h.Name != name || h.ExtraHeaders["X-Mine"] != "new" {
		t.Errorf("the wake undid the update: %s, %d headers", h.Name, len(h.ExtraHeaders))
	}
	if h.HTTPURL == at || h.Sandbox.SandboxState != sandbox.StateRunning || h.Status != protocol.HostStatusOnline {
		t.Errorf("the wake is not in the record: %s, %s, %s", h.HTTPURL, h.Sandbox.SandboxState, h.Status)
	}
}

// The sandbox and its record disappear during the wake, so there is nothing left
// to record the deletion for.
func TestWakeOfARemovedSandboxFails(t *testing.T) {
	hub, cli, adapter, made := stoppedSandbox(t)
	adapter.during = func() {
		adapter.mu.Lock()
		delete(adapter.sandboxes, made.Sandbox.ID)
		adapter.mu.Unlock()
		if err := hub.Store().DeleteHost(t.Context(), made.Host.ID); err != nil {
			t.Error(err)
		}
	}
	if _, err := cli.HostConnect(t.Context(), made.Host.ID); err == nil {
		t.Error("connected to a sandbox that is gone")
	}
	if h, err := cli.HostGet(t.Context(), protocol.HostGetParams{ID: made.Host.ID}); err == nil {
		t.Errorf("the wake brought the record back: %+v", h)
	}
}

func stoppedSandbox(t *testing.T) (*server.Server, *client.Client, *wakingAdapter, *protocol.SandboxCreateResult) {
	t.Helper()
	box := startTestServer(t)
	adapter := &wakingAdapter{mockSandboxAdapter: newMockSandboxAdapter(protocol.SandboxProviderDocker, box)}
	dir := t.TempDir()
	secrets := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	hub := startGitEnvServer(t, server.Config{DataDir: dir, Sandboxes: sandbox.NewRegistry(secrets, adapter), SkipSandboxBootstrap: true})
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	if _, err := cli.SandboxSetCredentials(t.Context(), protocol.SandboxSetCredentialsParams{ProviderID: protocol.SandboxProviderDocker, APIKey: "docker_mock_wake_1234"}); err != nil {
		t.Fatal(err)
	}
	made, err := cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "box"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.SandboxStop(t.Context(), protocol.SandboxActionParams{SandboxID: made.Sandbox.ID}); err != nil {
		t.Fatal(err)
	}
	return hub, cli, adapter, made
}
