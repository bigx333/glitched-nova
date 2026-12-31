package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// deadNovadPasses is how many health checks in a row fail before the hub asks
// the machine whether novad runs.
const deadNovadPasses = 3

var (
	// deadNovadPauses are those after a restart by the hub. The last one repeats.
	deadNovadPauses = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}
	// deadNovadHealthy is how long a novad has to answer for the pauses to start over.
	deadNovadHealthy = 10 * time.Minute

	timeSince = time.Since
)

// novadWatch is what the hub saw of the novad in a sandbox. Only
// restartDeadNovads uses it.
type novadWatch struct {
	failed   int // health checks in a row
	restarts int
	next     time.Time // no restart by the hub before
	healthy  time.Time // since when it answers
}

// errNotStarted is a sandbox that runs, without a novad.
var errNotStarted = errors.New("novad could not be started")

// errStoppedMeanwhile is a sandbox that was put to sleep after the hub had started
// its novad again for a message. That must not wake it.
var errStoppedMeanwhile = protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine was stopped before the message could be sent. Start the machine or send the message again.", false)

// portTakenError is another program where novad should listen.
type portTakenError struct{ program string }

func (e *portTakenError) Error() string {
	return fmt.Sprintf("another program (%s) has novad's port", e.program)
}

// restartDeadNovads looks for the Boat machines that run without their novad. The
// next use of such a machine sets it up again. If somebody waits for it, the hub
// does that by itself. It never wakes a machine, and gives none more time.
func (s *Server) restartDeadNovads(ctx context.Context, now time.Time) {
	if s.cfg.SkipSandboxBootstrap {
		return
	}
	began := time.Now()
	s.eachRunningSandbox(ctx, func(h protocol.Host) {
		if h.Sandbox.ProviderID != protocol.SandboxProviderBoat || h.Status == protocol.HostStatusProvisioning {
			return
		}
		v, _ := s.novadWatches.LoadOrStore(h.ID, &novadWatch{})
		w := v.(*novadWatch)
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := s.hosts.ProbeHostHealth(probeCtx, h.ID)
		cancel()
		if err == nil {
			if w.failed = 0; w.healthy.IsZero() {
				w.healthy = now
			}
			if now.Sub(w.healthy) >= deadNovadHealthy {
				w.restarts, w.next = 0, time.Time{}
			}
			return
		}
		w.healthy = time.Time{}
		if w.failed++; w.failed < deadNovadPasses {
			return
		}
		restart := s.somebodyWaitsFor(ctx, h.ID)
		if restart && now.Before(w.next) || !restart && h.Sandbox.NeedsBootstrap {
			return
		}
		dead, err := s.repairNovad(ctx, h.ID, restart)
		if dead && restart {
			// The pause is from the end of this one, which can take long.
			w.next = now.Add(timeSince(began)).Add(deadNovadPauses[min(w.restarts, len(deadNovadPauses)-1)])
			w.restarts++
		}
		if err == nil && dead && restart {
			slog.Info("restarted novad in a sandbox", "host", h.ID)
			// Like meetSandboxes: its agents need the hub, but it is not used.
			if _, err = s.hosts.NoWakePeerClient(ctx, h.ID); err == nil {
				w.failed = 0
			}
		}
		if err != nil {
			slog.Warn("a sandbox without novad", "host", h.ID, "restart", restart, "err", client.WithoutURLSecrets(err.Error()))
		}
	})
}

// somebodyWaitsFor reports whether a machine has a Captain, messages that wait
// for it, or a thread that worked when the hub last heard of it.
func (s *Server) somebodyWaitsFor(ctx context.Context, hostID string) bool {
	if captains, err := s.store.RemoteCaptainsOn(ctx, hostID); err == nil && len(captains) > 0 {
		return true
	}
	if waiting, err := s.store.WaitingMessageHosts(ctx); err == nil && slices.Contains(waiting, hostID) {
		return true
	}
	return slices.ContainsFunc(s.knownBoatThreads(hostID), func(th protocol.Thread) bool {
		return th.Kind == protocol.ThreadKindCaptain || th.ActiveRunID != "" || th.Status == protocol.ThreadStatusWorking || th.Status == protocol.ThreadStatusBackground
	})
}

// repairNovad asks a machine that didn't answer whether novad runs there. If
// nothing has its port, the next use sets novad up, or this does so with restart.
// A novad that is only slow stays, and so does another program, which the
// machine's row then names.
//
// It is the only way in which the hub starts novad on a machine that already runs
// without one, for whomever: one machine at a time, and with all the locks of a stop
// and a delete, so that it neither wakes a machine nor works on one that is deleted.
func (s *Server) repairNovad(ctx context.Context, hostID string, restart bool) (dead bool, err error) {
	select {
	case s.novadRepair <- struct{}{}:
		defer func() { <-s.novadRepair }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	h, err := s.store.GetHost(ctx, hostID)
	if err != nil || h.Sandbox == nil {
		return false, err
	}
	// Before the locks of whileBoatRuns, as a delete does.
	unlock, ok := s.sandboxDeleteLocks.TryLock(h.Sandbox.SandboxID)
	if !ok {
		return false, nil // It is being deleted.
	}
	defer unlock()
	err = s.whileBoatRuns(ctx, hostID, func(h protocol.Host, disconnect func(), inst protocol.SandboxInstance, exec sandboxExec) error {
		if h.Sandbox.NeedsBootstrap && !restart {
			return nil
		}
		user, err := sandbox.WhoHasPort(sandbox.DefaultNovadPort, exec)
		if err != nil || user.Novad {
			return err
		}
		disconnect()
		if user.Program != "" {
			err = &portTakenError{user.Program}
			s.hosts.NoteFailure(ctx, h, err)
			return err
		}
		dead = true
		if err := s.changeSandboxMeta(ctx, h.ID, func(sb *protocol.HostSandboxMeta) { sb.NeedsBootstrap = true }); err != nil || !restart {
			return err
		}
		ep, err := s.setUpNovad(ctx, h.ID, inst)
		if err != nil {
			err = fmt.Errorf("%w: %w", errNotStarted, err)
			s.hosts.NoteFailure(ctx, h, err)
			return err
		}
		_, err = s.store.ChangeHost(ctx, h.ID, func(h *protocol.Host) (func() error, error) {
			applySandboxEndpointToHost(h, ep)
			h.HasToken = true
			if h.Sandbox != nil {
				h.Sandbox.NeedsBootstrap, h.Sandbox.SetupFailed = false, false
			}
			return nil, nil
		})
		return err
	})
	return dead, err
}
