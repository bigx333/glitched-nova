package server

import (
	"context"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/protocol"
)

// mayStartCaptain keeps new Captains inside sandboxes that this hub manages. An
// empty hostID is this machine. except is a thread there that becomes the
// Captain. Captains that already run elsewhere are left alone.
func (s *Server) mayStartCaptain(ctx context.Context, hostID, except string) error {
	if !s.isRemoteHost(hostID) {
		if s.onManagedSandbox() {
			return nil // The hub that manages this sandbox has decided.
		}
	} else if s.managesSandbox(ctx, hostID) {
		return s.noCrewOn(ctx, hostID, except)
	}
	return refuse(protocol.ErrCodeForbidden, "A Captain can't run on %s. New Captains only run in a cloud or Docker sandbox that Nova manages. Choose a new or an existing sandbox instead.", s.machineName(ctx, hostID))
}

// placements keep Captains and crew that start at once off the same VM. A lock
// covers the check and the note of who goes there. It is not held while a machine
// makes the thread, which can take long.
type placements struct {
	locks    *orchestrator.KeyedLock // by host ID
	mu       sync.Mutex
	arrivals map[string][]*arrival // by host ID
}

// arrival is a thread that its machine or the hub's record may not have yet.
type arrival struct {
	crew  bool // or else a Captain
	since time.Time
}

func newPlacements() *placements {
	return &placements{locks: orchestrator.NewKeyedLock(), arrivals: map[string][]*arrival{}}
}

// place notes that crew, or else a Captain, go to hostID if check lets them. The note lasts until done, when the thread is on record.
func (pl *placements) place(hostID string, crew bool, check func() error) (done func(), err error) {
	defer pl.locks.Lock(hostID)()
	if err := check(); err != nil {
		return func() {}, err
	}
	a := &arrival{crew: crew, since: time.Now()}
	pl.mu.Lock()
	defer pl.mu.Unlock()
	pl.arrivals[hostID] = append(pl.arrivals[hostID], a)
	return func() {
		pl.mu.Lock()
		defer pl.mu.Unlock()
		pl.arrivals[hostID] = slices.DeleteFunc(pl.arrivals[hostID], func(b *arrival) bool { return a == b })
		if len(pl.arrivals[hostID]) == 0 {
			delete(pl.arrivals, hostID)
		}
	}, nil
}

// arriving reports whether crew, or else a Captain, go to hostID now. One that
// takes too long no longer counts.
func (pl *placements) arriving(hostID string, crew bool) bool {
	pl.mu.Lock()
	defer pl.mu.Unlock()
	return slices.ContainsFunc(pl.arrivals[hostID], func(a *arrival) bool { return a.crew == crew && time.Since(a.since) < captainMakeLimit })
}

// placeCaptain is mayStartCaptain for a Captain that starts now.
func (s *Server) placeCaptain(ctx context.Context, hostID, except string) (done func(), err error) {
	return s.placements.place(hostID, false, func() error { return s.mayStartCaptain(ctx, hostID, except) })
}
