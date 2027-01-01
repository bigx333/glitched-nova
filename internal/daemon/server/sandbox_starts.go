package server

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// How long a sandbox stays up after its last work if the user has chosen no time and
// its provider counts starts. One for a round of review or a test run is saved so.
const (
	idleWithStarts    = protocol.CountedStartsAutoSleepMinutes * time.Minute
	idleWithFewStarts = protocol.FewStartsAutoSleepMinutes * time.Minute
	// idleForRoom is for a crew VM whose place under the limit another one needs.
	idleForRoom = protocol.DefaultSandboxAutoSleepMinutes * time.Minute
)

// startsAskedEvery is how old the number of starts may be when a sandbox is due to stop.
const startsAskedEvery = 10 * time.Minute

type knownStarts struct {
	at  time.Time
	few bool
}

// sandboxIdleTime is effectiveSandboxAutoStop with unchosen for a sandbox where
// starts count and nobody has chosen a time.
func (s *Server) sandboxIdleTime(meta *protocol.HostSandboxMeta, prefs protocol.AppPreferences, prefsOK bool, unchosen time.Duration) (threshold time.Duration, disabled, explicit bool) {
	threshold, disabled, explicit = effectiveSandboxAutoStop(meta, prefs, prefsOK)
	if threshold > 0 && !explicit && !prefs.SandboxAutoSleepChosen() && s.sandboxes != nil && s.sandboxes.CountsStarts(meta.ProviderID) {
		threshold = unchosen
	}
	return threshold, disabled, explicit
}

// startsToday asks the provider how many starts are left, and remembers it for
// fewStartsLeft.
func (s *Server) startsToday(ctx context.Context, providerID protocol.SandboxProviderID) (protocol.SandboxStarts, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	starts, err := s.sandboxes.StartsToday(ctx, providerID)
	if err != nil && ctx.Err() == nil {
		slog.Warn("starts left at the sandbox provider", "provider", providerID, "err", err)
	}
	s.knownStarts.Store(providerID, knownStarts{time.Now(), err == nil && starts.Few()})
	return starts, err
}

// fewStartsLeft reports whether few starts are left. It is false if the provider
// doesn't say.
func (s *Server) fewStartsLeft(ctx context.Context, providerID protocol.SandboxProviderID) bool {
	if known, ok := s.knownStarts.Load(providerID); ok && time.Since(known.(knownStarts).at) < startsAskedEvery {
		return known.(knownStarts).few
	}
	starts, err := s.startsToday(ctx, providerID)
	return err == nil && starts.Few()
}

// --- Room under the limit on crew VMs ---

// makeRoom puts the n crew VMs to sleep that have been idle longest, if there are as
// many that may. It answers at once, and until each is done it doesn't count. One that
// gets work meanwhile stays up, so for that time one more than the limit may run.
func (s *Server) makeRoom(ctx context.Context, running []protocol.Host, prefs protocol.AppPreferences, n int) bool {
	now := time.Now().UTC()
	idleSince := map[string]time.Time{}
	running = slices.DeleteFunc(running, func(h protocol.Host) bool {
		at := s.sandboxActivityTime(h.ID, h.UpdatedAt, h.CreatedAt)
		idleSince[h.ID] = at
		limit, off, _ := s.sandboxIdleTime(h.Sandbox, prefs, true, idleForRoom)
		if off || limit <= 0 || at.IsZero() || now.Sub(at) < limit || h.ActiveRuns > 0 || h.ActiveTerminals > 0 || h.Sandbox.SandboxState != sandbox.StateRunning {
			return true
		}
		m, err := s.store.NextWaitingMessage(ctx, h.ID)
		return err != nil || m != nil || slices.ContainsFunc(s.knownBoatThreads(h.ID), func(th protocol.Thread) bool {
			return th.AtWork() || th.Status == protocol.ThreadStatusWaiting
		})
	})
	if len(running) < n {
		return false
	}
	slices.SortFunc(running, func(a, b protocol.Host) int { return idleSince[a.ID].Compare(idleSince[b.ID]) })
	for _, h := range running[:n] {
		s.makingRoom.Store(h.ID, true)
		s.goCleanup(func() {
			defer s.makingRoom.Delete(h.ID)
			ctx, cancel := context.WithTimeout(s.bgCtx, 5*time.Minute)
			defer cancel()
			probeCtx, done := context.WithTimeout(ctx, 5*time.Second)
			health, err := s.hosts.ProbeHostHealth(probeCtx, h.ID)
			done()
			if err != nil || health.ActiveRuns > 0 || health.ActiveTerminals > 0 {
				return // The next pass over idle sandboxes sees to it.
			}
			s.sleepIfIdle(ctx, h, prefs, true, idleForRoom, true, time.Now().UTC())
		})
	}
	return true
}

func (s *Server) givesRoom(hostID string) bool {
	_, ok := s.makingRoom.Load(strings.TrimSpace(hostID))
	return ok
}
