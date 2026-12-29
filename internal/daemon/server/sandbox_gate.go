package server

import (
	"context"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// sandboxGate keeps new work off sandboxes that Nova may delete with all that is
// on them. One is closed while a launch sets it up, see launchManager.settingUp,
// and while closeSandbox holds it.
type sandboxGate struct {
	mu       sync.Mutex
	closed   map[string]int
	entering map[string]int // calls that were let in and still run
}

type launchContextKey struct{} // the ID of the launch that a call belongs to

// enterSandbox lets work into a host, or says why it can't start there now. The
// error is final, so that callers don't wait for work that never started.
func (s *Server) enterSandbox(ctx context.Context, hostID string) (leave func(), err error) {
	hostID = strings.TrimSpace(hostID)
	launchID, _ := ctx.Value(launchContextKey{}).(string)
	if s.launches.settingUp(hostID, launchID) {
		return nil, refuse(protocol.ErrCodePrecondition, "this sandbox is still being set up, try again once its thread has started")
	}
	g := &s.sandboxGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed[hostID] > 0 {
		return nil, refuse(protocol.ErrCodePrecondition, "this sandbox is being deleted, because the setup of its first thread failed")
	}
	return g.countLocked(&g.entering, hostID), nil
}

// closeSandbox refuses new work on a sandbox until reopen is called.
func (s *Server) closeSandbox(hostID string) (reopen func()) {
	g := &s.sandboxGate
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.countLocked(&g.closed, hostID)
}

// quiet waits until the work that was let into a sandbox earlier has arrived.
func (g *sandboxGate) quiet(ctx context.Context, hostID string) bool {
	for {
		g.mu.Lock()
		n := g.entering[hostID]
		g.mu.Unlock()
		if n == 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (g *sandboxGate) countLocked(m *map[string]int, hostID string) (undo func()) {
	if *m == nil {
		*m = map[string]int{}
	}
	(*m)[hostID]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if (*m)[hostID]--; (*m)[hostID] <= 0 {
			delete(*m, hostID)
		}
	}
}
