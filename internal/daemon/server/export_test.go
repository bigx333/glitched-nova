package server

import (
	"context"
	"time"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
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

// CollectCrew asks a machine for news of its crew, as the hub does every second.
func (s *Server) CollectCrew(ctx context.Context, hostID string) { s.collectCrew(ctx, hostID) }

// AnyLeft reports whether threads keep a sandbox in use without those leaving.
var AnyLeft = anyLeft

// CollectLastNews collects all from a machine, as before its deletion.
func (s *Server) CollectLastNews(ctx context.Context, hostID string) error {
	return s.collectLastNews(ctx, hostID)
}

// TellCrewToLeave corrects a machine that still has a thread as crew.
func (s *Server) TellCrewToLeave(ctx context.Context, hostID string, l store.CrewLink) {
	s.tellCrewToLeave(ctx, hostID, l)
}

// OpenConns counts the connections of clients.
func (s *Server) OpenConns() int {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return len(s.conns)
}

// LockCrewOn holds up collections from a machine, as a joining thread does.
func (s *Server) LockCrewOn(hostID string) (unlock func()) {
	return s.subagentPeerLocks.Lock("crew:" + hostID)
}

// SandboxIsFresh reports whether a sandbox still counts as used by its launch only.
func (s *Server) SandboxIsFresh(hostID string) bool {
	_, fresh := s.freshSandboxes.Load(hostID)
	return fresh
}

// EnterSandbox lets work into a sandbox, as every call that starts some does.
func (s *Server) EnterSandbox(ctx context.Context, hostID string) error {
	return s.enterSandbox(ctx, hostID, protocol.MethodThreadCreate)
}

// SetSandboxCleanupLimit returns a function that restores the old limit.
func SetSandboxCleanupLimit(d time.Duration) (restore func()) {
	old := sandboxCleanupLimit
	sandboxCleanupLimit = d
	return func() { sandboxCleanupLimit = old }
}

// SandboxLaunchTimeout is how long the launch of a sandbox may take.
const SandboxLaunchTimeout = sandboxLaunchTimeout

// CleanUpAfterFailedCaptain is what the hub does when the first Captain of a new
// sandbox could not start.
func (s *Server) CleanUpAfterFailedCaptain(hostID, captainID string) {
	s.maybeTeardownEmptyEphemeralSandbox(hostID, captainID)
}

// TakeOffSandbox deletes threads on a sandbox that is about to be deleted.
var TakeOffSandbox = takeOffSandbox

func (s *Server) RememberRemoteThread(threadID, hostID string) { s.rememberRemoteThread(threadID, hostID) }
