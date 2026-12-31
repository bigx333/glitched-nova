package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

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

// portTakenError is another program where novad should listen.
type portTakenError struct{ program string }

func (e *portTakenError) Error() string {
	return fmt.Sprintf("another program (%s) has novad's port", e.program)
}

// restartDeadNovads looks for the Boat machines that run without their novad. The
// next use of such a machine sets it up again. If somebody waits for it, the hub
// does that by itself, one machine at a time. It never wakes a machine, and gives
// none more time.
func (s *Server) restartDeadNovads(ctx context.Context, now time.Time) {
	if s.cfg.SkipSandboxBootstrap {
		return
	}
	oneByOne := make(chan struct{}, 1)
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
		oneByOne <- struct{}{}
		defer func() { <-oneByOne }()
		dead, err := s.ifNovadIsDead(ctx, h, restart)
		if dead && restart {
			w.next = now.Add(deadNovadPauses[min(w.restarts, len(deadNovadPauses)-1)])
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
			slog.Warn("a sandbox without novad", "host", h.ID, "restart", restart, "err", withoutURLSecrets(err.Error()))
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

// ifNovadIsDead asks a machine that didn't answer whether novad runs there. If
// nothing has its port, the next use sets novad up, or this does so with restart.
// A novad that is only slow stays, and so does another program, which the
// machine's row then names.
func (s *Server) ifNovadIsDead(ctx context.Context, h protocol.Host, restart bool) (dead bool, err error) {
	s.hosts.WithHostLock(ctx, h.ID, func(disconnect func()) {
		// Same lock order as Connect -> wakeSandboxHost.
		unlock := s.sandboxLifecycleLocks.Lock(h.Sandbox.SandboxID)
		defer unlock()
		// It may have been stopped, deleted or set up meanwhile.
		if h, err = s.store.GetHost(ctx, h.ID); err != nil {
			return
		}
		if !h.Enabled || h.Sandbox == nil || h.Sandbox.SandboxState != sandbox.StateRunning || h.Status == protocol.HostStatusStopped ||
			h.Sandbox.NeedsBootstrap && !restart {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		inst, gerr := s.sandboxes.Get(checkCtx, h.Sandbox.ProviderID, h.Sandbox.SandboxID)
		if gerr != nil || inst.State != sandbox.StateRunning {
			err = gerr // The idle pass records what became of it.
			return
		}
		user, perr := sandbox.WhoHasPort(sandbox.DefaultNovadPort, func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
			return s.sandboxes.Exec(checkCtx, h.Sandbox.ProviderID, h.Sandbox.SandboxID, p)
		})
		if perr != nil || user.Novad {
			err = perr
			return
		}
		disconnect()
		if user.Program != "" {
			err = &portTakenError{user.Program}
			s.hosts.NoteFailure(ctx, h, err)
			return
		}
		dead = true
		if err = s.changeSandboxMeta(ctx, h.ID, func(sb *protocol.HostSandboxMeta) { sb.NeedsBootstrap = true }); err != nil || !restart {
			return
		}
		inst.HostID = h.ID
		ep, berr := s.setUpNovad(ctx, h.ID, inst)
		if berr != nil {
			err = fmt.Errorf("%w: %w", errNotStarted, berr)
			s.hosts.NoteFailure(ctx, h, err)
			return
		}
		_, err = s.store.ChangeHost(ctx, h.ID, func(h *protocol.Host) (func() error, error) {
			applySandboxEndpointToHost(h, ep)
			h.HasToken = true
			if h.Sandbox != nil {
				h.Sandbox.NeedsBootstrap, h.Sandbox.SetupFailed = false, false
			}
			return nil, nil
		})
	})
	return dead, err
}
