package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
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

var (
	errMachineBusy = protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine is being deleted.", true)
	errNovadSlow   = protocol.NewRPCError(protocol.ErrCodeUnavailable, "Nova runs on this machine but doesn't answer. Try again later, or stop the machine and start it again.", true)
	errOtherNovad  = protocol.NewRPCError(protocol.ErrCodeUnavailable, "Another Nova runs on this machine than the one that the hub knows, so the hub changed nothing. To use this one, stop the machine and start it again.", true)
)

// repairReason is for whom repairNovad looks at a machine.
type repairReason int

const (
	repairForNobody  repairReason = iota // Only the next use may set novad up.
	repairForWaiting                     // The watcher starts a dead one.
	repairForUse                         // Something is about to use the machine.
)

// repairResult is what repairNovad found or did. The machine can be used after
// repairNotNeeded and repairDone. The others come with an error.
type repairResult int

const (
	repairUnknown   repairResult = iota // It isn't clear, novad didn't start, or the machine doesn't run.
	repairBusy                          // It is being deleted.
	repairNotNeeded                     // Novad runs. It may still be slow.
	repairDone
	repairLeft // Novad is dead, and marked for the next use.
)

// portTakenError is another program where novad should listen.
type portTakenError struct{ program string }

func (e *portTakenError) Error() string {
	return fmt.Sprintf("another program (%s) has novad's port", e.program)
}

// restartDeadNovads looks for the Boat machines that run without their novad. The
// next use of such a machine sets it up again. If somebody waits for it, the hub
// does that by itself. It never wakes a machine, and gives none more time.
func (s *Server) restartDeadNovads(ctx context.Context, clock func() time.Time) {
	if s.cfg.SkipSandboxBootstrap {
		return
	}
	s.eachRunningSandbox(ctx, func(h protocol.Host) {
		if h.Sandbox.ProviderID != protocol.SandboxProviderBoat || h.Status == protocol.HostStatusProvisioning {
			return
		}
		v, _ := s.novadWatches.LoadOrStore(h.ID, &novadWatch{})
		w := v.(*novadWatch)
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := s.hosts.ProbeHostHealth(probeCtx, h.ID)
		cancel()
		now := clock()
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
		why := repairForNobody
		if s.somebodyWaitsFor(ctx, h.ID) {
			why = repairForWaiting
		}
		if why == repairForWaiting && now.Before(w.next) || why == repairForNobody && h.Sandbox.NeedsBootstrap {
			return
		}
		result, err := s.repairNovad(ctx, h.ID, why)
		if result == repairDone || errors.Is(err, errNotStarted) {
			// From the end of the attempt, which can take long.
			w.next = clock().Add(deadNovadPauses[min(w.restarts, len(deadNovadPauses)-1)])
			w.restarts++
		}
		if result == repairDone {
			slog.Info("restarted novad in a sandbox", "host", h.ID)
			// Like meetSandboxes: its agents need the hub, but it is not used.
			if _, err = s.hosts.NoWakePeerClient(ctx, h.ID); err == nil {
				w.failed = 0
			}
		}
		if err != nil && result != repairBusy && !errors.Is(err, errMachineAsleep) {
			slog.Warn("a sandbox without novad", "host", h.ID, "restart", why == repairForWaiting, "err", client.WithoutURLSecrets(err.Error()))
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

// repairNovad asks a machine whether novad runs there. If nothing has its port,
// this starts novad, or leaves that to the next use if nobody waits. A novad that is
// only slow stays, and so does another program, which the machine's row then names.
//
// It is the only way in which the hub starts novad for a message or by itself on a
// machine that already runs: one machine at a time, and with all the locks of a stop
// and a delete, so that it neither wakes a machine nor works on one that is deleted.
func (s *Server) repairNovad(ctx context.Context, hostID string, why repairReason) (result repairResult, err error) {
	select {
	case s.novadRepair <- struct{}{}:
		defer func() { <-s.novadRepair }()
	case <-ctx.Done():
		return repairUnknown, ctx.Err()
	}
	h, err := s.store.GetHost(ctx, hostID)
	if err != nil {
		return repairUnknown, err
	} else if h.Sandbox == nil {
		return repairUnknown, errMachineAsleep
	}
	// Before the locks of whileBoatRuns, as a delete does.
	unlock, ok := s.sandboxDeleteLocks.TryLock(h.Sandbox.SandboxID)
	if !ok {
		return repairBusy, errMachineBusy
	}
	defer unlock()
	err = s.whileBoatRuns(ctx, hostID, func(h protocol.Host, disconnect func(), inst protocol.SandboxInstance, exec sandboxExec) error {
		needed, err := s.needsNovad(ctx, h, exec, why == repairForUse && h.Sandbox.NeedsBootstrap)
		if _, taken := errors.AsType[*portTakenError](err); taken {
			disconnect()
			s.hosts.NoteFailure(ctx, h, err)
		}
		if err != nil {
			return err
		} else if !needed {
			result = repairNotNeeded
			return nil
		}
		disconnect()
		if err := s.changeSandboxMeta(ctx, h.ID, func(sb *protocol.HostSandboxMeta) { sb.NeedsBootstrap = true }); err != nil {
			return err
		}
		if why == repairForNobody {
			result = repairLeft
			return nil
		}
		ep, err := s.setUpNovad(ctx, h.ID, inst)
		if err != nil {
			err = fmt.Errorf("%w: %w", errNotStarted, err)
			s.hosts.NoteFailure(ctx, h, err)
			return err
		}
		if err = s.saveNovadAddress(ctx, h, ep); err == nil {
			err = s.changeSandboxMeta(ctx, h.ID, func(sb *protocol.HostSandboxMeta) {
				sb.NeedsBootstrap, sb.SetupFailed, sb.StoppedByUser = false, false, false
			})
		}
		if err == nil {
			result = repairDone
		}
		return err
	})
	if err == nil && result == repairUnknown {
		err = errMachineAsleep // Nothing was asked.
	}
	return result, err
}

type byUserKey struct{}

// byUser marks a stop or a start of a sandbox as the user's own, not an agent's.
func byUser(ctx context.Context) context.Context {
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent {
		return ctx
	}
	return context.WithValue(ctx, byUserKey{}, true)
}

// endingHung lets the user's start end a novad that hangs, if the user has stopped
// the machine before. That was to end what runs there, but Boat keeps the processes.
func endingHung(ctx context.Context, sb *protocol.HostSandboxMeta) context.Context {
	if ctx.Value(byUserKey{}) != nil && sb != nil && sb.StoppedByUser {
		return sandbox.WithHungNovadEnded(ctx)
	}
	return ctx
}

// needsNovad decides whether the hub sets novad up on a machine that already runs:
// if nothing has its port, or, with look, if the novad there answers and so says that
// it can't stay. If it can, a mark for a setup goes. Before the hub uses its login, it
// looks inside whether novad has the port: any program there can answer. An error says
// why everything stays as it is: another program or another novad is there, novad is
// slow, or nothing is clear. The caller holds the lifecycle lock.
func (s *Server) needsNovad(ctx context.Context, h protocol.Host, exec sandboxExec, look bool) (needed bool, err error) {
	defer func() {
		if errors.Is(err, errNovadSlow) && sandbox.EndsHungNovad(ctx) {
			needed, err = true, nil // The setup gives it some more time, and then ends it.
		}
	}()
	user, err := sandbox.WhoHasPort(sandbox.DefaultNovadPort, exec)
	switch {
	case err != nil:
		return false, err
	case user.Program != "":
		return false, &portTakenError{user.Program}
	case user.Nobody || !look:
		return user.Nobody, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	health, err := s.hosts.ProbeHostHealth(probeCtx, h.ID)
	cancel()
	if err != nil {
		// A machine that was woken outside Nova has lost its address, so ask there.
		if health, err = sandbox.AskNovad(sandbox.DefaultNovadPort, exec); err != nil {
			return false, fmt.Errorf("%w (%w)", errNovadSlow, err)
		}
		_, _, proves, err := s.hostSecrets.logins(h.ID)
		if err != nil {
			return false, err
		}
		// One that proves that it knows the login may be another one.
		if !proves && s.hosts.CheckIdentity(h, health.HostID) != nil {
			return false, errOtherNovad
		}
		ep, err := s.sandboxes.EnsureEndpoint(ctx, h.Sandbox.ProviderID, h.Sandbox.SandboxID, sandbox.DefaultNovadPort)
		if err == nil {
			err = s.hostSecrets.saveEndpoint(h.ID, ep.Headers, ep.TokenHeader)
		}
		if err == nil {
			err = s.saveNovadAddress(ctx, h, ep)
		}
		if err != nil {
			return false, err
		}
	}
	if !health.Ready {
		return false, errNovadSlow
	} else if !s.mayStay(h.Sandbox, health) {
		return true, nil
	}
	locked, err := s.lockedOut(ctx, h.ID)
	if err != nil && !errors.Is(err, hosts.ErrHostIdentityMismatch) {
		err = fmt.Errorf("%w (%w)", errNovadSlow, err)
	}
	if err != nil || locked {
		return locked, err
	}
	return false, s.changeSandboxMeta(ctx, h.ID, func(sb *protocol.HostSandboxMeta) { sb.NeedsBootstrap, sb.StoppedByUser = false, false })
}

// saveNovadAddress saves how to reach the novad of a sandbox.
func (s *Server) saveNovadAddress(ctx context.Context, h protocol.Host, ep sandbox.EndpointInfo) error {
	inst, err := s.store.GetSandbox(ctx, h.Sandbox.SandboxID)
	if err == nil {
		inst.HTTPURL, inst.WSURL = ep.HTTPURL, ep.WSURL
		_, err = s.store.UpdateSandbox(ctx, inst)
	}
	if err != nil {
		return err
	}
	saved, err := s.store.ChangeHost(ctx, h.ID, func(h *protocol.Host) (func() error, error) {
		applySandboxEndpointToHost(h, ep)
		h.HasToken = true
		return nil, nil
	})
	if err == nil {
		s.hosts.ReplaceIdentity(saved, ep.NovadID)
	}
	return err
}
