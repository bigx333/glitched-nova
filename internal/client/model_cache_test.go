package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestProviderCachePerHubPermissionsAndResilience(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), ClientModelsCacheFileName)

	// Missing file returns (nil, false).
	if got, ok := LoadProviderCache(cachePath, ""); ok || len(got) != 0 {
		t.Fatalf("expected miss on nonexistent cache file, got ok=%v providers=%+v", ok, got)
	}
	if got, ok := LoadProviderCache("", "local"); ok || len(got) != 0 {
		t.Fatalf("expected miss on empty path, got ok=%v providers=%+v", ok, got)
	}

	localProviders := []protocol.ProviderInfo{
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
	vpsProviders := []protocol.ProviderInfo{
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

	// Empty hubKey defaults to "local".
	if err := SaveProviderCache(cachePath, "", localProviders); err != nil {
		t.Fatalf("SaveProviderCache(local): %v", err)
	}
	if err := SaveProviderCache(cachePath, "hub-vps-1", vpsProviders); err != nil {
		t.Fatalf("SaveProviderCache(hub-vps-1): %v", err)
	}

	// Verify atomic 0600 permissions.
	fi, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat cache file: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("cache file perm = %#o, want 0600", perm)
	}

	// Verify per-hub isolation and default "local" key equivalence.
	gotLocal1, ok := LoadProviderCache(cachePath, "")
	if !ok || len(gotLocal1) != 1 || gotLocal1[0].ID != "claude" || len(gotLocal1[0].Models) != 1 {
		t.Fatalf("LoadProviderCache('') = (%+v, %v), want claude", gotLocal1, ok)
	}
	gotLocal2, ok := LoadProviderCache(cachePath, LocalHubID)
	if !ok || len(gotLocal2) != 1 || gotLocal2[0].ID != "claude" {
		t.Fatalf("LoadProviderCache('local') = (%+v, %v), want claude", gotLocal2, ok)
	}
	gotVPS, ok := LoadProviderCache(cachePath, "hub-vps-1")
	if !ok || len(gotVPS) != 1 || gotVPS[0].ID != "codex" || gotVPS[0].DefaultModel != "gpt-5.4" {
		t.Fatalf("LoadProviderCache('hub-vps-1') = (%+v, %v), want codex", gotVPS, ok)
	}
	if gotOther, ok := LoadProviderCache(cachePath, "hub-unknown"); ok || len(gotOther) != 0 {
		t.Fatalf("LoadProviderCache('hub-unknown') = (%+v, %v), want miss", gotOther, ok)
	}

	// Saving an empty slice must NOT wipe an existing valid cache entry.
	if err := SaveProviderCache(cachePath, "hub-vps-1", nil); err != nil {
		t.Fatalf("SaveProviderCache(empty): %v", err)
	}
	if gotVPSAfterEmpty, ok := LoadProviderCache(cachePath, "hub-vps-1"); !ok || len(gotVPSAfterEmpty) != 1 {
		t.Fatalf("expected empty save to preserve existing cache, got (%+v, %v)", gotVPSAfterEmpty, ok)
	}

	// Corrupt file resilience: LoadProviderCache returns (nil, false) and SaveProviderCache recovers cleanly.
	if err := os.WriteFile(cachePath, []byte("{corrupt json!!!"), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if got, ok := LoadProviderCache(cachePath, "local"); ok || len(got) != 0 {
		t.Fatalf("expected corrupt cache to return miss, got (%+v, %v)", got, ok)
	}
	if err := SaveProviderCache(cachePath, "local", localProviders); err != nil {
		t.Fatalf("SaveProviderCache after corruption: %v", err)
	}
	if recovered, ok := LoadProviderCache(cachePath, "local"); !ok || len(recovered) != 1 || recovered[0].ID != "claude" {
		t.Fatalf("expected clean recovery after corruption, got (%+v, %v)", recovered, ok)
	}
}

func TestRemoveProviderCacheForgetsOnlyThatHub(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache.json")
	if err := RemoveProviderCache(path, "gone"); err != nil {
		t.Fatalf("without a file: %v", err)
	}
	for _, hub := range []string{"gone", "stays"} {
		if err := SaveProviderCache(path, hub, []protocol.ProviderInfo{{ID: "claude", Name: "account of " + hub}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveProviderCache(path, "gone"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if _, ok := LoadProviderCache(path, "stays"); !ok || strings.Contains(string(raw), "account of gone") {
		t.Errorf("the cache has %s", raw)
	}
}
