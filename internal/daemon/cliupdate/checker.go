package cliupdate

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// DefaultTTL is how long a cached version lookup answer (including a transient
// failure) is reused before querying the remote source again unless forced.
const DefaultTTL = 6 * time.Hour

// Checker answers what is known about a CLI's latest version, deduplicating
// concurrent lookups, caching results for a configurable TTL, and optionally
// persisting the cache to a JSON file across daemon restarts.
type Checker struct {
	lookup Lookup // nil disables outbound lookups
	file   string // optional persistence path; "" keeps cache in memory only
	ttl    time.Duration
	now    func() time.Time

	mu     sync.Mutex
	cache  map[string]cacheEntry
	asking map[string]*inFlight
}

type inFlight struct {
	done chan struct{}
	e    cacheEntry
}

type cacheEntry struct {
	Latest string    `json:"latest,omitempty"`
	At     time.Time `json:"at"`
}

// NewChecker creates a Checker with DefaultTTL (6 hours) and optional JSON
// cache persistence at cacheFile. A nil lookup disables outbound requests.
func NewChecker(lookup Lookup, cacheFile string) *Checker {
	return NewCheckerWithTTL(lookup, cacheFile, DefaultTTL)
}

// NewCheckerWithTTL creates a Checker with the given cache TTL (defaulting to
// DefaultTTL when ttl <= 0) and optional JSON persistence at cacheFile.
func NewCheckerWithTTL(lookup Lookup, cacheFile string, ttl time.Duration) *Checker {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	c := &Checker{
		lookup: lookup,
		file:   cacheFile,
		ttl:    ttl,
		now:    time.Now,
		cache:  make(map[string]cacheEntry),
		asking: make(map[string]*inFlight),
	}
	if cacheFile != "" {
		var loaded map[string]cacheEntry
		if err := loadCacheFile(cacheFile, &loaded); err != nil {
			slog.Warn("cliupdate: reading cache", "file", cacheFile, "err", err)
		}
		maps.Copy(c.cache, loaded)
	}
	return c
}

// Check returns the update Status for provider's CLI installed at version
// installed using install info in. When force is true, any fresh cached entry
// is bypassed (though concurrent checks for the same key still share one
// in-flight lookup). Lookup failures are silent and preserve any prior Latest.
func (c *Checker) Check(ctx context.Context, provider, installed string, in Install, force bool) Status {
	st := Status{
		Provider:  provider,
		Installed: installed,
		Command:   slices.Clone(in.Command),
		Manual:    in.Manual,
	}
	if c.lookup == nil || in.Source.URL == "" {
		return st
	}
	e := c.latest(ctx, provider+" "+in.Source.URL, in.Source, force)
	st.Latest = e.Latest
	st.Checked = e.At
	newer, known := Newer(installed, e.Latest)
	st.Available = newer && known
	return st
}

// CheckHost is like Check and tags the returned Status with hostID and hostName.
func (c *Checker) CheckHost(ctx context.Context, hostID, hostName, provider, installed string, in Install, force bool) Status {
	st := c.Check(ctx, provider, installed, in, force)
	st.HostID = hostID
	st.HostName = hostName
	return st
}

func (c *Checker) latest(ctx context.Context, key string, s Source, force bool) cacheEntry {
	c.mu.Lock()
	a := c.asking[key]
	if a == nil {
		e, known := c.cache[key]
		if known && !force && c.now().Sub(e.At) < c.ttl {
			c.mu.Unlock()
			return e
		}
		a = &inFlight{done: make(chan struct{}), e: e}
		c.asking[key] = a
		// Detach from a single caller's cancellation so other concurrent
		// waiters still receive the lookup result.
		go c.ask(context.WithoutCancel(ctx), key, s, a)
	}
	c.mu.Unlock()

	select {
	case <-a.done:
		return a.e
	case <-ctx.Done():
		return cacheEntry{}
	}
}

func (c *Checker) ask(ctx context.Context, key string, s Source, a *inFlight) {
	latest, err := c.lookup.Latest(ctx, s)
	if err != nil {
		slog.Info("cliupdate: source lookup failed", "url", s.URL, "err", err)
		latest = a.e.Latest
	}
	e := cacheEntry{Latest: latest, At: c.now()}

	c.mu.Lock()
	c.cache[key] = e
	if c.file != "" {
		if err := writeCacheFile(c.file, c.cache); err != nil {
			slog.Warn("cliupdate: writing cache", "file", c.file, "err", err)
		}
	}
	a.e = e
	delete(c.asking, key)
	c.mu.Unlock()
	close(a.done)
}

func loadCacheFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func writeCacheFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	defer os.Remove(tmpName)

	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
