package server

import (
	"context"
	"time"
)

// SetSandboxWaitPollIntervalForTest overrides sandboxWaitPollInterval for tests
// and returns a restore function.
func SetSandboxWaitPollIntervalForTest(d time.Duration) func() {
	orig := sandboxWaitPollInterval
	sandboxWaitPollInterval = d
	return func() {
		sandboxWaitPollInterval = orig
	}
}

// ReapIdleSandboxesOnceForTest runs a single idle sandbox reap pass at the given timestamp.
func (s *Server) ReapIdleSandboxesOnceForTest(ctx context.Context, now time.Time) {
	s.reapIdleSandboxesOnce(ctx, now)
}
