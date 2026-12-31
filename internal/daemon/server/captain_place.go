package server

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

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
	onVMs    sync.Map              // a *captainNote by captainAsk.key, see hold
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
	return slices.ContainsFunc(pl.arrivals[hostID], func(a *arrival) bool { return a.crew == crew && stillMade(a.since) })
}

// stillMade reports whether a thread placed at since may still be on its way.
func stillMade(since time.Time) bool { return time.Since(since) < captainMakeLimit }

// captainNote is what a VM asked for a Captain that it makes on its own. After
// it said that this is over there is no done.
type captainNote struct {
	since time.Time // no later than its arrival
	done  func()
}

// hold calls done at letGo of key or after captainMakeLimit. A key that is held
// already stays as it is, and one that was let go before is refused.
func (pl *placements) hold(key string, since time.Time, done func()) error {
	note := &captainNote{since, done}
	if old, seen := pl.onVMs.LoadOrStore(key, note); seen {
		done()
		if old.(*captainNote).done == nil {
			return refuse(protocol.ErrCodeConflict, "This Captain was given up already. Try again.")
		}
		return nil
	}
	time.AfterFunc(captainMakeLimit, func() {
		if pl.onVMs.CompareAndDelete(key, note) { // Not what came after it.
			done()
		}
	})
	return nil
}

func (pl *placements) holds(key string) bool {
	note, seen := pl.onVMs.Load(key)
	return seen && note.(*captainNote).done != nil && stillMade(note.(*captainNote).since)
}

// letGo can come before hold, if the VM didn't wait for the answer.
func (pl *placements) letGo(key string) {
	over := &captainNote{}
	if note, seen := pl.onVMs.Swap(key, over); seen && note.(*captainNote).done != nil {
		note.(*captainNote).done()
	}
	time.AfterFunc(captainMakeLimit, func() { pl.onVMs.CompareAndDelete(key, over) })
}

// placeCaptain is mayStartCaptain for a Captain that starts now. An agent on a
// managed sandbox makes one there without the hub, so that is asked first.
func (s *Server) placeCaptain(ctx context.Context, hostID, except string) (done func(), err error) {
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent && !s.isRemoteHost(hostID) && s.onManagedSandbox() {
		return s.askToPlaceCaptain(ctx)
	}
	return s.placements.place(hostID, false, func() error { return s.mayStartCaptain(ctx, hostID, except) })
}

// captainAsk is a sandbox's question whether an agent may make a Captain on it,
// and later its word that this is over.
type captainAsk struct {
	ID   string `json:"id"`
	Done bool   `json:"done,omitempty"`
}

// captainAskID is the context key of the ID for a captainAsk, if a later call to
// the hub names it.
type captainAskID struct{}

func (a captainAsk) key(hostID string) string { return hostID + " " + a.ID }

// askToPlaceCaptain asks the hub whether a Captain may start on this sandbox. The
// hub keeps crew off it until done. One of an older version can't be asked.
func (s *Server) askToPlaceCaptain(ctx context.Context) (done func(), err error) {
	id, _ := ctx.Value(captainAskID{}).(string)
	ask := captainAsk{ID: cmp.Or(id, uuid.NewString())}
	_, err = s.callHubAt(ctx, hubCaptainPath, ask)
	var rpcErr *protocol.RPCError
	code := protocol.ErrorCode("")
	if errors.As(err, &rpcErr) {
		code = rpcErr.Code
	}
	if errors.Is(err, errNotManaged) {
		return func() {}, refuse(protocol.ErrCodeForbidden, "The Nova hub doesn't manage this machine now, so no Captain can be created here. The user can check it under Machines in the Nova app.")
	}
	if code == protocol.ErrCodeUnsupported {
		return func() {}, nil
	}
	done = func() {
		ask.Done = true
		_, _ = s.callHubAt(context.WithoutCancel(ctx), hubCaptainPath, ask)
	}
	if code == protocol.ErrCodeUnavailable {
		return done, captainNeedsHub() // It may have heard the question all the same.
	}
	return done, err
}

// answerCaptainAsk is the hub's side of askToPlaceCaptain. It goes by the
// machine alone, as which agent there asks is only that machine's word.
func (s *Server) answerCaptainAsk(ctx context.Context, hostID string, ask captainAsk) (any, error) {
	if ask.Done {
		s.placements.letGo(ask.key(hostID))
		return nil, nil
	}
	since := time.Now()
	done, err := s.placeCaptain(ctx, hostID, "")
	if err == nil {
		var leave func()
		leave, err = s.enterSandbox(ctx, hostID, "hub.captain.create")
		if err == nil {
			release := done
			done = func() { leave(); release() }
		}
	}
	if err = cmp.Or(err, ctx.Err()); err != nil { // Or nobody waits for the answer any more.
		done()
		return nil, err
	}
	return nil, s.placements.hold(ask.key(hostID), since, done)
}
