package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

func TestMobileClientSQLiteCacheHydratesBeforeNetwork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	mobDataDir := t.TempDir()
	cachePath := filepath.Join(mobDataDir, client.ClientCacheFileName)

	hubStore := client.NewHubStore(mobDataDir, client.NewFileHubSecretStore(mobDataDir))
	savedHub, err := hubStore.Save(client.HubProfile{
		Name:    "Mac Hub",
		Kind:    client.HubKindRemote,
		Address: "http://127.0.0.1:1",
		HostID:  "host-mac-1",
	}, "tok-secret")
	if err != nil {
		t.Fatalf("hubStore.Save: %v", err)
	}
	if err := hubStore.SetActive(savedHub.ID); err != nil {
		t.Fatalf("hubStore.SetActive: %v", err)
	}

	// Pre-populate client-cache.sqlite as if a prior mobile session hydrated from the hub.
	seedCache, err := client.OpenClientCache(ctx, cachePath)
	if err != nil {
		t.Fatalf("OpenClientCache: %v", err)
	}
	now := time.Now().UTC()
	if err := seedCache.SaveWorkspace(ctx, savedHub.ID, client.ClientWorkspaceCache{
		Projects: []protocol.Project{{ID: "proj-1", Name: "glitched-nova"}},
		Threads:  []protocol.Thread{{ID: "th-boat-1", Title: "Boat VM Task", HostID: "sbx_boat_1", Status: protocol.ThreadStatusIdle}},
		Hosts: []protocol.Host{{
			ID: "sbx_boat_1", Name: "boat-1", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "boat-1", SandboxState: "stopped"},
		}},
	}); err != nil {
		t.Fatalf("SaveWorkspace: %v", err)
	}
	if err := seedCache.SaveThreadHistory(ctx, savedHub.ID, protocol.MessageListParams{ThreadID: "th-boat-1", Limit: 200}, protocol.MessageListResult{
		Messages: []protocol.Message{
			{ID: "m1", ThreadID: "th-boat-1", Role: protocol.RoleUser, Text: "ship sqlite cache", CreatedAt: now.Add(-2 * time.Second)},
			{ID: "m2", ThreadID: "th-boat-1", Role: protocol.RoleAssistant, Text: "done on client sqlite", CreatedAt: now.Add(-time.Second)},
		},
		HighSeq: 7,
	}); err != nil {
		t.Fatalf("SaveThreadHistory: %v", err)
	}
	if err := seedCache.Close(); err != nil {
		t.Fatalf("seedCache.Close: %v", err)
	}

	// Cold mobile launch: backend has NO network client (offline), yet LoadInitialProfiles
	// hydrates workspace on Frame 1 and ListMessages/LoadCachedMessages returns cached history immediately.
	backend := newClientBackend(nil)
	backend.SetDispatcher(func(fn func()) { fn() })
	st := state.NewAppState(backend)
	mgr := NewMobileHubManager(MobileHubManagerOptions{
		DataDir: mobDataDir,
		Store:   hubStore,
		Backend: backend,
		State:   st,
	})
	defer mgr.Close()

	mgr.LoadInitialProfiles()

	if len(st.Projects) != 1 || st.Projects[0].ID != "proj-1" {
		t.Fatalf("expected cached project on Frame 1, got %+v", st.Projects)
	}
	if len(st.Threads) != 1 || st.Threads[0].ID != "th-boat-1" {
		t.Fatalf("expected cached thread on Frame 1, got %+v", st.Threads)
	}
	if len(st.Hosts) != 1 || st.Hosts[0].ID != "sbx_boat_1" {
		t.Fatalf("expected cached host on Frame 1, got %+v", st.Hosts)
	}

	cached, ok := backend.LoadCachedMessages(protocol.MessageListParams{ThreadID: "th-boat-1", Limit: 200})
	if !ok || !cached.Cached || len(cached.Messages) != 2 || cached.Messages[1].Text != "done on client sqlite" {
		t.Fatalf("LoadCachedMessages offline = (%+v, %v)", cached, ok)
	}
	viaList, err := backend.ListMessages(ctx, protocol.MessageListParams{ThreadID: "th-boat-1", Limit: 200})
	if err != nil || !viaList.Cached || len(viaList.Messages) != 2 {
		t.Fatalf("ListMessages offline fallback = (%+v, %v)", viaList, err)
	}

	// Removing the hub purges its cached rows from client-cache.sqlite.
	if err := mgr.RemoveHub(ctx, savedHub.ID); err != nil {
		t.Fatalf("RemoveHub: %v", err)
	}
	if _, ok := backend.LoadCachedMessages(protocol.MessageListParams{ThreadID: "th-boat-1", Limit: 200}); ok {
		t.Fatal("expected thread cache purged after RemoveHub")
	}
	if _, ok := backend.LoadCachedWorkspace(savedHub.ID); ok {
		t.Fatal("expected workspace cache purged after RemoveHub")
	}

	// Local Mac hub must never open or write client-cache.sqlite (avoids duplicating local nova.sqlite).
	localDir := t.TempDir()
	localCachePath := filepath.Join(localDir, client.ClientCacheFileName)
	localBackend := newClientBackend(nil)
	localBackend.SetClientCachePath(localCachePath)
	localBackend.SetActiveHubKey(client.LocalHubID)
	defer localBackend.CloseClientCache()
	localBackend.SaveCachedMessages(protocol.MessageListParams{ThreadID: "th-local"}, protocol.MessageListResult{
		Messages: []protocol.Message{{ID: "ml1", ThreadID: "th-local", Role: protocol.RoleUser, Text: "hi"}},
	})
	if _, ok := localBackend.LoadCachedMessages(protocol.MessageListParams{ThreadID: "th-local"}); ok {
		t.Fatal("expected local hub to skip client-cache.sqlite")
	}

	// Only availability/timeout/transport errors fall back to client cache; canceled, decode, and other RPC errors must propagate.
	for _, err := range []error{
		context.Canceled,
		errors.New("decode message.list result: invalid character"),
		protocol.NewRPCError(protocol.ErrCodeNotFound, "missing", false),
		protocol.NewRPCError(protocol.ErrCodeForbidden, "denied", false),
		protocol.NewRPCError(protocol.ErrCodeUnauthorized, "unauth", false),
		protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "bad", false),
		protocol.NewRPCError(protocol.ErrCodeUnsupported, "unsupported", false),
		protocol.NewRPCError(protocol.ErrCodePrecondition, "precondition", false),
	} {
		if shouldFallbackToClientHistoryCache(err) {
			t.Fatalf("expected error %v NOT to fall back to client cache", err)
		}
	}
	if !shouldFallbackToClientHistoryCache(protocol.NewRPCError(protocol.ErrCodeUnavailable, "offline", true)) ||
		!shouldFallbackToClientHistoryCache(protocol.NewRPCError(protocol.ErrCodeTimeout, "timeout", true)) ||
		!shouldFallbackToClientHistoryCache(context.DeadlineExceeded) ||
		!shouldFallbackToClientHistoryCache(client.ErrConnectionLost) ||
		!shouldFallbackToClientHistoryCache(state.ErrBackendUnavailable) {
		t.Fatal("expected unavailable/timeout/transport errors to allow client cache fallback")
	}
}
