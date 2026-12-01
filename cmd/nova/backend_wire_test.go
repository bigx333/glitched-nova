//go:build !android && !ios

package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

type stubCLILookup struct {
	version string
}

func (l stubCLILookup) Latest(context.Context, cliupdate.Source) (string, error) {
	return l.version, nil
}

type stubCLIAdapter struct {
	id         string
	binaryPath string
	version    string
}

func (a *stubCLIAdapter) DriverID() string { return a.id }
func (a *stubCLIAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true}
}
func (a *stubCLIAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{
		ID:            a.id,
		Name:          cliupdate.Name(a.id),
		BinaryPath:    a.binaryPath,
		Version:       a.version,
		Available:     true,
		Authenticated: true,
		Capabilities:  a.Capabilities(),
	}, nil
}
func (a *stubCLIAdapter) Models(context.Context) ([]protocol.ModelInfo, error) { return nil, nil }
func (a *stubCLIAdapter) StartSession(context.Context, provider.SessionRequest, *provider.TurnControl) (provider.Session, error) {
	return nil, state.ErrBackendUnavailable
}

func TestClientBackendStageABWiring(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Create a dummy native-installed claude binary path for cliupdate.Detect.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("eval temp dir: %v", err)
	}
	t.Setenv("HOME", home)
	claudeReal := filepath.Join(home, ".local", "share", "claude", "versions", "1.0.0")
	if err := os.MkdirAll(filepath.Dir(claudeReal), 0o755); err != nil {
		t.Fatalf("mkdir fake real bin: %v", err)
	}
	if err := os.WriteFile(claudeReal, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write fake real bin: %v", err)
	}
	fakeBin := filepath.Join(home, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(fakeBin), 0o755); err != nil {
		t.Fatalf("mkdir fake bin dir: %v", err)
	}
	if err := os.Symlink(claudeReal, fakeBin); err != nil {
		t.Fatalf("symlink fake bin: %v", err)
	}

	mock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"done"},
		Outcome:    "settled",
	})
	claudeStub := &stubCLIAdapter{
		id:         "claude",
		binaryPath: fakeBin,
		version:    "1.0.0",
	}

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(mock, claudeStub),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	checker := cliupdate.NewChecker(stubCLILookup{version: "2.5.0"}, "")
	srv.SetCLIChecker(checker)

	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})

	bootstrapCfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	cli, err := client.New(client.Options{StaticConfig: &bootstrapCfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("cli.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })

	backend := newClientBackend(cli)
	backend.cliUpdateInitialDelay = 20 * time.Millisecond
	var queue uiQueue
	backend.SetDispatcher(queue.Post)

	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	if err := backend.Hydrate(ctx, st); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}
	queue.Drain()

	// 1. Verify Speed, Disposition, SnoozedUntil, ClearSnooze flow through CreateThread/UpdateThread/SendMessage.
	th, err := backend.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Speed & Triage Thread",
		ProviderID: "mock",
		ModelID:    "mock-model",
		Speed:      protocol.ModelSpeedFast,
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if th.Speed != protocol.ModelSpeedFast {
		t.Fatalf("CreateThread Speed = %q, want %q", th.Speed, protocol.ModelSpeedFast)
	}

	snoozeUntil := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	dispSnoozed := protocol.DispositionSnoozed
	speedUltra := protocol.ModelSpeedUltrafast
	updated, err := backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:           th.ID,
		Speed:        &speedUltra,
		Disposition:  &dispSnoozed,
		SnoozedUntil: &snoozeUntil,
	})
	if err != nil {
		t.Fatalf("UpdateThread snooze: %v", err)
	}
	if updated.Speed != protocol.ModelSpeedUltrafast || updated.Disposition != protocol.DispositionSnoozed || updated.SnoozedUntil == nil {
		t.Fatalf("UpdateThread did not preserve Speed/Disposition/SnoozedUntil: %+v", updated)
	}

	dispOpen := protocol.DispositionOpen
	unsnoozed, err := backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
		ID:          th.ID,
		Disposition: &dispOpen,
		ClearSnooze: true,
	})
	if err != nil {
		t.Fatalf("UpdateThread clearSnooze: %v", err)
	}
	if unsnoozed.Disposition != protocol.DispositionOpen || unsnoozed.SnoozedUntil != nil {
		t.Fatalf("UpdateThread ClearSnooze did not clear SnoozedUntil: %+v", unsnoozed)
	}

	if _, err := backend.SendMessage(ctx, protocol.MessageSendParams{
		ThreadID:   th.ID,
		Text:       "hello fast",
		ProviderID: "mock",
		ModelID:    "mock-model",
		Speed:      protocol.ModelSpeedFast,
	}); err != nil {
		t.Fatalf("SendMessage with Speed: %v", err)
	}

	// 2. Verify CheckCLIUpdates and SkillCheckUpdates/SkillUpdate methods work through state.Backend.
	cliRes, err := backend.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{Force: true})
	if err != nil {
		t.Fatalf("CheckCLIUpdates: %v", err)
	}
	if len(cliRes.Updates) == 0 || !cliRes.Updates[0].Available || cliRes.Updates[0].Latest != "2.5.0" {
		t.Fatalf("unexpected CheckCLIUpdates result: %+v", cliRes)
	}

	if _, err := backend.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{}); err != nil {
		t.Fatalf("SkillCheckUpdates: %v", err)
	}
	if _, err := backend.SkillUpdate(ctx, protocol.SkillUpdateParams{}); err != nil {
		t.Fatalf("SkillUpdate: %v", err)
	}

	// 3. Verify RunEventStream triggers initial async CheckCLIUpdates AND forwards EventCLIUpdatesAvailable deltas!
	streamCtx, streamCancel := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		_ = backend.RunEventStream(streamCtx, st, st.Sound)
	}()

	// Wait for the initial async CheckCLIUpdates to populate st.CLIUpdates quietly (without auto-opening popup).
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		queue.Drain()
		if st.HasUndismissedCLIUpdates() && len(st.OutdatedCLIUpdates()) == 1 && st.CLIUpdates[0].Latest == "2.5.0" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st.ShowCLIUpdatePopup || !st.HasUndismissedCLIUpdates() || len(st.OutdatedCLIUpdates()) != 1 {
		t.Fatalf("expected initial async CheckCLIUpdates to populate undismissed CLIUpdates without auto-opening popup; popup=%v undismissed=%v updates=%+v",
			st.ShowCLIUpdatePopup, st.HasUndismissedCLIUpdates(), st.CLIUpdates)
	}

	// Dismiss current updates, then publish a newer EventCLIUpdatesAvailable delta from daemon Engine.
	st.DismissCLIUpdatePopup()
	if st.ShowCLIUpdatePopup || st.HasUndismissedCLIUpdates() {
		t.Fatal("expected updates dismissed")
	}

	pushed := protocol.ProviderCheckUpdatesResult{
		Updates: []protocol.CLIUpdateStatus{
			{HostID: "remote-1", HostName: "vps", Provider: "claude", Installed: "1.0.0", Latest: "3.0.0", Available: true},
		},
	}
	raw, _ := json.Marshal(pushed)
	srv.Engine().PublishRealtime(protocol.RealtimeEvent{
		Type: protocol.RealtimeDelta,
		Delta: &protocol.DeltaEvent{
			Kind:       protocol.EventCLIUpdatesAvailable,
			Timestamp:  time.Now().UTC(),
			Payload:    raw,
			CLIUpdates: &pushed,
		},
	})

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		queue.Drain()
		if st.HasUndismissedCLIUpdates() && len(st.CLIUpdates) == 1 && st.CLIUpdates[0].Latest == "3.0.0" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st.ShowCLIUpdatePopup || !st.HasUndismissedCLIUpdates() || len(st.CLIUpdates) != 1 || st.CLIUpdates[0].Latest != "3.0.0" {
		t.Fatalf("expected EventCLIUpdatesAvailable WS delta to apply undismissed CLIUpdates without auto-opening popup; popup=%v undismissed=%v updates=%+v",
			st.ShowCLIUpdatePopup, st.HasUndismissedCLIUpdates(), st.CLIUpdates)
	}

	streamCancel()
	<-streamDone

	// 4. Verify initial async CheckCLIUpdates is skipped when CheckCLIUpdates preference is false.
	stDisabled := state.NewAppState(backend)
	disabled := false
	stDisabled.Preferences.CheckCLIUpdates = &disabled
	var qDisabled uiQueue
	backend.SetDispatcher(qDisabled.Post)

	streamCtx2, streamCancel2 := context.WithCancel(ctx)
	streamDone2 := make(chan struct{})
	go func() {
		defer close(streamDone2)
		_ = backend.RunEventStream(streamCtx2, stDisabled, stDisabled.Sound)
	}()
	for i := 0; i < 10; i++ {
		qDisabled.Drain()
		time.Sleep(15 * time.Millisecond)
	}
	streamCancel2()
	<-streamDone2
	qDisabled.Drain()

	if len(stDisabled.CLIUpdates) != 0 || stDisabled.ShowCLIUpdatePopup {
		t.Fatalf("expected initial CLI update check skipped when preference disabled, got popup=%v updates=%+v", stDisabled.ShowCLIUpdatePopup, stDisabled.CLIUpdates)
	}
}

func TestDesktopProviderCacheStartupAndHydrateWithoutLoading(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Start a real novad server with a stub provider that returns a fresh model.
	daemonDataDir := t.TempDir()
	claudeAdapter := &stubCLIAdapter{
		id:         "claude",
		binaryPath: "/usr/local/bin/claude",
		version:    "2.0.0",
	}
	srv, err := server.New(server.Config{
		DataDir:    daemonDataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(claudeAdapter),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv.Shutdown(shutCtx)
	})

	// Seed desktop client cache BEFORE startup so Frame 1 renders cached models immediately.
	clientDataDir := t.TempDir()
	cachePath := filepath.Join(clientDataDir, client.ClientModelsCacheFileName)
	cachedLocal := []protocol.ProviderInfo{
		{
			ID:           "claude",
			Name:         "Claude Code",
			Available:    true,
			DefaultModel: "claude-sonnet-4-6",
			Models: []protocol.ModelInfo{
				{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Sonnet 4.6", Enabled: true},
			},
		},
	}
	if err := client.SaveProviderCache(cachePath, client.LocalHubID, cachedLocal); err != nil {
		t.Fatalf("SaveProviderCache: %v", err)
	}

	paths, err := lifecycle.ResolvePaths(lifecycle.PathConfig{DataDir: clientDataDir, EphemeralPort: true})
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}

	backend := newClientBackend(nil)
	backend.SetProviderCachePath(cachePath)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)

	var (
		mu             sync.Mutex
		sawLoadingTrue bool
	)
	backend.SetDispatcher(func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		fn()
		if st.ProvidersLoading {
			sawLoadingTrue = true
		}
	})

	bootCfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
		Token:           srv.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	hubMgr := newHubManager(hubManagerOptions{
		Backend: backend,
		State:   st,
		Paths:   paths,
		BuildID: "test-cache",
		LocalBootstrapOverride: func(context.Context) (protocol.BootstrapConfig, error) {
			return bootCfg, nil
		},
	})
	t.Cleanup(func() { hubMgr.Close(false) })

	// 1. LoadInitialProfiles synchronously populates st.Providers from disk cache before network connects.
	hubMgr.LoadInitialProfiles()
	mu.Lock()
	if !st.ProvidersLoaded || st.ProvidersLoading || len(st.Models) != 1 || st.Models[0].ID != "claude-sonnet-4-6" {
		mu.Unlock()
		t.Fatalf("expected cached local providers before network, loaded=%v loading=%v models=%+v",
			st.ProvidersLoaded, st.ProvidersLoading, st.Models)
	}
	mu.Unlock()

	// 2. HubManager.Start connects & hydrates live without ever setting ProvidersLoading = true.
	if err := hubMgr.Start(ctx, nil); err != nil {
		t.Fatalf("hubMgr.Start: %v", err)
	}
	mu.Lock()
	if sawLoadingTrue {
		mu.Unlock()
		t.Fatal("expected ProvidersLoading to remain false throughout startup & hydration")
	}
	mu.Unlock()

	// 3. Verify fresh daemon providers were saved to client-models-cache.json.
	persisted, ok := client.LoadProviderCache(cachePath, client.LocalHubID)
	if !ok || len(persisted) == 0 || persisted[0].ID != "claude" || persisted[0].Version != "2.0.0" {
		t.Fatalf("expected refreshed daemon provider saved to client cache, got (%+v, %v)", persisted, ok)
	}
}
