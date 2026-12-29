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

// SetBeforeIdleStopForTest registers a hook invoked right after the reaper's
// idle snapshot and immediately before sleepSandboxHostIfIdle acquires the host lock.
func (s *Server) SetBeforeIdleStopForTest(fn func(hostID string)) {
	s.sandboxActivityMu.Lock()
	s.beforeIdleStopForTest = fn
	s.sandboxActivityMu.Unlock()
}

// SetLimitResumeTimingForTest shortens the auto-resume settle and grace
// delays and returns a restore function.
func SetLimitResumeTimingForTest(settle, grace time.Duration) func() {
	origSettle, origGrace := limitResumeSettle, limitResumeGrace
	limitResumeSettle, limitResumeGrace = settle, grace
	return func() { limitResumeSettle, limitResumeGrace = origSettle, origGrace }
}

// LimitResumePrompt is the message auto-resume sends.
const LimitResumePrompt = limitResumePrompt

// WatchedRootCountForTest is the number of folders whose watch has started.
func (s *Server) WatchedRootCountForTest() int { return s.watchHub.WatchedRootCount() }

// CollectCrew asks a machine for news of its crew, as the hub does every second.
func (s *Server) CollectCrew(ctx context.Context, hostID string) { s.collectCrew(ctx, hostID) }

// LockCrewOn holds up collections from a machine, as a joining thread does.
func (s *Server) LockCrewOn(hostID string) (unlock func()) {
	return s.subagentPeerLocks.Lock("crew:" + hostID)
}
