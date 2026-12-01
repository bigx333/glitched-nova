package main

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestClientBackendProviderCacheHydratesWithoutLoading(t *testing.T) {
	dataDir := t.TempDir()
	cachePath := filepath.Join(dataDir, client.ClientModelsCacheFileName)

	localCached := []protocol.ProviderInfo{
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
	vpsCached := []protocol.ProviderInfo{
		{
			ID:           "codex",
			Name:         "Codex",
			Available:    true,
			DefaultModel: "gpt-5.4",
			Models: []protocol.ModelInfo{
				{ID: "gpt-5.4", ProviderID: "codex", Name: "GPT-5.4", Enabled: true},
			},
		},
	}
	if err := client.SaveProviderCache(cachePath, client.LocalHubID, localCached); err != nil {
		t.Fatalf("SaveProviderCache(local): %v", err)
	}
	if err := client.SaveProviderCache(cachePath, "hub-vps-1", vpsCached); err != nil {
		t.Fatalf("SaveProviderCache(vps): %v", err)
	}

	srv := startMockRemoteHubServer(t, "host-vps-cache-1", "NOVA-1111-2222", "tok-cache-secret")
	backend := newClientBackend(nil)
	backend.SetProviderCachePath(cachePath)

	var (
		mu             sync.Mutex
		sawLoadingTrue bool
	)
	st := state.NewAppState(backend)
	backend.SetDispatcher(func(fn func()) {
		mu.Lock()
		defer mu.Unlock()
		fn()
		if st.ProvidersLoading {
			sawLoadingTrue = true
		}
	})

	// Frame-1 startup hydration from local cache succeeds immediately with ProvidersLoading == false.
	if !backend.HydrateCachedProviders(st, client.LocalHubID) {
		t.Fatal("expected HydrateCachedProviders(local) == true")
	}
	if !st.ProvidersLoaded || st.ProvidersLoading || len(st.Models) != 1 || st.Models[0].ID != "claude-sonnet-4-6" {
		t.Fatalf("unexpected local cached state: loaded=%v loading=%v models=%+v", st.ProvidersLoaded, st.ProvidersLoading, st.Models)
	}

	// MobileHubManager startup with a pre-saved remote hub hydrates cached providers on LoadInitialProfiles().
	mobDataDir := t.TempDir()
	mobCachePath := filepath.Join(mobDataDir, client.ClientModelsCacheFileName)
	hubStore := client.NewHubStore(mobDataDir, client.NewFileHubSecretStore(mobDataDir))
	savedHub, err := hubStore.Save(client.HubProfile{
		Name:    "Prod VPS",
		Kind:    client.HubKindRemote,
		Address: srv.URL,
		HostID:  "host-vps-cache-1",
	}, "tok-cache-secret")
	if err != nil {
		t.Fatalf("hubStore.Save: %v", err)
	}
	if err := hubStore.SetActive(savedHub.ID); err != nil {
		t.Fatalf("hubStore.SetActive: %v", err)
	}
	if err := client.SaveProviderCache(mobCachePath, savedHub.ID, vpsCached); err != nil {
		t.Fatalf("SaveProviderCache(mob): %v", err)
	}

	mobBackend := newClientBackend(nil)
	mobSt := state.NewAppState(mobBackend)
	mobSt.ActiveHub = state.HubProfileView{}
	var (
		mobMu             sync.Mutex
		mobSawLoadingTrue bool
	)
	mobBackend.SetDispatcher(func(fn func()) {
		mobMu.Lock()
		defer mobMu.Unlock()
		fn()
		if mobSt.ProvidersLoading {
			mobSawLoadingTrue = true
		}
	})

	mobMgr := NewMobileHubManager(MobileHubManagerOptions{
		DataDir:       mobDataDir,
		Store:         hubStore,
		Backend:       mobBackend,
		State:         mobSt,
		HTTPClient:    srv.Client(),
		AllowKeychain: false,
	})
	t.Cleanup(mobMgr.Close)

	// Synchronous pre-network Frame-1 hydration.
	mobMgr.LoadInitialProfiles()
	mobMu.Lock()
	loadedBeforeNet := mobSt.ProvidersLoaded
	loadingBeforeNet := mobSt.ProvidersLoading
	modelsBeforeNet := append([]protocol.ModelInfo(nil), mobSt.Models...)
	mobMu.Unlock()
	if !loadedBeforeNet || loadingBeforeNet || len(modelsBeforeNet) != 1 || modelsBeforeNet[0].ID != "gpt-5.4" {
		t.Fatalf("expected Frame-1 mobile cached providers before network, loaded=%v loading=%v models=%+v",
			loadedBeforeNet, loadingBeforeNet, modelsBeforeNet)
	}

	// Connecting & hydrating over WS must never flip ProvidersLoading = true.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := mobMgr.Start(ctx); err != nil {
		t.Fatalf("mobMgr.Start: %v", err)
	}
	mobMu.Lock()
	if mobSawLoadingTrue || sawLoadingTrue {
		mobMu.Unlock()
		t.Fatalf("expected ProvidersLoading to never become true when cache hydrated, desktop=%v mobile=%v", sawLoadingTrue, mobSawLoadingTrue)
	}
	mobMu.Unlock()
}
