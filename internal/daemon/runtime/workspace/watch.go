package workspace

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultWatchDebounce coalesces rapid filesystem bursts (100ms).
	DefaultWatchDebounce = 100 * time.Millisecond
	// DefaultWatchMaxBurst caps continuous debounce deferral (1s).
	DefaultWatchMaxBurst = 1 * time.Second
	// DefaultMaxWatchDirs caps tracked directories per root before entering overflow mode.
	DefaultMaxWatchDirs = 8_000
	// DefaultWatchRepairInterval triggers periodic full repair scans on overflowed trees.
	DefaultWatchRepairInterval = 120 * time.Second
	// DefaultWatchScanInterval is the fast polling tick for non-overflowed roots.
	DefaultWatchScanInterval = 75 * time.Millisecond
)

// WatchOption configures an FsWatchHub.
type WatchOption func(*FsWatchHub)

// WithWatchDebounce overrides the 100ms debounce window.
func WithWatchDebounce(d time.Duration) WatchOption {
	return func(h *FsWatchHub) {
		if d > 0 {
			h.debounce = d
		}
	}
}

// WithWatchMaxBurst overrides the 1s max burst window.
func WithWatchMaxBurst(d time.Duration) WatchOption {
	return func(h *FsWatchHub) {
		if d > 0 {
			h.maxBurst = d
		}
	}
}

// WithMaxWatchDirs overrides the 8,000 directory cap.
func WithMaxWatchDirs(n int) WatchOption {
	return func(h *FsWatchHub) {
		if n > 0 {
			h.maxDirs = n
		}
	}
}

// WithWatchRepairInterval overrides the 120s repair scan interval.
func WithWatchRepairInterval(d time.Duration) WatchOption {
	return func(h *FsWatchHub) {
		if d > 0 {
			h.repairInterval = d
		}
	}
}

// WithWatchScanInterval overrides the fast scan interval.
func WithWatchScanInterval(d time.Duration) WatchOption {
	return func(h *FsWatchHub) {
		if d > 0 {
			h.scanInterval = d
		}
	}
}

type fileSig struct {
	size    int64
	modUnix int64
	isDir   bool
}

type watchRoot struct {
	rootPath   string
	subs       map[*WatchSubscription]struct{}
	snapshot   map[string]fileSig
	dirCount   int
	overflow   bool
	lastRepair time.Time

	pending    map[string]struct{}
	firstEvent time.Time
	lastEvent  time.Time
}

// WatchSubscription receives debounced FSChangeDelta notifications for one root.
type WatchSubscription struct {
	hub      *FsWatchHub
	rootPath string
	ch       chan protocol.FSChangeDelta
	once     sync.Once
	sendMu   sync.Mutex
	closed   bool
}

func (s *WatchSubscription) closeCh() {
	s.sendMu.Lock()
	if !s.closed {
		s.closed = true
		close(s.ch)
	}
	s.sendMu.Unlock()
}

func (s *WatchSubscription) deliver(delta protocol.FSChangeDelta) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.ch <- delta:
	default:
		select {
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- delta:
		default:
		}
	}
}

// Events returns the debounced change stream for this watch subscription.
func (s *WatchSubscription) Events() <-chan protocol.FSChangeDelta {
	return s.ch
}

// Close unsubscribes from the FsWatchHub.
func (s *WatchSubscription) Close() {
	s.once.Do(func() {
		s.hub.unwatch(s)
	})
}

// FsWatchHub coordinates shared filesystem watches across workspaces in a single
// headless goroutine with 100ms debounce, 1s max burst, 8,000 dir cap, and
// 120s repair ticks. It requires no GUI runtime or OS FSEvents app loop.
type FsWatchHub struct {
	debounce       time.Duration
	maxBurst       time.Duration
	maxDirs        int
	repairInterval time.Duration
	scanInterval   time.Duration

	mu     sync.Mutex
	closed bool
	roots  map[string]*watchRoot

	wake   chan struct{}
	stop   chan struct{}
	done   chan struct{}
}

// NewFsWatchHub creates and starts a shared headless FsWatchHub.
func NewFsWatchHub(opts ...WatchOption) *FsWatchHub {
	h := &FsWatchHub{
		debounce:       DefaultWatchDebounce,
		maxBurst:       DefaultWatchMaxBurst,
		maxDirs:        DefaultMaxWatchDirs,
		repairInterval: DefaultWatchRepairInterval,
		scanInterval:   DefaultWatchScanInterval,
		roots:          make(map[string]*watchRoot),
		wake:           make(chan struct{}, 1),
		stop:           make(chan struct{}),
		done:           make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	go h.loop()
	return h
}

// Watch registers a shared watch subscription on rootPath. Multiple subscribers
// to the same canonical root share one directory scan entry.
func (h *FsWatchHub) Watch(rootPath string) (*WatchSubscription, error) {
	canon, err := filepath.EvalSymlinks(rootPath)
	if err != nil {
		return nil, err
	}
	canon = filepath.Clean(canon)
	info, err := os.Stat(canon)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, os.ErrInvalid
	}

	sub := &WatchSubscription{
		hub:      h,
		rootPath: canon,
		ch:       make(chan protocol.FSChangeDelta, 32),
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		sub.closeCh()
		return sub, nil
	}
	wr, ok := h.roots[canon]
	if !ok {
		snap, dirs, overflow := scanTree(canon, h.maxDirs)
		wr = &watchRoot{
			rootPath:   canon,
			subs:       make(map[*WatchSubscription]struct{}),
			snapshot:   snap,
			dirCount:   dirs,
			overflow:   overflow,
			lastRepair: time.Now(),
			pending:    make(map[string]struct{}),
		}
		h.roots[canon] = wr
	}
	wr.subs[sub] = struct{}{}
	h.mu.Unlock()

	h.signal()
	return sub, nil
}

// Notify injects known changed relative paths (e.g. from internal daemon writes
// or tests) into the hub's debounce/burst coalescer immediately.
func (h *FsWatchHub) Notify(rootPath string, relPaths ...string) {
	canon := canonicalEval(rootPath)
	now := time.Now()
	h.mu.Lock()
	wr, ok := h.roots[canon]
	if ok && !h.closed {
		if len(wr.pending) == 0 {
			wr.firstEvent = now
		}
		wr.lastEvent = now
		for _, p := range relPaths {
			p = filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(p), "/"))
			if p != "" {
				wr.pending[p] = struct{}{}
			}
		}
	}
	h.mu.Unlock()
	if ok {
		h.signal()
	}
}

// WatchedRootCount returns the number of distinct active watched roots.
func (h *FsWatchHub) WatchedRootCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.roots)
}

func (h *FsWatchHub) unwatch(sub *WatchSubscription) {
	h.mu.Lock()
	if wr, ok := h.roots[sub.rootPath]; ok {
		delete(wr.subs, sub)
		if len(wr.subs) == 0 {
			delete(h.roots, sub.rootPath)
		}
	}
	h.mu.Unlock()
	sub.closeCh()
}

// Close shuts down the FsWatchHub and closes all active subscriptions.
func (h *FsWatchHub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	var subs []*WatchSubscription
	for _, wr := range h.roots {
		for s := range wr.subs {
			subs = append(subs, s)
		}
	}
	h.roots = make(map[string]*watchRoot)
	h.mu.Unlock()

	close(h.stop)
	<-h.done
	for _, s := range subs {
		s.closeCh()
	}
}

func (h *FsWatchHub) signal() {
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *FsWatchHub) loop() {
	defer close(h.done)
	ticker := time.NewTicker(h.scanInterval)
	defer ticker.Stop()

	for {
		select {
		case <-h.stop:
			return
		case <-ticker.C:
			h.tick(time.Now())
		case <-h.wake:
			h.flushDue(time.Now())
		}
	}
}

func (h *FsWatchHub) tick(now time.Time) {
	// Snapshot root paths to scan without holding mutex during disk I/O.
	type scanTask struct {
		rootPath   string
		overflow   bool
		lastRepair time.Time
	}
	h.mu.Lock()
	tasks := make([]scanTask, 0, len(h.roots))
	for _, wr := range h.roots {
		tasks = append(tasks, scanTask{
			rootPath:   wr.rootPath,
			overflow:   wr.overflow,
			lastRepair: wr.lastRepair,
		})
	}
	h.mu.Unlock()

	for _, task := range tasks {
		// Overflowed roots only run full scans on the 120s repair tick.
		if task.overflow && now.Sub(task.lastRepair) < h.repairInterval {
			continue
		}
		snap, dirs, overflow := scanTree(task.rootPath, h.maxDirs)

		h.mu.Lock()
		wr, ok := h.roots[task.rootPath]
		if !ok {
			h.mu.Unlock()
			continue
		}
		changed := diffSnapshots(wr.snapshot, snap)
		wr.snapshot = snap
		wr.dirCount = dirs
		wr.overflow = overflow
		if overflow || now.Sub(wr.lastRepair) >= h.repairInterval {
			wr.lastRepair = now
		}
		if len(changed) > 0 || overflow {
			if len(wr.pending) == 0 {
				wr.firstEvent = now
			}
			wr.lastEvent = now
			for _, p := range changed {
				wr.pending[p] = struct{}{}
			}
		}
		h.mu.Unlock()
	}

	h.flushDue(now)
}

func (h *FsWatchHub) flushDue(now time.Time) {
	type delivery struct {
		subs  []*WatchSubscription
		delta protocol.FSChangeDelta
	}
	var deliveries []delivery

	h.mu.Lock()
	for _, wr := range h.roots {
		if len(wr.pending) == 0 && !wr.overflow {
			continue
		}
		if len(wr.pending) == 0 {
			continue
		}
		quietElapsed := now.Sub(wr.lastEvent) >= h.debounce
		burstElapsed := now.Sub(wr.firstEvent) >= h.maxBurst
		if !quietElapsed && !burstElapsed {
			continue
		}
		paths := make([]string, 0, len(wr.pending))
		for p := range wr.pending {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		wr.pending = make(map[string]struct{})
		wr.firstEvent = time.Time{}
		wr.lastEvent = time.Time{}

		subs := make([]*WatchSubscription, 0, len(wr.subs))
		for s := range wr.subs {
			subs = append(subs, s)
		}
		deliveries = append(deliveries, delivery{
			subs: subs,
			delta: protocol.FSChangeDelta{
				RootPath: wr.rootPath,
				Paths:    paths,
				Overflow: wr.overflow,
			},
		})
	}
	h.mu.Unlock()

	for _, d := range deliveries {
		for _, sub := range d.subs {
			sub.deliver(d.delta)
		}
	}
}

func scanTree(root string, maxDirs int) (map[string]fileSig, int, bool) {
	snap := make(map[string]fileSig, 128)
	dirs := 0
	overflow := false
	skipDirs := map[string]bool{
		".git":         true,
		"node_modules": true,
		".cache":       true,
	}

	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == root {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] || isForbiddenSegment(d.Name()) {
				return filepath.SkipDir
			}
			dirs++
			if dirs > maxDirs {
				overflow = true
				return fs.SkipAll
			}
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			return nil
		}
		snap[filepath.ToSlash(rel)] = fileSig{
			size:    info.Size(),
			modUnix: info.ModTime().UnixNano(),
			isDir:   d.IsDir(),
		}
		return nil
	})
	return snap, dirs, overflow
}

func diffSnapshots(prev, cur map[string]fileSig) []string {
	var changed []string
	for p, sig := range cur {
		old, ok := prev[p]
		if !ok || old != sig {
			changed = append(changed, p)
		}
	}
	for p := range prev {
		if _, ok := cur[p]; !ok {
			changed = append(changed, p)
		}
	}
	return changed
}
