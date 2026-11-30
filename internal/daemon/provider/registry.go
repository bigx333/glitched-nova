package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"glitched-nova/internal/protocol"
)

type modelFlagOverride struct {
	enabled  *bool
	favorite *bool
}

type refreshFlight struct {
	done chan struct{}
	out  []protocol.ProviderInfo
	err  error
}

// Registry manages registered CLI provider adapters, caches passive probe
// results, aggregates model catalogs, and resolves adapters by driver ID.
type Registry struct {
	mu       sync.RWMutex
	adapters map[string]ProviderAdapter
	probes   map[string]protocol.ProviderInfo
	flags    map[string]modelFlagOverride // key: providerID + "\x00" + modelID
	inFlight *refreshFlight
}

// NewRegistry creates a Registry initialized with the given adapters.
func NewRegistry(adapters ...ProviderAdapter) *Registry {
	r := &Registry{
		adapters: make(map[string]ProviderAdapter, len(adapters)),
		probes:   make(map[string]protocol.ProviderInfo, len(adapters)),
		flags:    make(map[string]modelFlagOverride),
	}
	for _, a := range adapters {
		if a != nil {
			r.adapters[a.DriverID()] = a
		}
	}
	return r
}

// NewDefaultRegistry registers the built-in native CLI adapters (Claude Code, Codex, and Antigravity ACP).
func NewDefaultRegistry() *Registry {
	return NewRegistry(
		NewClaudeAdapter(ClaudeConfig{}),
		NewCodexAdapter(CodexConfig{}),
		NewAntigravityAdapter(AntigravityConfig{}),
	)
}

// Register adds or replaces an adapter in the registry and invalidates its cached probe.
func (r *Registry) Register(adapter ProviderAdapter) {
	if adapter == nil {
		return
	}
	id := adapter.DriverID()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adapters[id] = adapter
	delete(r.probes, id)
}

// Get resolves a registered ProviderAdapter by driverID.
func (r *Registry) Get(driverID string) (ProviderAdapter, error) {
	id := strings.TrimSpace(driverID)
	r.mu.RLock()
	a, ok := r.adapters[id]
	r.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownProvider, id)
	}
	return a, nil
}

// Drivers returns the sorted list of registered driver IDs.
func (r *Registry) Drivers() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.adapters))
	for id := range r.adapters {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Refresh passively probes all registered adapters concurrently, updates the
// cache, and returns the sorted list of ProviderInfo. Concurrent callers
// coalesce onto a single in-flight probe sweep so CLIs are not spawned twice.
func (r *Registry) Refresh(ctx context.Context) ([]protocol.ProviderInfo, error) {
	for {
		r.mu.Lock()
		if fl := r.inFlight; fl != nil {
			r.mu.Unlock()
			select {
			case <-fl.done:
				if fl.err != nil && ctx.Err() == nil {
					continue
				}
				return cloneProviderInfos(fl.out), fl.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		fl := &refreshFlight{done: make(chan struct{})}
		r.inFlight = fl
		adapters := make([]ProviderAdapter, 0, len(r.adapters))
		for _, a := range r.adapters {
			adapters = append(adapters, a)
		}
		r.mu.Unlock()

		out, err := r.runRefresh(ctx, adapters)

		r.mu.Lock()
		fl.out = out
		fl.err = err
		if r.inFlight == fl {
			r.inFlight = nil
		}
		close(fl.done)
		r.mu.Unlock()
		return cloneProviderInfos(out), err
	}
}

func (r *Registry) runRefresh(ctx context.Context, adapters []ProviderAdapter) ([]protocol.ProviderInfo, error) {
	type probeResult struct {
		id   string
		info protocol.ProviderInfo
		err  error
	}
	results := make([]probeResult, len(adapters))
	var wg sync.WaitGroup
	for i, a := range adapters {
		wg.Add(1)
		go func(idx int, ad ProviderAdapter) {
			defer wg.Done()
			info, err := ad.Probe(ctx)
			if err != nil {
				info = protocol.ProviderInfo{
					ID:           ad.DriverID(),
					Name:         ad.DriverID(),
					Available:    false,
					Error:        err.Error(),
					Capabilities: ad.Capabilities(),
				}
			}
			if info.ID == "" {
				info.ID = ad.DriverID()
			}
			results[idx] = probeResult{id: ad.DriverID(), info: info, err: err}
		}(i, a)
	}
	wg.Wait()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	r.mu.Lock()
	for _, res := range results {
		r.probes[res.id] = res.info
	}
	out := r.snapshotProvidersLocked()
	r.mu.Unlock()
	return out, nil
}

func cloneProviderInfos(in []protocol.ProviderInfo) []protocol.ProviderInfo {
	if len(in) == 0 {
		return nil
	}
	out := make([]protocol.ProviderInfo, len(in))
	for i, p := range in {
		if len(p.Models) > 0 {
			models := make([]protocol.ModelInfo, len(p.Models))
			copy(models, p.Models)
			p.Models = models
		}
		out[i] = p
	}
	return out
}

// ProbeOne passively probes a single registered adapter and updates its cached entry.
func (r *Registry) ProbeOne(ctx context.Context, driverID string) (protocol.ProviderInfo, error) {
	adapter, err := r.Get(driverID)
	if err != nil {
		return protocol.ProviderInfo{}, err
	}
	info, probeErr := adapter.Probe(ctx)
	if probeErr != nil {
		info = protocol.ProviderInfo{
			ID:           adapter.DriverID(),
			Name:         adapter.DriverID(),
			Available:    false,
			Error:        probeErr.Error(),
			Capabilities: adapter.Capabilities(),
		}
	}
	if info.ID == "" {
		info.ID = adapter.DriverID()
	}

	r.mu.Lock()
	r.probes[adapter.DriverID()] = info
	enriched := r.applyFlagsToProviderLocked(info)
	r.mu.Unlock()
	return enriched, probeErr
}

// Providers returns cached provider info for all registered adapters, running a
// passive Refresh lazily if any registered adapter has not yet been probed.
func (r *Registry) Providers(ctx context.Context) ([]protocol.ProviderInfo, error) {
	r.mu.RLock()
	needsRefresh := len(r.probes) < len(r.adapters)
	if !needsRefresh {
		for id := range r.adapters {
			if _, ok := r.probes[id]; !ok {
				needsRefresh = true
				break
			}
		}
	}
	if !needsRefresh {
		out := r.snapshotProvidersLocked()
		r.mu.RUnlock()
		return out, nil
	}
	r.mu.RUnlock()
	return r.Refresh(ctx)
}

// Models returns aggregated ModelInfo across all providers (or a single
// driverID when non-empty), applying any user-configured model flags.
func (r *Registry) Models(ctx context.Context, driverID string) ([]protocol.ModelInfo, error) {
	driverID = strings.TrimSpace(driverID)
	var adapters []ProviderAdapter
	if driverID != "" {
		a, err := r.Get(driverID)
		if err != nil {
			return nil, err
		}
		adapters = []ProviderAdapter{a}
	} else {
		r.mu.RLock()
		ids := make([]string, 0, len(r.adapters))
		for id := range r.adapters {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		adapters = make([]ProviderAdapter, 0, len(ids))
		for _, id := range ids {
			adapters = append(adapters, r.adapters[id])
		}
		r.mu.RUnlock()
	}

	// Warm probes via the singleflight Providers() path first when querying all
	// providers so concurrent provider.list + provider.models never double-spawn CLIs.
	if driverID == "" {
		_, _ = r.Providers(ctx)
	}

	var all []protocol.ModelInfo
	for _, a := range adapters {
		models, err := a.Models(ctx)
		if err != nil {
			return nil, fmt.Errorf("models for %s: %w", a.DriverID(), err)
		}
		r.mu.RLock()
		for _, m := range models {
			if m.ProviderID == "" {
				m.ProviderID = a.DriverID()
			}
			all = append(all, r.applyFlagsToModelLocked(m))
		}
		r.mu.RUnlock()
	}
	return all, nil
}

// SetModelFlags updates local enabled/favorite overrides for a provider model.
func (r *Registry) SetModelFlags(providerID, modelID string, enabled, favorite *bool) error {
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.adapters[providerID]; !ok {
		return fmt.Errorf("%w: %s", ErrUnknownProvider, providerID)
	}
	key := providerID + "\x00" + modelID
	ov := r.flags[key]
	if enabled != nil {
		v := *enabled
		ov.enabled = &v
	}
	if favorite != nil {
		v := *favorite
		ov.favorite = &v
	}
	r.flags[key] = ov
	return nil
}

type cachedModelProvider interface {
	CachedModels() ([]protocol.ModelInfo, string)
}

func (r *Registry) snapshotProvidersLocked() []protocol.ProviderInfo {
	ids := make([]string, 0, len(r.adapters))
	for id := range r.adapters {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]protocol.ProviderInfo, 0, len(ids))
	for _, id := range ids {
		if info, ok := r.probes[id]; ok {
			if cmp, ok := r.adapters[id].(cachedModelProvider); ok {
				if models, defModel := cmp.CachedModels(); len(models) > 0 {
					info.Models = models
					if defModel != "" {
						info.DefaultModel = defModel
					}
				}
			}
			out = append(out, r.applyFlagsToProviderLocked(info))
		}
	}
	return out
}

func (r *Registry) applyFlagsToProviderLocked(info protocol.ProviderInfo) protocol.ProviderInfo {
	if len(info.Models) == 0 {
		return info
	}
	models := make([]protocol.ModelInfo, len(info.Models))
	for i, m := range info.Models {
		if m.ProviderID == "" {
			m.ProviderID = info.ID
		}
		models[i] = r.applyFlagsToModelLocked(m)
	}
	info.Models = models
	return info
}

func (r *Registry) applyFlagsToModelLocked(m protocol.ModelInfo) protocol.ModelInfo {
	ov, ok := r.flags[m.ProviderID+"\x00"+m.ID]
	if !ok {
		return m
	}
	if ov.enabled != nil {
		m.Enabled = *ov.enabled
	}
	if ov.favorite != nil {
		m.Favorite = *ov.favorite
	}
	return m
}
