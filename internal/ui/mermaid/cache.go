package mermaid

import (
	"container/list"
	"context"
	"crypto/sha256"
	"sync"
	"time"
)

// defaultCacheEntries bounds the package's default cache.
const defaultCacheEntries = 64

// defaultCache serves blocks whose Options name no Cache.
var defaultCache = NewCache(defaultCacheEntries)

// cacheKey is a source in a theme on a local calendar day (Gantt charts
// place their "today" marker from the local date).
type cacheKey struct {
	src, theme [sha256.Size]byte
	day        int
}

func keyOf(src, css string) cacheKey {
	return keyAt(src, css, time.Now())
}

func keyAt(src, css string, now time.Time) cacheKey {
	y, m, d := now.Date()
	return cacheKey{
		src:   sha256.Sum256([]byte(src)),
		theme: sha256.Sum256([]byte(css)),
		day:   y*10000 + int(m)*100 + d,
	}
}

type cacheEntry struct {
	key cacheKey
	res RenderResult
}

// Cache is a bounded LRU of finished renders, safe for concurrent use.
// Parsed SVGs are immutable, so views share them.
type Cache struct {
	mu    sync.Mutex
	max   int
	order *list.List // front is most recent
	items map[cacheKey]*list.Element
}

// NewCache makes a cache of at most maxEntries renders (64 when <= 0).
func NewCache(maxEntries int) *Cache {
	if maxEntries <= 0 {
		maxEntries = defaultCacheEntries
	}
	return &Cache{max: maxEntries, order: list.New(), items: make(map[cacheKey]*list.Element)}
}

// Len returns how many renders the cache holds.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

func (c *Cache) get(k cacheKey) (RenderResult, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.items[k]
	if !ok {
		return RenderResult{}, false
	}
	c.order.MoveToFront(e)
	return e.Value.(*cacheEntry).res, true
}

func (c *Cache) put(k cacheKey, res RenderResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		e.Value.(*cacheEntry).res = res
		c.order.MoveToFront(e)
		return
	}
	c.items[k] = c.order.PushFront(&cacheEntry{key: k, res: res})
	for c.order.Len() > c.max {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*cacheEntry).key)
	}
}

// renderCached renders src through the cache, keeping only final results.
func (c *Cache) renderCached(ctx context.Context, src, css string) RenderResult {
	k := keyOf(src, css)
	if res, ok := c.get(k); ok {
		return res
	}
	res, final := render(ctx, src, css)
	if final {
		c.put(k, res)
	}
	return res
}
