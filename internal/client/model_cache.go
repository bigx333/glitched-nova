package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/atomicfile"
	"glitched-nova/internal/protocol"
)

const (
	// ClientModelsCacheFileName is the filename for the client-side per-hub
	// provider and model catalog cache stored under the client data directory.
	ClientModelsCacheFileName = "client-models-cache.json"

	clientProviderCacheVersion = 1
)

type providerCacheEntry struct {
	UpdatedAt time.Time               `json:"updatedAt"`
	Providers []protocol.ProviderInfo `json:"providers"`
}

type providerCacheFile struct {
	Version int                           `json:"version"`
	Hubs    map[string]providerCacheEntry `json:"hubs"`
}

var providerCacheMu sync.RWMutex

func normalizeProviderCacheHubKey(hubKey string) string {
	k := strings.TrimSpace(hubKey)
	if k == "" {
		return LocalHubID
	}
	return k
}

// LoadProviderCache reads cached provider/model entries for hubKey (defaulting
// empty hubKey to "local") from path. Missing, empty, or corrupt files return
// (nil, false) without error.
func LoadProviderCache(path, hubKey string) ([]protocol.ProviderInfo, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, false
	}

	providerCacheMu.RLock()
	defer providerCacheMu.RUnlock()

	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil, false
	}

	var cf providerCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return nil, false
	}
	if cf.Version != clientProviderCacheVersion || len(cf.Hubs) == 0 {
		return nil, false
	}

	entry, ok := cf.Hubs[normalizeProviderCacheHubKey(hubKey)]
	if !ok || len(entry.Providers) == 0 {
		return nil, false
	}
	return cloneCachedProviders(entry.Providers), true
}

// SaveProviderCache atomically writes (0600) providers into the per-hub JSON
// map at path under hubKey (defaulting empty hubKey to "local"). When path is
// empty or providers is empty, SaveProviderCache is a no-op so transient errors
// never wipe a valid cache.
func SaveProviderCache(path, hubKey string, providers []protocol.ProviderInfo) error {
	path = strings.TrimSpace(path)
	if path == "" || len(providers) == 0 {
		return nil
	}

	key := normalizeProviderCacheHubKey(hubKey)
	cloned := cloneCachedProviders(providers)

	providerCacheMu.Lock()
	defer providerCacheMu.Unlock()

	cf := providerCacheFile{
		Version: clientProviderCacheVersion,
		Hubs:    make(map[string]providerCacheEntry),
	}

	if raw, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(raw)) > 0 {
		var existing providerCacheFile
		if jerr := json.Unmarshal(raw, &existing); jerr == nil && existing.Version == clientProviderCacheVersion && existing.Hubs != nil {
			cf.Hubs = existing.Hubs
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("client: read provider cache %s: %w", path, err)
	}

	cf.Hubs[key] = providerCacheEntry{
		UpdatedAt: time.Now().UTC(),
		Providers: cloned,
	}

	out, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return fmt.Errorf("client: marshal provider cache: %w", err)
	}
	out = append(out, '\n')
	return atomicfile.Write(path, out, 0o600)
}

// RemoveProviderCache drops what is kept of hubKey: its accounts, plans and
// the paths of its programs.
func RemoveProviderCache(path, hubKey string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	providerCacheMu.Lock()
	defer providerCacheMu.Unlock()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("client: read provider cache %s: %w", path, err)
	}
	var cf providerCacheFile
	if json.Unmarshal(raw, &cf) != nil {
		return nil // It is written anew when needed.
	}
	key := normalizeProviderCacheHubKey(hubKey)
	if _, ok := cf.Hubs[key]; !ok {
		return nil
	}
	delete(cf.Hubs, key)
	out, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return fmt.Errorf("client: marshal provider cache: %w", err)
	}
	return atomicfile.Write(path, append(out, '\n'), 0o600)
}

func cloneCachedProviders(in []protocol.ProviderInfo) []protocol.ProviderInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]protocol.ProviderInfo, len(in))
	for i, p := range in {
		if p.CheckedAt != nil {
			ts := *p.CheckedAt
			p.CheckedAt = &ts
		}
		if len(p.Capabilities.PermissionModes) > 0 {
			pm := make([]string, len(p.Capabilities.PermissionModes))
			copy(pm, p.Capabilities.PermissionModes)
			p.Capabilities.PermissionModes = pm
		}
		if len(p.Capabilities.EffortLevels) > 0 {
			el := make([]string, len(p.Capabilities.EffortLevels))
			copy(el, p.Capabilities.EffortLevels)
			p.Capabilities.EffortLevels = el
		}
		if len(p.Models) > 0 {
			models := make([]protocol.ModelInfo, len(p.Models))
			for j, m := range p.Models {
				if len(m.Speeds) > 0 {
					sp := make([]protocol.ModelSpeed, len(m.Speeds))
					copy(sp, m.Speeds)
					m.Speeds = sp
				}
				if len(m.Tags) > 0 {
					tg := make([]string, len(m.Tags))
					copy(tg, m.Tags)
					m.Tags = tg
				}
				models[j] = m
			}
			p.Models = models
		}
		out[i] = p
	}
	return out
}
