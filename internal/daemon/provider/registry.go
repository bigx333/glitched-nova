package provider

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const providerCacheVersion = 1

type providerCacheFile struct {
	Version   int                     `json:"version"`
	UpdatedAt time.Time               `json:"updatedAt"`
	Providers []protocol.ProviderInfo `json:"providers"`
}

type modelFlagOverride struct {
	enabled  *bool
	favorite *bool
}

type refreshFlight struct {
	done chan struct{}
	err  error
}

// Registry manages registered CLI provider adapters, caches passive probe
// results, aggregates model catalogs, and resolves adapters by driver ID.
type Registry struct {
	mu          sync.RWMutex
	cacheMu     sync.Mutex
	adapters    map[string]ProviderAdapter
	probes      map[string]protocol.ProviderInfo
	probedOne   map[string]int               // How often ProbeOne has stored each.
	flags       map[string]modelFlagOverride // key: providerID + "\x00" + modelID
	flagMu      sync.Mutex                   // one change of flags at a time, saved and applied
	saveFlags   func(protocol.ProviderSetModelFlagsParams) ([]protocol.ProviderSetModelFlagsParams, error)
	inFlight    *refreshFlight
	cachePath   string
	cacheLoaded bool

	rateLimits *RateLimitStore
	rlMu       sync.Mutex
	rlSpawned  map[string]time.Time // providerID -> last spawned usage probe
	rlInFlight map[string]bool
	rlRefresh  map[string]time.Time // providerID -> last refresh probe
}

// NewRegistry creates a Registry initialized with the given adapters.
func NewRegistry(adapters ...ProviderAdapter) *Registry {
	r := &Registry{
		adapters:  make(map[string]ProviderAdapter, len(adapters)),
		probes:    make(map[string]protocol.ProviderInfo, len(adapters)),
		probedOne: make(map[string]int),
		flags:     make(map[string]modelFlagOverride),

		rateLimits: NewRateLimitStore(),
		rlSpawned:  make(map[string]time.Time),
		rlInFlight: make(map[string]bool),
		rlRefresh:  make(map[string]time.Time),
	}
	for _, a := range adapters {
		if a != nil {
			r.adapters[a.DriverID()] = a
			r.attachAdapterHooks(a)
		}
	}
	return r
}

func (r *Registry) attachAdapterHooks(a ProviderAdapter) {
	if rep, ok := a.(RateLimitReporter); ok {
		rep.SetRateLimitStore(r.rateLimits)
	}
	if cw, ok := a.(contextWindowLearner); ok {
		// Synchronous: a window is learned once per model, the write is
		// small, and nothing is left running at shutdown.
		cw.SetContextWindowHook(func() { _ = r.saveCache() })
	}
}

// contextWindowLearner is an adapter that learns model context windows at run
// time and keeps them in the provider cache across restarts.
type contextWindowLearner interface {
	SetContextWindowHook(fn func())
	SeedContextWindows(models []protocol.ModelInfo)
	// ApplyContextWindows returns a copy of models with learned windows set.
	ApplyContextWindows(models []protocol.ModelInfo) []protocol.ModelInfo
}

// NewDefaultRegistry registers the built-in native CLI adapters (Claude Code, Codex, and Antigravity ACP).
func NewDefaultRegistry() *Registry {
	return NewRegistry(
		NewClaudeAdapter(ClaudeConfig{}),
		NewCodexAdapter(CodexConfig{}),
		NewAntigravityAdapter(AntigravityConfig{}),
	)
}

// SetCachePath configures the on-disk JSON cache file path used to persist
// discovered providers and models across daemon restarts.
func (r *Registry) SetCachePath(path string) {
	r.mu.Lock()
	r.cachePath = strings.TrimSpace(path)
	r.mu.Unlock()
}

// LoadCache reads the on-disk provider/model cache configured by SetCachePath
// and populates cached probe entries ONLY for currently registered adapters
// (leaving model flag overrides intact). Missing or corrupt files are ignored.
// It returns true when at least one registered provider was loaded.
func (r *Registry) LoadCache() bool {
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()

	r.mu.RLock()
	path := r.cachePath
	r.mu.RUnlock()
	if path == "" {
		return false
	}

	raw, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return false
	}

	var cf providerCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return false
	}
	if cf.Version != providerCacheVersion || len(cf.Providers) == 0 {
		return false
	}

	r.mu.Lock()
	loaded := 0
	for _, p := range cf.Providers {
		id := strings.TrimSpace(p.ID)
		if id == "" {
			continue
		}
		if _, ok := r.adapters[id]; !ok {
			continue
		}
		p.ID = id
		r.probes[id] = cloneProviderInfo(p)
		if cw, ok := r.adapters[id].(contextWindowLearner); ok {
			cw.SeedContextWindows(p.Models)
		}
		loaded++
	}
	if loaded > 0 {
		r.cacheLoaded = true
	}
	r.mu.Unlock()
	return loaded > 0
}

// saveCache persists the current probed provider snapshot atomically (0600)
// when cachePath is configured and at least one provider has been probed.
func (r *Registry) saveCache() error {
	r.cacheMu.Lock()
	defer r.cacheMu.Unlock()

	r.mu.RLock()
	path := r.cachePath
	if path == "" || len(r.probes) == 0 {
		r.mu.RUnlock()
		return nil
	}
	providers := r.rawProbesSnapshotLocked()
	r.mu.RUnlock()

	if len(providers) == 0 {
		return nil
	}
	return writeProviderCacheAtomic(path, providers)
}

// Register adds or replaces an adapter in the registry and invalidates its cached probe.
func (r *Registry) Register(adapter ProviderAdapter) {
	if adapter == nil {
		return
	}
	id := adapter.DriverID()
	r.attachAdapterHooks(adapter)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adapters[id] = adapter
	delete(r.probes, id)
	r.cacheLoaded = false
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
				return r.refreshed(fl.err)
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

		err := r.runRefresh(ctx, adapters)

		r.mu.Lock()
		fl.err = err
		if r.inFlight == fl {
			r.inFlight = nil
		}
		close(fl.done)
		r.mu.Unlock()
		return r.refreshed(err)
	}
}

// refreshed returns what a sweep found, with the flags of this moment: one may
// have changed since the sweep ended, while the cache was written.
func (r *Registry) refreshed(err error) ([]protocol.ProviderInfo, error) {
	if err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.snapshotProvidersLocked(), nil
}

func (r *Registry) runRefresh(ctx context.Context, adapters []ProviderAdapter) error {
	type probeResult struct {
		id   string
		info protocol.ProviderInfo
		err  error
	}
	r.mu.RLock()
	probedBefore := maps.Clone(r.probedOne)
	r.mu.RUnlock()
	results := make([]probeResult, len(adapters))
	var wg sync.WaitGroup
	for i, a := range adapters {
		wg.Add(1)
		go func(idx int, ad ProviderAdapter) {
			defer wg.Done()
			info, err := ad.Probe(ctx)
			if err == nil && info.Authenticated {
				r.noteRateLimitSpawn(ad.DriverID())
			}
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
		return err
	}

	r.mu.Lock()
	for _, res := range results {
		// ProbeOne ran meanwhile, such as after an install: it knows better.
		if r.probedOne[res.id] == probedBefore[res.id] {
			r.probes[res.id] = res.info
		}
	}
	r.cacheLoaded = false
	r.mu.Unlock()
	_ = r.saveCache()
	return nil
}

func cloneProviderInfo(p protocol.ProviderInfo) protocol.ProviderInfo {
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
		for i, m := range p.Models {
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
			models[i] = m
		}
		p.Models = models
	}
	return p
}

// ProbeOne passively probes a single registered adapter and updates its cached entry.
func (r *Registry) ProbeOne(ctx context.Context, driverID string) (protocol.ProviderInfo, error) {
	adapter, err := r.Get(driverID)
	if err != nil {
		return protocol.ProviderInfo{}, err
	}
	info, probeErr := adapter.Probe(ctx)
	if probeErr == nil && info.Authenticated {
		r.noteRateLimitSpawn(adapter.DriverID())
	}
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
	r.probedOne[adapter.DriverID()]++
	enriched := r.applyFlagsToProviderLocked(info)
	r.mu.Unlock()
	if probeErr == nil {
		_ = r.saveCache()
	}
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
	if !needsRefresh || (r.cacheLoaded && len(r.probes) > 0) {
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

// KeepModelFlags applies the flags that were saved before, also those of
// providers that aren't registered, and has save keep each later change. save
// returns the flags of all models, which may not have been readable before.
func (r *Registry) KeepModelFlags(saved []protocol.ProviderSetModelFlagsParams, save func(protocol.ProviderSetModelFlagsParams) ([]protocol.ProviderSetModelFlagsParams, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.saveFlags = save
	r.applySavedFlagsLocked(saved)
}

func (r *Registry) applySavedFlagsLocked(saved []protocol.ProviderSetModelFlagsParams) {
	for _, p := range saved {
		r.flags[p.ProviderID+"\x00"+p.ModelID] = modelFlagOverride{enabled: p.Enabled, favorite: p.Favorite}
	}
}

// SetModelFlags updates local enabled/favorite overrides for a provider model.
// Nothing changes if they can't be saved.
func (r *Registry) SetModelFlags(providerID, modelID string, enabled, favorite *bool) error {
	providerID = strings.TrimSpace(providerID)
	modelID = strings.TrimSpace(modelID)
	r.flagMu.Lock()
	defer r.flagMu.Unlock()
	r.mu.RLock()
	_, ok := r.adapters[providerID]
	save := r.saveFlags
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownProvider, providerID)
	}
	if save != nil {
		saved, err := save(protocol.ProviderSetModelFlagsParams{ProviderID: providerID, ModelID: modelID, Enabled: enabled, Favorite: favorite})
		if err != nil {
			return fmt.Errorf("save the marks of %s: %w", modelID, err)
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.applySavedFlagsLocked(saved)
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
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

func (r *Registry) rawProbesSnapshotLocked() []protocol.ProviderInfo {
	ids := make([]string, 0, len(r.adapters))
	for id := range r.adapters {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	out := make([]protocol.ProviderInfo, 0, len(ids))
	for _, id := range ids {
		if info, ok := r.probes[id]; ok {
			cw, learner := r.adapters[id].(contextWindowLearner)
			if cmp, ok := r.adapters[id].(cachedModelProvider); ok {
				models, defModel := cmp.CachedModels()
				switch {
				case len(models) == 0:
				case learner:
					// After a cache load a learner only holds stub entries
					// for the models sessions have reported since, so merge
					// them in rather than replace the probed list.
					info.Models = mergeModelsByID(info.Models, models)
					if info.DefaultModel == "" {
						info.DefaultModel = defModel
					}
				default:
					info.Models = models
					if defModel != "" {
						info.DefaultModel = defModel
					}
				}
			}
			if learner {
				info.Models = cw.ApplyContextWindows(info.Models)
			}
			out = append(out, cloneProviderInfo(info))
		}
	}
	return out
}

// mergeModelsByID returns base followed by the extra models whose IDs base
// lacks. Entries in base keep their metadata.
func mergeModelsByID(base, extra []protocol.ModelInfo) []protocol.ModelInfo {
	out := make([]protocol.ModelInfo, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base))
	for _, m := range base {
		seen[m.ID] = true
		out = append(out, m)
	}
	for _, m := range extra {
		if !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	return out
}

func (r *Registry) snapshotProvidersLocked() []protocol.ProviderInfo {
	raw := r.rawProbesSnapshotLocked()
	out := make([]protocol.ProviderInfo, 0, len(raw))
	for _, info := range raw {
		out = append(out, r.applyFlagsToProviderLocked(info))
	}
	return out
}

func writeProviderCacheAtomic(path string, providers []protocol.ProviderInfo) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create provider cache dir %s: %w", dir, err)
	}
	payload := providerCacheFile{
		Version:   providerCacheVersion,
		UpdatedAt: time.Now().UTC(),
		Providers: providers,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal provider cache: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dir, ".provider-models-cache-*.tmp")
	if err != nil {
		return fmt.Errorf("create provider cache temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if _, err := tmp.Write(raw); err != nil {
		cleanup()
		return fmt.Errorf("write provider cache temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync provider cache temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close provider cache temp file: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("chmod provider cache temp file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename provider cache temp file: %w", err)
	}
	return nil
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

// rateLimitSpawnMinInterval throttles usage probes that must start a CLI
// process because no session is live. Live-session probes are just a frame on
// an open pipe and are not throttled here.
const rateLimitSpawnMinInterval = 10 * time.Minute

// rateLimitRefreshMinInterval bounds refresh probes per provider across all
// clients: every open window polls, but the values move slowly and streamed
// events and turn-end probes cover the gaps.
const rateLimitRefreshMinInterval = 30 * time.Second

// RateLimits returns the store holding the latest subscription usage.
func (r *Registry) RateLimits() *RateLimitStore {
	return r.rateLimits
}

// RateLimitSnapshot returns the latest usage per provider, filling a missing
// plan from the provider's auth probe. A login of a CLI that hasn't told its usage
// is listed without, and one that the CLI was signed out of is left out.
func (r *Registry) RateLimitSnapshot(providerID string) []protocol.ProviderRateLimits {
	all := r.rateLimits.Snapshot()
	out := all[:0]
	r.mu.RLock()
	own := map[string]RateLimitProber{} // whose CLI is signed in
	silent := map[string]bool{}         // and has reported nothing
	plans := map[string]string{}
	for id, a := range r.adapters {
		p, ok := a.(RateLimitProber)
		info := r.probes[id]
		if ok && (providerID == "" || id == providerID) && info.Available && info.Authenticated && !info.SignedOut {
			own[id], silent[id], plans[id] = p, true, info.PlanLabel
		}
	}
	for _, rl := range all {
		if providerID != "" && rl.ProviderID != providerID {
			continue
		}
		if !rl.Pooled && r.probes[rl.ProviderID].SignedOut {
			continue
		}
		if rl.PlanLabel == "" && !rl.Pooled {
			rl.PlanLabel = r.probes[rl.ProviderID].PlanLabel
		}
		if !rl.Pooled {
			delete(silent, rl.ProviderID)
		}
		out = append(out, rl)
	}
	for id := range silent {
		out = append(out, unseenUsage(id, "", plans[id]))
	}
	r.mu.RUnlock()
	for i, rl := range out {
		p := own[rl.ProviderID]
		if p == nil || rl.Pooled {
			continue
		}
		if silent[rl.ProviderID] {
			out[i].AccountKey = loginKeyOf(p)
		} else if rl.Stale {
			// From before the hub started, when the CLI may have had another login.
			if key := loginKeyOf(p); key != rl.AccountKey {
				out[i] = unseenUsage(rl.ProviderID, key, plans[rl.ProviderID])
			}
		}
	}
	sortReports(out)
	return out
}

func unseenUsage(providerID, accountKey, plan string) protocol.ProviderRateLimits {
	return protocol.ProviderRateLimits{
		ProviderID: providerID, AccountKey: accountKey, PlanLabel: plan,
		Unavailable: "Nova hasn't seen this account's usage yet. It appears after the next turn, or use Refresh.",
	}
}

// RefreshRateLimits asks providers (all when providerID is empty) for their
// current usage. It reuses a live session when one is open; otherwise, when
// allowSpawn is set, it starts a short-lived CLI at most once per
// rateLimitSpawnMinInterval per provider. Results arrive through the store.
func (r *Registry) RefreshRateLimits(ctx context.Context, providerID string, allowSpawn bool) {
	r.mu.RLock()
	type target struct {
		id     string
		name   string
		prober RateLimitProber
		ready  bool
	}
	var targets []target
	for id, a := range r.adapters {
		if providerID != "" && id != providerID {
			continue
		}
		p, ok := a.(RateLimitProber)
		if !ok {
			continue
		}
		info, probed := r.probes[id]
		// Only spawn for a CLI we know is installed and signed in.
		targets = append(targets, target{id: id, name: cmp.Or(info.Name, id), prober: p, ready: probed && info.Available && info.Authenticated})
	}
	r.mu.RUnlock()

	var wg sync.WaitGroup
	for _, t := range targets {
		r.rlMu.Lock()
		if r.rlInFlight[t.id] || time.Since(r.rlRefresh[t.id]) < rateLimitRefreshMinInterval {
			r.rlMu.Unlock()
			continue
		}
		r.rlRefresh[t.id] = time.Now()
		spawn := allowSpawn && t.ready && time.Since(r.rlSpawned[t.id]) >= rateLimitSpawnMinInterval
		if spawn {
			// Claimed up front: a spawn that fails is not retried until the
			// interval passes either.
			r.rlSpawned[t.id] = time.Now()
		}
		r.rlInFlight[t.id] = true
		r.rlMu.Unlock()

		wg.Add(1)
		go func(t target, spawn bool) {
			defer wg.Done()
			defer func() {
				r.rlMu.Lock()
				delete(r.rlInFlight, t.id)
				r.rlMu.Unlock()
			}()
			if err := t.prober.ProbeRateLimits(ctx, spawn); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, ErrSessionClosed) {
				r.rateLimits.Apply(RateLimitUpdate{ProviderID: t.id, AccountKey: loginKeyOf(t.prober), Probe: true, Unavailable: t.name + " didn't answer when Nova asked for the usage. Refresh asks again."})
			}
		}(t, spawn)
	}
	wg.Wait()
}

// noteRateLimitSpawn records that a discovery probe (which also reads usage)
// just ran for providerID, so RefreshRateLimits doesn't spawn another soon.
func (r *Registry) noteRateLimitSpawn(providerID string) {
	r.rlMu.Lock()
	r.rlSpawned[providerID] = time.Now()
	r.rlMu.Unlock()
}
