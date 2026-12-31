package server

import (
	"cmp"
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

// hungNovadPatience is how long the user's start waits for a novad that doesn't answer.
var hungNovadPatience, hungNovadPause = 25 * time.Second, 2 * time.Second

// errNotStarted is a sandbox that runs, without a novad.
var errNotStarted = errors.New("novad could not be started")

var (
	errMachineBusy = protocol.NewRPCError(protocol.ErrCodeUnavailable, "The machine is being deleted.", true)
	errNovadSlow   = protocol.NewRPCError(protocol.ErrCodeUnavailable, "Nova runs on this machine but doesn't answer. Try again later, or stop the machine and start it again.", true)
	errStillHangs  = protocol.NewRPCError(protocol.ErrCodeUnavailable, "Nova hangs on this machine, and the provider brought the machine back with everything that ran on it. Restart the machine itself, for example with \"sudo reboot\" in a terminal there, and then start it here.", true)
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

// noteStoppedByUser is for a stop by the user that found another one on its way. A
// machine that was started since then is no longer what the user stopped.
func (s *Server) noteStoppedByUser(ctx context.Context, sandboxID, hostID string) error {
	if ctx.Value(byUserKey{}) == nil {
		return nil
	}
	defer s.sandboxLifecycleLocks.Lock(sandboxID)()
	return s.changeSandboxMeta(ctx, hostID, func(sb *protocol.HostSandboxMeta) {
		sb.StoppedByUser = sb.StoppedByUser || sb.SandboxState == sandbox.StateStopped || sb.SandboxState == sandbox.StateStopping
	})
}

// mayStartFresh reports whether ctx is the user's start after the user's stop, on a
// provider that keeps the processes in between. The stop was to end them.
func (s *Server) mayStartFresh(ctx context.Context, sb *protocol.HostSandboxMeta) bool {
	if ctx.Value(byUserKey{}) == nil || sb == nil || !sb.StoppedByUser || s.cfg.SkipSandboxBootstrap {
		return false
	}
	a, err := s.sandboxes.Adapter(sb.ProviderID)
	_, ok := a.(sandbox.FreshStarter)
	return err == nil && ok
}

// startFreshIfHung starts a machine that runs again without its old processes, if
// mayStartFresh and its novad doesn't answer for a while. One that answers stays, with
// the runs of its agents. The caller holds the lifecycle lock.
func (s *Server) startFreshIfHung(ctx context.Context, sb *protocol.HostSandboxMeta, inst protocol.SandboxInstance, ttl int) (protocol.SandboxInstance, error) {
	if !s.mayStartFresh(ctx, sb) {
		return inst, nil
	}
	exec := s.execIn(ctx, sb)
	for deadline := time.Now().Add(hungNovadPatience); ; {
		runs, err := sandbox.NovadRuns(sandbox.DefaultNovadPort, exec)
		if err == nil && !runs {
			return inst, nil // The setup starts one.
		}
		health, herr := sandbox.AskNovad(sandbox.DefaultNovadPort, exec)
		if herr == nil && health.Ready {
			return inst, nil
		}
		if time.Now().After(deadline) {
			if err != nil || herr != nil && !errors.Is(herr, sandbox.ErrNoAnswer) {
				return inst, nil // It isn't clear that novad hangs. The setup finds out what is wrong.
			}
			break
		}
		if err := pause(ctx, hungNovadPause); err != nil {
			return inst, err
		}
	}
	before, err := sandbox.BootID(exec)
	if err != nil {
		return inst, err
	}
	slog.Warn("novad hangs, so the user's start gets a fresh machine", "sandbox", sb.SandboxID)
	sandbox.ReportProgress(ctx, "wait_running", "Waiting for sandbox to boot", "Nova hangs there. Starting the machine afresh…", "running")
	// If this start ends early, the next use has to look at novad and its address.
	if err = s.changeSandboxMeta(ctx, inst.HostID, func(sb *protocol.HostSandboxMeta) { sb.NeedsBootstrap = true }); err != nil {
		return inst, err
	}
	if _, err = s.sandboxes.Stop(ctx, sb.ProviderID, sb.SandboxID); err != nil {
		return inst, err
	}
	fresh, err := s.sandboxes.StartFresh(ctx, sb.ProviderID, sb.SandboxID, ttl)
	if err == nil {
		fresh, err = s.waitForSandboxRunning(ctx, sb.ProviderID, fresh, 90*time.Second)
	}
	if err != nil {
		return inst, err
	}
	fresh.HostID, fresh.Name = cmp.Or(fresh.HostID, inst.HostID), cmp.Or(fresh.Name, inst.Name)
	after, err := sandbox.BootID(exec)
	for range 5 { // It may not take commands at once.
		if err == nil || pause(ctx, hungNovadPause) != nil {
			break
		}
		after, err = sandbox.BootID(exec)
	}
	if err == nil && after == before {
		if health, herr := sandbox.AskNovad(sandbox.DefaultNovadPort, exec); herr != nil || !health.Ready {
			err = errStillHangs
		}
	}
	return fresh, err
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// needsNovad decides whether the hub sets novad up on a machine that already runs:
// if nothing has its port, or, with look, if the novad there answers and so says that
// it can't stay. If it can, a mark for a setup goes. Before the hub uses its login, it
// looks inside whether novad has the port: any program there can answer. An error says
// why everything stays as it is: another program or another novad is there, novad is
// slow, or nothing is clear. The caller holds the lifecycle lock.
func (s *Server) needsNovad(ctx context.Context, h protocol.Host, exec sandboxExec, look bool) (needed bool, err error) {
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

// notAnsweringError is what the user gets for a Boat machine whose novad gave no answer.
type notAnsweringError struct {
	error
	name  string
	looks bool // The hub repairs it now.
}

func (e *notAnsweringError) Unwrap() error { return e.error }
func (e *notAnsweringError) Error() string {
	if !e.looks {
		return fmt.Sprintf("Nova on %s isn't answering. Try again in a moment.", e.name)
	}
	return fmt.Sprintf("Nova on %s isn't answering. The hub looks at it, and starts it again if it has ended. Try again in a moment.", e.name)
}

// runsOnBoat returns the record of a Boat machine that runs, as far as the hub knows.
func (s *Server) runsOnBoat(ctx context.Context, hostID string) *protocol.Host {
	h, err := s.store.GetHost(ctx, hostID)
	if err != nil || !h.Enabled || h.Sandbox == nil || h.Sandbox.ProviderID != protocol.SandboxProviderBoat ||
		h.Sandbox.SandboxState != sandbox.StateRunning || h.Status == protocol.HostStatusStopped || s.cfg.SkipSandboxBootstrap {
		return nil
	}
	return &h
}

// openedChatKey marks the read of a chat that the user opened.
type openedChatKey struct{}

// novadNotReached starts the repair that a message gets, if the user opens a chat or
// does something else on a machine whose novad doesn't answer. The caller doesn't wait
// for it. What the apps read by themselves is no use of a machine.
func (s *Server) novadNotReached(ctx context.Context, hostID, method string, err error) error {
	if hosts.IsPassiveRemoteMethod(method) && ctx.Value(openedChatKey{}) == nil || errors.Is(err, errMachineAsleep) ||
		errors.Is(ctx.Err(), context.Canceled) { // The user left.
		return err
	}
	h := s.runsOnBoat(s.bgCtx, hostID)
	if reason, _ := whyNotReached(err); h == nil || reason != notReached {
		return err
	}
	return &notAnsweringError{err, cmp.Or(h.Name, "this machine"), s.repairByUse(hostID)}
}

// repairByUse repairs a machine in the background, one job at a time with a pause after
// it: an open chat asks again and again. It reports whether a job runs now.
func (s *Server) repairByUse(hostID string) bool {
	looks, busy := s.repairsByUse.LoadOrStore(hostID, true)
	if !busy {
		s.goCleanup(func() {
			defer s.repairsByUse.Delete(hostID)
			ctx, cancel := context.WithTimeout(s.bgCtx, waitingDeliverTimeout)
			defer cancel()
			if _, err := s.connectAwake(hosts.WithoutWaking(ctx, hostID), hostID, true); err != nil && ctx.Err() == nil {
				slog.Warn("repair a sandbox for its use", "host", hostID, "err", client.WithoutURLSecrets(err.Error()))
			}
			s.repairsByUse.Store(hostID, false)
			select {
			case <-time.After(deadNovadPauses[0]):
			case <-s.bgCtx.Done():
			}
		})
	}
	return looks.(bool)
}

// connectByUser is Connect for the user. On a Boat machine that runs it starts novad
// if that has ended, and it wakes one that Boat stopped without the hub noticing.
func (s *Server) connectByUser(ctx context.Context, hostID string) (protocol.Host, error) {
	was := s.runsOnBoat(ctx, hostID)
	if was == nil || was.Sandbox.NeedsBootstrap { // A marked one gets its setup there.
		return s.hosts.Connect(ctx, hostID)
	}
	// The connection may still look open after Boat stopped the machine. Ask without a lock:
	// a setup holds them for long, and novad may answer meanwhile.
	askCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	inst, gerr := s.sandboxes.Get(askCtx, was.Sandbox.ProviderID, was.Sandbox.SandboxID)
	cancel()
	if errors.Is(gerr, sandbox.ErrSandboxNotFound) || gerr == nil && inst.State != sandbox.StateRunning {
		s.reconcileBoatState(ctx, *was, nil)
		return s.hosts.Connect(ctx, hostID)
	}
	h, err := s.connectAwake(ctx, hostID, true)
	if reason, _ := whyNotReached(err); err != nil && reason == notReached && ctx.Err() == nil {
		err = &notAnsweringError{err, cmp.Or(was.Name, "this machine"), false}
	}
	return h, err
}
