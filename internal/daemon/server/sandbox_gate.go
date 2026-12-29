package server

import (
	"context"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/protocol"
)

// sandboxGate keeps new work off sandboxes that Nova may delete by itself with
// all that is on them: while a launch sets one up, and while it is cleaned up.
type sandboxGate struct {
	mu     sync.Mutex
	blocks map[*sandboxBlock]bool
}

// sandboxBlock ends after a while whatever happens: a sandbox that stays closed
// is worse than one that is kept by mistake.
type sandboxBlock struct {
	gate     *sandboxGate
	hostID   string
	launchID string // of the launch that sets the sandbox up, whose own calls pass
	until    time.Time
}

// sandboxCleanupLimit is more than a cleanup takes with all its own timeouts. One
// that takes longer hangs. It is a variable for tests.
var sandboxCleanupLimit = 3 * time.Minute

type launchContextKey struct{} // the ID of the launch that a call belongs to

func (g *sandboxGate) block(hostID, launchID string, until time.Time) *sandboxBlock {
	b := &sandboxBlock{gate: g, hostID: hostID, launchID: launchID, until: until}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blocks == nil {
		g.blocks = map[*sandboxBlock]bool{}
	}
	g.blocks[b] = true
	return b
}

func (b *sandboxBlock) end() {
	if b != nil {
		b.gate.mu.Lock()
		defer b.gate.mu.Unlock()
		delete(b.gate.blocks, b)
	}
}

// renew reports whether nothing can have been let in since the block began, and
// if so makes it last for the delete that follows.
func (b *sandboxBlock) renew() bool {
	if b == nil {
		return false
	}
	b.gate.mu.Lock()
	defer b.gate.mu.Unlock()
	if !b.gate.blocks[b] || !time.Now().Before(b.until) {
		return false
	}
	b.until = time.Now().Add(sandboxCleanupLimit)
	return true
}

// blockedLocked returns a block that keeps calls of the launch launchID, or of
// anyone if that is empty, off a host.
func (g *sandboxGate) blockedLocked(hostID, launchID string) *sandboxBlock {
	for b := range g.blocks {
		if b.hostID == hostID && time.Now().Before(b.until) && (launchID == "" || b.launchID != launchID) {
			return b
		}
	}
	return nil
}

func (g *sandboxGate) settingUp(hostID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for b := range g.blocks {
		if b.hostID == hostID && b.launchID != "" && time.Now().Before(b.until) {
			return true
		}
	}
	return false
}

// enterSandbox lets work into a host, or says why it can't start there now. The
// error is final, so that callers don't wait for work that never started. Any
// work but that of its own launch makes a sandbox no longer fresh.
func (s *Server) enterSandbox(ctx context.Context, hostID, method string) error {
	hostID = strings.TrimSpace(hostID)
	launchID, _ := ctx.Value(launchContextKey{}).(string)
	g := &s.sandboxGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if b := g.blockedLocked(hostID, launchID); b != nil && b.launchID != "" {
		return refuse(protocol.ErrCodePrecondition, "this sandbox is still being set up, try again once its thread has started")
	} else if b != nil {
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
		s.freshSandboxes.Delete(hostID) // Under mu, so that a cleanup that blocks it next sees this.
	}
	return nil
}
