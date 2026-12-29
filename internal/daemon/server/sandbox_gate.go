package server

import (
	"context"
	"strings"
	"sync"

	"glitched-nova/internal/protocol"
)

// sandboxGate keeps new work off sandboxes that Nova may delete with all that is
// on them. One is closed while a launch sets it up, see launchManager.settingUp,
// and while closeSandbox holds it.
type sandboxGate struct {
	mu     sync.Mutex
	closed map[string]int
}

type launchContextKey struct{} // the ID of the launch that a call belongs to

// enterSandbox lets work into a host, or says why it can't start there now. The
// error is final, so that callers don't wait for work that never started. Any
// work but that of its own launch makes a sandbox no longer fresh.
func (s *Server) enterSandbox(ctx context.Context, hostID, method string) error {
	hostID = strings.TrimSpace(hostID)
	launchID, _ := ctx.Value(launchContextKey{}).(string)
	if s.launches.settingUp(hostID, launchID) {
		return refuse(protocol.ErrCodePrecondition, "this sandbox is still being set up, try again once its thread has started")
	}
	g := &s.sandboxGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed[hostID] > 0 {
		return refuse(protocol.ErrCodePrecondition, "this sandbox is being deleted, because the setup of its first thread failed")
	}
	madeFor, _ := s.freshSandboxes.Load(hostID)
	own := madeFor == launchID
	if madeFor == "" { // An older app runs the launch, so its calls look like anyone's.
		switch method {
		case protocol.MethodProjectClone, protocol.MethodProjectCreate, protocol.MethodThreadCreate, protocol.MethodCaptainCreate:
		default:
			own = false
		}
	}
	if !own {
		s.freshSandboxes.Delete(hostID) // Under mu, so that a cleanup that closes it next sees this.
	}
	return nil
}

// closeSandbox refuses new work on a sandbox until reopen is called.
func (s *Server) closeSandbox(hostID string) (reopen func()) {
	g := &s.sandboxGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed == nil {
		g.closed = map[string]int{}
	}
	g.closed[hostID]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.closed[hostID]--; g.closed[hostID] <= 0 {
			delete(g.closed, hostID)
		}
	}
}
