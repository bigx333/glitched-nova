//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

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
	// rosterRetryBackoff skips a Captain whose last fetch failed or timed out.
	rosterRetryBackoff = 45 * time.Second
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
// back-offs for failing Captains and for hosts without the method, and a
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
	// retryAt skips a Captain until then after a failed fetch; failed marks
	// Captains whose last fetch failed so they launch after healthy ones.
	retryAt map[string]time.Time
	failed  map[string]bool
	// missingAt skips a host until then after "unknown RPC method".
	missingAt map[string]time.Time
	// backoffGen counts back-off resets; a sweep records failures only if
	// no reset happened since it started.
	backoffGen uint64
	// lastTargets/lastEpoch are the latest trigger's; retryTimer re-triggers
	// them once when the earliest back-off among them ends.
	lastTargets []rosterTarget
	lastEpoch   uint64
	retryTimer  *time.Timer
}

// rosterSyncFor returns the backend's roster fetcher for st.
func (b *clientBackend) rosterSyncFor(st *state.AppState) *rosterSync {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.rosters == nil || b.rosters.st != st {
		b.rosters = &rosterSync{b: b, st: st}
		b.rosters.clearBackoffsLocked()
	}
	return b.rosters
}

func (r *rosterSync) clearBackoffsLocked() {
	r.backoffGen++
	r.retryAt = make(map[string]time.Time)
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

// trigger asks for the targets' rosters to be refreshed and returns at once.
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
	r.stopRetryLocked()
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
			r.scheduleRetryLocked()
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

func (r *rosterSync) stopRetryLocked() {
	if r.retryTimer != nil {
		r.retryTimer.Stop()
		r.retryTimer = nil
	}
}

// scheduleRetryLocked arms one timer for the earliest back-off among the
// latest targets; nothing is armed while no Captain is backed off.
func (r *rosterSync) scheduleRetryLocked() {
	r.stopRetryLocked()
	var at time.Time
	for _, t := range r.lastTargets {
		if until, ok := r.retryAt[t.id]; ok && t.hasCrew && (at.IsZero() || until.Before(at)) {
			at = until
		}
	}
	if at.IsZero() {
		return
	}
	targets, epoch := r.lastTargets, r.lastEpoch
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(at), func() {
		r.mu.Lock()
		if r.retryTimer != timer {
			r.mu.Unlock()
			return
		}
		r.retryTimer = nil
		r.mu.Unlock()
		if epoch != r.st.HubEpoch() {
			return
		}
		r.trigger(targets, epoch)
	})
	r.retryTimer = timer
}

// sweep fetches the due targets' rosters. bgen is backoffGen when the sweep
// was taken off the queue.
func (r *rosterSync) sweep(targets []rosterTarget, bgen uint64) {
	cli, err := r.b.ready()
	if err != nil {
		return
	}
	gen := r.st.NextRosterGen()
	timeout := r.b.rosterCallTimeout
	if timeout <= 0 {
		timeout = rosterDefaultCallTimeout
	}
	listed := make([]protocol.Thread, 0, len(targets))
	for _, t := range targets {
		listed = append(listed, protocol.Thread{ID: t.id})
	}
	apply := func(fetched map[string][]protocol.Thread) {
		r.b.dispatchUI(r.st, func() {
			r.st.ApplyCaptainRosters(listed, fetched, gen)
		})
	}
	// Captains without crew resolve at once; the apply also prunes rosters
	// of Captains no longer listed.
	empty, due := r.dueTargets(targets, time.Now())
	apply(empty)

	var wg sync.WaitGroup
	slots := make(chan struct{}, rosterParallel)
	for _, t := range due {
		wg.Add(1)
		slots <- struct{}{}
		go func(t rosterTarget) {
			defer wg.Done()
			var once sync.Once
			free := func() { once.Do(func() { <-slots }) }
			defer free()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			type result struct {
				threads []protocol.Thread
				err     error
			}
			done := make(chan result, 1)
			go func() {
				threads, err := r.b.listCrew(ctx, cli, t.id)
				done <- result{threads, err}
			}()
			var res result
			select {
			case res = <-done:
			case <-time.After(rosterSlotHold):
				free()
				res = <-done
			}
			r.mu.Lock()
			switch {
			case res.err == nil:
				delete(r.failed, t.id)
				delete(r.retryAt, t.id)
			case r.backoffGen != bgen:
				// Back-offs were reset mid-sweep (reconnect or new hub);
				// this failure predates that.
			case isUnknownMethod(res.err):
				r.missingAt[t.hostID] = time.Now().Add(rosterMissingBackoff)
			default:
				r.failed[t.id] = true
				r.retryAt[t.id] = time.Now().Add(r.retryBackoff())
			}
			r.mu.Unlock()
			if res.err != nil {
				return
			}
			// Each roster lands as soon as it arrives, so a slow host only
			// delays its own Captains.
			apply(map[string][]protocol.Thread{t.id: res.threads})
		}(t)
	}
	wg.Wait()
}

// dueTargets splits targets into Captains without crew (resolved empty) and
// Captains to fetch now, skipping backed-off ones; Captains that failed last
// time come last so healthy ones get slots first.
func (r *rosterSync) dueTargets(targets []rosterTarget, now time.Time) (map[string][]protocol.Thread, []rosterTarget) {
	empty := make(map[string][]protocol.Thread)
	var due []rosterTarget
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range targets {
		switch {
		case !t.hasCrew:
			empty[t.id] = nil
		case now.Before(r.missingAt[t.hostID]), now.Before(r.retryAt[t.id]):
		default:
			due = append(due, t)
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

func (r *rosterSync) retryBackoff() time.Duration {
	if r.b.rosterRetryAfter > 0 {
		return r.b.rosterRetryAfter
	}
	return rosterRetryBackoff
}

// isUnknownMethod reports the hub's (or a proxied host's) answer for an RPC
// method it doesn't have.
func isUnknownMethod(err error) bool {
	var rpcErr *protocol.RPCError
	return errors.As(err, &rpcErr) && rpcErr.Code == protocol.ErrCodeNotFound &&
		strings.Contains(rpcErr.Message, "unknown RPC method")
}
