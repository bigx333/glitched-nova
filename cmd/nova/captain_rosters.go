package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	rosterDefaultCallTimeout = 5 * time.Second
	rosterParallel           = 4
	// rosterSlotHold is how long one call may hold a parallel slot. A call
	// still waiting after that keeps running (up to its timeout) but frees
	// the slot, so a hung host can't starve other Captains' fetches.
	rosterSlotHold = 750 * time.Millisecond
	// rosterMissingBackoff skips a host that answered "unknown RPC method".
	rosterMissingBackoff = 10 * time.Minute
)

// rosterTarget is the part of a Captain a roster sweep needs, copied off the
// Captain list before that list is handed to the UI thread (which updates
// Captains in place).
type rosterTarget struct {
	id, hostID string
	hasCrew    bool
}

// rosterTargets copies what a sweep needs from captains. Call it before the
// list is dispatched to the UI.
func rosterTargets(captains []protocol.Thread) []rosterTarget {
	out := make([]rosterTarget, 0, len(captains))
	for _, c := range captains {
		out = append(out, rosterTarget{
			id:      c.ID,
			hostID:  c.HostID,
			hasCrew: !c.Archived && c.CaptainMeta != nil && len(c.CaptainMeta.CrewIDs) > 0,
		})
	}
	return out
}

// rosterSync fetches Captain crew rosters (captain.crewList) off the hint
// refresher loop: one sweep at a time with a trailing re-run for triggers
// that arrive mid-sweep, bounded parallel calls with a per-call timeout,
// failed Captains launched last, a mute for hosts without the method, and a
// generation check on apply.
type rosterSync struct {
	b  *clientBackend
	st *state.AppState

	mu          sync.Mutex
	running     bool
	queued      []rosterTarget
	queuedEpoch uint64
	hasQueue    bool
	// epoch is the newest hub epoch (state.HubEpoch) a trigger carried;
	// triggers from an older epoch belong to the previous hub.
	epoch uint64
	// failed marks Captains whose last fetch failed so they launch after
	// healthy ones; they are still asked on every sweep.
	failed map[string]bool
	// inflight marks Captains with a crewList call outstanding (possibly
	// from an earlier sweep); they aren't asked again until it returns.
	inflight map[string]bool
	// stale marks in-flight Captains a sweep had to skip: their answer may
	// predate the change that sweep was for, so they're asked once more when
	// the call returns.
	stale map[string]bool
	// lastTargets/lastEpoch are the latest accepted trigger's, for those
	// follow-ups.
	lastTargets []rosterTarget
	lastEpoch   uint64
	// followUpHook runs between deciding a follow-up and making it (tests).
	followUpHook func()
	// missingAt skips a host until then after "unknown RPC method".
	missingAt map[string]time.Time
	// backoffGen counts back-off resets; a sweep mutes a host only if no
	// reset happened since it started.
	backoffGen uint64
}

// rosterSyncFor returns the backend's roster fetcher for st.
func (b *clientBackend) rosterSyncFor(st *state.AppState) *rosterSync {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rosters == nil || b.rosters.st != st {
		b.rosters = &rosterSync{b: b, st: st, inflight: make(map[string]bool), stale: make(map[string]bool)}
		b.rosters.clearBackoffsLocked()
	}
	return b.rosters
}

func (r *rosterSync) clearBackoffsLocked() {
	r.backoffGen++
	r.failed = make(map[string]bool)
	r.missingAt = make(map[string]time.Time)
}

// resetBackoffs forgets every back-off (reconnect: the host may have been
// upgraded or come back).
func (r *rosterSync) resetBackoffs() {
	r.mu.Lock()
	r.clearBackoffsLocked()
	r.mu.Unlock()
}

// trigger asks for the targets' rosters to be refreshed and returns at once
// (when no target has crew, after resolving them inline: no calls are made).
// epoch is state.HubEpoch taken before the Captain list was fetched; a
// trigger from an older hub is dropped, and a newer hub clears back-offs.
// A trigger during a sweep queues one trailing sweep with the latest list.
func (r *rosterSync) trigger(targets []rosterTarget, epoch uint64) {
	r.mu.Lock()
	if epoch < r.epoch {
		r.mu.Unlock()
		return
	}
	if epoch > r.epoch {
		r.epoch = epoch
		r.clearBackoffsLocked()
	}
	r.queued, r.queuedEpoch, r.hasQueue = targets, epoch, true
	r.lastTargets, r.lastEpoch = targets, epoch
	if r.running {
		r.mu.Unlock()
		return
	}
	r.running = true
	if slices.ContainsFunc(targets, func(t rosterTarget) bool { return t.hasCrew }) {
		r.mu.Unlock()
		go r.loop()
		return
	}
	// No crew to fetch: resolve inline so nothing writes to the AppState
	// after the caller returns (headless callers apply on their own
	// goroutine).
	r.queued, r.hasQueue = nil, false
	bgen := r.backoffGen
	r.mu.Unlock()
	if epoch == r.st.HubEpoch() {
		r.sweep(targets, bgen)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasQueue {
		go r.loop()
		return
	}
	r.running = false
}

func (r *rosterSync) loop() {
	for {
		r.mu.Lock()
		if !r.hasQueue {
			r.running = false
			r.mu.Unlock()
			return
		}
		targets, epoch, bgen := r.queued, r.queuedEpoch, r.backoffGen
		r.queued, r.hasQueue = nil, false
		r.mu.Unlock()
		// A list queued before a hub switch names the old hub's Captains.
		if epoch != r.st.HubEpoch() {
			continue
		}
		r.sweep(targets, bgen)
	}
}

// sweep fetches the due targets' rosters. bgen is backoffGen when the sweep
// was taken off the queue.
func (r *rosterSync) sweep(targets []rosterTarget, bgen uint64) {
	cli, err := r.b.ready()
	if err != nil {
		return
	}
	gen, reqs := r.st.NextRosterGen(), r.st.RequestsSeq()
	timeout := r.b.rosterCallTimeout
	if timeout <= 0 {
		timeout = rosterDefaultCallTimeout
	}
	listed := listedThreads(targets)
	// Captains without crew resolve at once; the apply also prunes rosters
	// of Captains no longer listed.
	empty, due := r.dueTargets(targets, time.Now())
	r.apply(listed, empty, gen, reqs)

	// The sweep ends when its slots drain, not when every call returns: a
	// call past rosterSlotHold keeps running on its own (the Captain stays in
	// inflight) and still applies a late success.
	slots := make(chan struct{}, rosterParallel)
	for _, t := range due {
		slots <- struct{}{}
		go func(t rosterTarget) {
			var once sync.Once
			free := func() { once.Do(func() { <-slots }) }
			defer free()
			hold := time.AfterFunc(rosterSlotHold, free)
			defer hold.Stop()
			r.fetch(cli, t, listed, gen, reqs, bgen, timeout)
		}(t)
	}
	for range rosterParallel {
		slots <- struct{}{}
	}
}

// fetch asks for t's roster, records the outcome and applies a success. If a
// sweep skipped t meanwhile (stale), it asks once more with the latest
// trigger's list; t stays in flight until the last call returns. reqs is
// RequestsSeq taken with gen.
func (r *rosterSync) fetch(cli *client.Client, t rosterTarget, listed []protocol.Thread, gen, reqs, bgen uint64, timeout time.Duration) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		threads, err := r.b.listCrew(ctx, cli, t.id)
		cancel()
		r.mu.Lock()
		switch {
		case err == nil:
			delete(r.failed, t.id)
		case !isUnknownMethod(err):
			r.failed[t.id] = true
		case r.backoffGen == bgen:
			// Not if back-offs were reset mid-call (reconnect or new hub):
			// this answer predates that.
			r.missingAt[t.hostID] = time.Now().Add(rosterMissingBackoff)
		}
		next, again := r.followUpLocked(t.id)
		var nextListed []protocol.Thread
		var nextGen, nextReqs uint64
		if again {
			// The generation is taken with the list, under the lock, so a
			// later trigger's sweep always gets a newer one.
			nextListed, nextGen, nextReqs, bgen = listedThreads(r.lastTargets), r.st.NextRosterGen(), r.st.RequestsSeq(), r.backoffGen
		} else {
			delete(r.inflight, t.id)
		}
		r.mu.Unlock()
		if err == nil {
			// Each roster lands as soon as it arrives, so a slow host only
			// delays its own Captains.
			r.apply(listed, map[string][]protocol.Thread{t.id: threads}, gen, reqs)
		}
		if !again {
			return
		}
		if r.followUpHook != nil {
			r.followUpHook()
		}
		t, listed, gen, reqs = next, nextListed, nextGen, nextReqs
	}
}

// followUpLocked clears id's stale mark and reports whether to ask again:
// only while id is still listed with crew, on the current hub, on a host
// that isn't muted.
func (r *rosterSync) followUpLocked(id string) (rosterTarget, bool) {
	if !r.stale[id] {
		return rosterTarget{}, false
	}
	delete(r.stale, id)
	if r.lastEpoch != r.st.HubEpoch() {
		return rosterTarget{}, false
	}
	for _, t := range r.lastTargets {
		if t.id == id {
			return t, t.hasCrew && !time.Now().Before(r.missingAt[t.hostID])
		}
	}
	return rosterTarget{}, false
}

func (r *rosterSync) apply(listed []protocol.Thread, fetched map[string][]protocol.Thread, gen, reqs uint64) {
	r.b.dispatchUIQuiet(r.st, func() {
		r.st.ApplyCaptainRosters(listed, fetched, gen, reqs)
	})
}

func listedThreads(targets []rosterTarget) []protocol.Thread {
	out := make([]protocol.Thread, 0, len(targets))
	for _, t := range targets {
		out = append(out, protocol.Thread{ID: t.id})
	}
	return out
}

// dueTargets splits targets into Captains without crew (resolved empty) and
// Captains to fetch now (marked in flight), skipping muted hosts and
// Captains whose earlier call is still outstanding; Captains that failed last
// time come last so healthy ones get slots first.
func (r *rosterSync) dueTargets(targets []rosterTarget, now time.Time) (map[string][]protocol.Thread, []rosterTarget) {
	empty := make(map[string][]protocol.Thread)
	var due []rosterTarget
	listed := make(map[string]bool, len(targets))
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range targets {
		listed[t.id] = true
		switch {
		case !t.hasCrew:
			empty[t.id] = nil
		case now.Before(r.missingAt[t.hostID]):
		case r.inflight[t.id]:
			r.stale[t.id] = true
		default:
			due = append(due, t)
			r.inflight[t.id] = true
		}
	}
	for id := range r.failed {
		if !listed[id] {
			delete(r.failed, id)
		}
	}
	slices.SortStableFunc(due, func(a, b rosterTarget) int {
		switch fa, fb := r.failed[a.id], r.failed[b.id]; {
		case fa == fb:
			return 0
		case fb:
			return -1
		default:
			return 1
		}
	})
	return empty, due
}

// isUnknownMethod reports the hub's (or a proxied host's) answer for an RPC
// method it doesn't have.
func isUnknownMethod(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound &&
		strings.Contains(rpcErr.Message, "unknown RPC method")
}
