//go:build !android && !ios

package main

import (
	"context"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	rosterDefaultCallTimeout = 5 * time.Second
	rosterParallel           = 4
	// rosterMissingBackoff is how long a Captain whose host lacks
	// captain.crewList (a permanent RPC error) is skipped.
	rosterMissingBackoff = 10 * time.Minute
)

// rosterSync fetches Captain crew rosters (captain.crewList) off the hint
// refresher loop: one sweep at a time with a trailing re-run for triggers
// that arrive mid-sweep, bounded parallel calls with a per-call timeout, a
// back-off for hosts without the method, and a generation check on apply.
type rosterSync struct {
	b  *clientBackend
	st *state.AppState

	mu       sync.Mutex
	running  bool
	queued   []protocol.Thread
	hasQueue bool
	skipTill map[string]time.Time
}

// rosterSyncFor returns the backend's roster fetcher for st.
func (b *clientBackend) rosterSyncFor(st *state.AppState) *rosterSync {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rosters == nil || b.rosters.st != st {
		b.rosters = &rosterSync{b: b, st: st, skipTill: make(map[string]time.Time)}
	}
	return b.rosters
}

// trigger asks for the rosters of captains to be refreshed and returns at
// once. A trigger during a sweep queues one trailing sweep with the latest
// Captain list.
func (r *rosterSync) trigger(captains []protocol.Thread) {
	r.mu.Lock()
	r.queued, r.hasQueue = captains, true
	if r.running {
		r.mu.Unlock()
		return
	}
	r.running = true
	r.mu.Unlock()
	go r.loop()
}

func (r *rosterSync) loop() {
	for {
		r.mu.Lock()
		if !r.hasQueue {
			r.running = false
			r.mu.Unlock()
			return
		}
		captains := r.queued
		r.queued, r.hasQueue = nil, false
		r.mu.Unlock()
		r.sweep(captains)
	}
}

func (r *rosterSync) sweep(captains []protocol.Thread) {
	cli, err := r.b.ready()
	if err != nil {
		return
	}
	gen := r.st.NextRosterGen()
	timeout := r.b.rosterCallTimeout
	if timeout <= 0 {
		timeout = rosterDefaultCallTimeout
	}
	apply := func(fetched map[string][]protocol.Thread) {
		r.b.dispatchUI(r.st, func() {
			r.st.ApplyCaptainRosters(captains, fetched, gen)
		})
	}
	// Captains without crew resolve at once; the apply also prunes rosters
	// of Captains no longer listed.
	empty := make(map[string][]protocol.Thread)
	var wg sync.WaitGroup
	slots := make(chan struct{}, rosterParallel)
	now := time.Now()
	for _, c := range captains {
		if c.Archived || c.CaptainMeta == nil || len(c.CaptainMeta.CrewIDs) == 0 {
			empty[c.ID] = nil
		}
	}
	apply(empty)
	for _, c := range captains {
		if _, done := empty[c.ID]; done {
			continue
		}
		r.mu.Lock()
		skip := now.Before(r.skipTill[c.ID])
		r.mu.Unlock()
		if skip {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func(id string) {
			defer wg.Done()
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			threads, err := r.b.listCrew(ctx, cli, id)
			if err != nil {
				if state.IsPermanentRPCError(err) {
					r.mu.Lock()
					r.skipTill[id] = time.Now().Add(rosterMissingBackoff)
					r.mu.Unlock()
				}
				return
			}
			// Each roster lands as soon as it arrives; a slow host only
			// delays its own Captain.
			apply(map[string][]protocol.Thread{id: threads})
		}(c.ID)
	}
	wg.Wait()
}
