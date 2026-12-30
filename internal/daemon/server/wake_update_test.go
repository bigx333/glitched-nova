package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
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
	silent atomic.Bool // its novad does not answer
	hubDir string
}

func (a *wakingAdapter) Start(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	a.during()
	return a.mockSandboxAdapter.Start(ctx, creds, id)
}

func (a *wakingAdapter) Endpoint(ctx context.Context, creds map[string]string, id string, port int) (sandbox.EndpointInfo, error) {
	ep, err := a.mockSandboxAdapter.Endpoint(ctx, creds, id, port)
	if a.silent.Load() {
		ep.HTTPURL, ep.WSURL = "http://127.0.0.1:1", "ws://127.0.0.1:1/ws"
	}
	return ep, err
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

// Only setting novad up makes a setup unnecessary. This wake does not, so the
// next one has to try again if novad does not answer.
func TestWakeWithoutSetupStillNeedsOne(t *testing.T) {
	hub, cli, adapter, made := stoppedSandbox(t)
	adapter.during = func() {
		if _, err := hub.Store().ChangeHost(t.Context(), made.Host.ID, func(h *protocol.Host) (func() error, error) {
			h.Sandbox.NeedsBootstrap = true
			return nil, nil
		}); err != nil {
			t.Error(err)
		}
		adapter.silent.Store(true)
	}
	if _, err := cli.HostConnect(t.Context(), made.Host.ID); err == nil {
		t.Fatal("connected to a novad that does not answer")
	}
	h, err := cli.HostGet(t.Context(), protocol.HostGetParams{ID: made.Host.ID})
	if err != nil || !h.Sandbox.NeedsBootstrap || h.Sandbox.SandboxState != sandbox.StateRunning {
		t.Errorf("after the wake: %+v, %v", h.Sandbox, err)
	}
}

// The hub manages the token of its sandbox, so nobody else sets it. What the
// provider wants sent along stays saved with it, also when the sandbox wakes.
func TestSandboxTokenAndHeadersAreSavedApart(t *testing.T) {
	_, cli, adapter, made := stoppedSandbox(t)
	token := "made-up"
	saved := func() (e struct {
		Token        string
		ExtraHeaders map[string]string
	}) {
		raw, err := os.ReadFile(filepath.Join(adapter.hubDir, "host-secrets.json"))
		if err != nil {
			t.Fatal(err)
		}
		all := map[string]json.RawMessage{}
		if err := errors.Join(json.Unmarshal(raw, &all), json.Unmarshal(all[made.Host.ID], &e)); err != nil {
			t.Fatal(err)
		}
		return e
	}
	before := saved()
	if len(before.ExtraHeaders) == 0 {
		t.Fatal("the provider has no headers")
	}
	adapter.during = func() {
		mine := map[string]string{"X-Mine": "new"}
		if _, err := cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: made.Host.ID, Token: &token, ExtraHeaders: mine}); err == nil {
			t.Error("took a token for a sandbox of the hub")
		}
		if _, err := cli.HostUpdate(t.Context(), protocol.HostUpdateParams{ID: made.Host.ID, ExtraHeaders: mine}); err != nil {
			t.Error(err)
		}
		if e := saved(); e.Token != before.Token || !maps.Equal(e.ExtraHeaders, before.ExtraHeaders) {
			t.Errorf("after the update: token kept %t, headers %v", e.Token == before.Token, slices.Sorted(maps.Keys(e.ExtraHeaders)))
		}
	}
	if _, err := cli.HostConnect(t.Context(), made.Host.ID); err != nil {
		t.Error(err)
	}
	if e := saved(); e.Token != before.Token || !maps.Equal(e.ExtraHeaders, before.ExtraHeaders) {
		t.Errorf("after the wake: token kept %t, headers %v", e.Token == before.Token, slices.Sorted(maps.Keys(e.ExtraHeaders)))
	}
}

func stoppedSandbox(t *testing.T) (*server.Server, *client.Client, *wakingAdapter, *protocol.SandboxCreateResult) {
	t.Helper()
	box := startTestServer(t)
	adapter := &wakingAdapter{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderDocker, box)}
	dir := t.TempDir()
	adapter.hubDir = dir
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
