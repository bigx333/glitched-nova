package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"strings"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// knownBoatThreads supplies the last successful thread snapshots if Boat's own
// idle timer archived the VM before we could ask novad for a final list.
func (s *Server) knownBoatThreads(hostID string) []protocol.Thread {
	var threads []protocol.Thread
	s.remoteIndexMu.RLock()
	for _, th := range s.remoteThreadMeta {
		if th.HostID == hostID {
			threads = append(threads, th)
		}
	}
	s.remoteIndexMu.RUnlock()
	sort.Slice(threads, func(i, j int) bool { return threads[i].UpdatedAt.After(threads[j].UpdatedAt) })
	return threads
}

// reconcileBoatState only observes Boat. It never starts a VM, renews its TTL
// or replaces novad's authenticated port with the provider's machine URL.
func (s *Server) reconcileBoatState(ctx context.Context, h protocol.Host, listed *protocol.SandboxInstance) string {
	state := h.Sandbox.SandboxState
	id := h.Sandbox.SandboxID
	s.hosts.WithHostLock(ctx, h.ID, func(disconnect func()) {
		// Same lock order as Connect -> wakeSandboxHost. A concurrent wake or
		// stop may have completed since the list was fetched.
		if s.sandboxLifecycleLocks != nil {
			unlock := s.sandboxLifecycleLocks.Lock(id)
			defer unlock()
		}
		stored, err := s.store.GetSandbox(ctx, id)
		if err != nil || stored.HostID != h.ID || stored.ProviderID != h.Sandbox.ProviderID {
			return
		}
		state = stored.State
		if state == sandbox.StateDeleted || state != h.Sandbox.SandboxState {
			return
		}
		if listed != nil && !h.Sandbox.Managed && listed.Labels[sandbox.LabelManaged] == "true" {
			if err := s.store.ManageSandbox(ctx, h.ID); err != nil {
				slog.Warn("remember sandbox label", "host", h.ID, "err", err)
			}
		}
		if listed != nil && listed.State == state {
			// Refresh mutable provider details even when there was no state
			// change. Preserve the endpoint, routing and last wake error.
			updateBoatDetails(&stored, *listed)
			_, _ = s.store.UpdateSandbox(ctx, stored)
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		live, err := s.sandboxes.Get(checkCtx, stored.ProviderID, id)
		if errors.Is(err, sandbox.ErrSandboxNotFound) {
			live.State = sandbox.StateDeleted
		} else if err != nil || live.ID != id {
			// A provider outage is not evidence of sleep. The current peer
			// may still be usable.
			return
		}
		if live.State == state {
			return
		}
		switch live.State {
		case sandbox.StateStopping, sandbox.StateStopped, sandbox.StateDeleted, sandbox.StateError, sandbox.StateStarting:
			disconnect()
			s.forgetSandboxActivity(h.ID)
		case sandbox.StateRunning:
			// Woken outside Nova. Leave connection establishment to first use.
		default:
			return
		}
		if live.State == sandbox.StateDeleted {
			if s.noteSandboxGone(ctx, h) {
				state = live.State
			}
			return
		}
		stored.State, stored.LastError = live.State, live.LastError
		updateBoatDetails(&stored, live)
		saved, err := s.store.UpdateSandbox(ctx, stored)
		if err != nil {
			return
		}
		var cache *[]protocol.Thread
		if live.State == sandbox.StateStopped || live.State == sandbox.StateStopping {
			if threads := s.knownBoatThreads(h.ID); len(threads) != 0 {
				cache = &threads
			}
		}
		s.syncSandboxHostRecordWithCache(ctx, saved, nil, false, 0, false, cache)
		state = saved.State
		scope := protocol.HintScopes{HostID: h.ID}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, id, scope)
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, scope)
	})
	return state
}

// runningFor is how long the hub relies on a provider's word that a machine runs.
// InstaBox pauses a machine only after minutes without work or a lease.
const runningFor = 10 * time.Second

// askedWakes reports whether a request to a machine would wake it. An InstaBox machine
// that has paused itself starts for anyone who asks for its port, so the hub asks
// InstaBox first. If the key may not see the machine, nobody may contact it. If InstaBox
// doesn't answer, only the user may: the machine may just as well run.
func (s *Server) askedWakes(ctx context.Context, h protocol.Host, asked bool) (bool, error) {
	if h.Sandbox.ProviderID != protocol.SandboxProviderInstaBox || s.sandboxes == nil {
		return false, nil
	}
	// By the clock on the wall, which goes on while the hub's computer sleeps.
	now := time.Now().Round(0)
	if at, ok := s.sandboxSeenRunning.Load(h.ID); ok && now.Sub(at.(time.Time)).Abs() < runningFor {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	inst, err := s.sandboxes.Get(ctx, h.Sandbox.ProviderID, h.Sandbox.SandboxID)
	refused := errors.Is(err, sandbox.ErrOtherLogin) || errors.Is(err, sandbox.ErrUnauthorized) || errors.Is(err, sandbox.ErrMissingCredentials)
	switch {
	case err != nil && asked && !refused:
		return false, nil
	case err != nil:
		return false, err
	case inst.State == sandbox.StateRunning:
		s.sandboxSeenRunning.Store(h.ID, now)
		return false, nil
	case inst.State != sandbox.StateStopped && inst.State != sandbox.StateStopping:
		return false, nil
	}
	// The caller may hold the host's lock.
	s.goCleanup(func() { s.reconcileBoatState(s.bgCtx, h, nil) })
	return true, nil
}

func updateBoatDetails(stored *protocol.SandboxInstance, live protocol.SandboxInstance) {
	stored.Name = firstString(live.Name, stored.Name)
	stored.Size = firstString(live.Size, stored.Size)
	stored.DesktopURL = live.DesktopURL
	stored.Labels, stored.ProviderMeta = live.Labels, live.ProviderMeta
}

// workingBoatTTL is how many seconds a Boat machine gets at least while it works,
// and with each message. It stops by itself after that, so this is how long its
// agents can go on without the hub. With the hub there, an idle machine is
// stopped sooner, see reapIdleSandboxesOnce. A free trial allows no more.
const workingBoatTTL = 2 * 60 * 60

// keepBoatWorking renews a Boat machine to workingBoatTTL, or to ttl if that is
// longer. If Boat refuses, it gets ttl. It returns what the machine got.
func (s *Server) keepBoatWorking(ctx context.Context, sb *protocol.HostSandboxMeta, ttl int) (int, error) {
	renew := func(ttl int) (int, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return ttl, s.sandboxes.KeepAlive(ctx, sb.ProviderID, sb.SandboxID, ttl)
	}
	got, err := renew(max(ttl, workingBoatTTL))
	var refusal *sandbox.APIError
	// A lease is as long as it may be already, and a shorter one would replace it.
	if got > ttl && sandbox.MaxLease(sb.ProviderID) == 0 && errors.As(err, &refusal) && refusal.StatusCode < 500 {
		return renew(ttl)
	}
	return got, err
}

// noteSandboxUse adopts a sandbox only after an explicit action succeeded.
// Discovery, saving history and waking a peer are not themselves user actions.
// A failure here must not make a caller repeat a successful remote action.
func (s *Server) noteSandboxUse(ctx context.Context, hostID string) {
	if err := s.store.ManageSandbox(context.WithoutCancel(ctx), hostID); err != nil {
		slog.Warn("remember sandbox use", "host", hostID, "err", err)
	}
}

// managedSandbox is the boundary for automatic work. Listing the provider's
// machines makes them available for explicit actions, not for background use.
func managedSandbox(h protocol.Host) bool {
	return !h.IsLocal && h.Enabled && h.Kind == protocol.HostKindSandbox && h.Sandbox != nil && h.Sandbox.Managed
}

// eachRunningSandbox calls do for all running managed sandboxes at once, and waits.
func (s *Server) eachRunningSandbox(ctx context.Context, do func(h protocol.Host)) {
	if s.hosts == nil || s.sandboxes == nil || s.store == nil {
		return
	}
	all, err := s.hosts.ListHosts(ctx, protocol.HostListParams{})
	if err != nil {
		return // The next pass tries again.
	}
	var wg sync.WaitGroup
	defer wg.Wait()
	for _, h := range all {
		if !managedSandbox(h) || h.Status == protocol.HostStatusStopped {
			continue
		}
		if state := h.Sandbox.SandboxState; state != sandbox.StateRunning && state != "" {
			continue
		}
		wg.Go(func() { do(h) })
	}
}

// renewBoats extends the time of the Boat machines that work or were used. It
// must not wait for a host lock, nor one machine for another: a machine could
// stop meanwhile. Each takes at most about 15 seconds, so passes don't overlap.
func (s *Server) renewBoats(ctx context.Context, now time.Time) {
	s.eachRunningSandbox(ctx, func(h protocol.Host) {
		if !h.Sandbox.ProviderID.IsCloudVM() {
			return
		}
		prefs, err := s.store.GetPreferences(ctx)
		threshold, autoSleepDisabled, explicitAutoStop := s.sandboxIdleTime(h.Sandbox, prefs, err == nil, idleWithFewStarts)
		// Only live work or recent explicit activity should extend Boat's TTL.
		probeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		health, err := s.hosts.ProbeHostHealth(probeCtx, h.ID)
		cancel()
		liveBusy := err == nil && (health.ActiveRuns > 0 || health.ActiveTerminals > 0)
		ttl := sandbox.DefaultBoatTTLSeconds
		if threshold > 0 {
			ttl = max(int(threshold/time.Second), 1)
		}
		lastExplicit := s.explicitSandboxActivityTime(h.ID)
		lastRenewal := s.sandboxRenewed(h.ID)
		raisedAt := s.sandboxPrefRaisedTime()
		unrenewedUser := !lastExplicit.IsZero() && lastExplicit.After(lastRenewal.at)
		ttlGrew := lastRenewal.ttl > 0 && ttl > lastRenewal.ttl
		prefRaised := !explicitAutoStop && !raisedAt.IsZero() && raisedAt.After(lastRenewal.at)
		keepAwakeOff := autoSleepDisabled && (lastRenewal.at.IsZero() || now.Sub(lastRenewal.at) >= time.Duration(max(ttl/2, 30))*time.Second)
		// A provider can give less time at once than the user allows an idle machine.
		lease := sandbox.MaxLease(h.Sandbox.ProviderID)
		leaseEnds := lease > 0 && threshold > lease && now.Sub(lastRenewal.at) >= lease/2 &&
			now.Sub(s.sandboxActivityTime(h.ID, h.UpdatedAt, h.CreatedAt)) < threshold
		// Its last work got a long lease, and would keep it up if the hub goes away now.
		// A message that was just sent may not have started its run yet.
		workEnded := lease > 0 && err == nil && !liveBusy && lastRenewal.ttl > ttl && now.Sub(lastExplicit) >= defaultSandboxIdleCheckInterval
		if lease > 0 && err != nil {
			ttl = max(ttl, lastRenewal.ttl) // It may still work.
		}
		if liveBusy || unrenewedUser || ttlGrew || prefRaised || keepAwakeOff || leaseEnds || workEnded {
			got, kerr := ttl, error(nil)
			if liveBusy {
				got, kerr = s.keepBoatWorking(ctx, h.Sandbox, ttl)
			} else {
				kaCtx, kaCancel := context.WithTimeout(ctx, 10*time.Second)
				kerr = s.sandboxes.KeepAlive(kaCtx, h.Sandbox.ProviderID, h.Sandbox.SandboxID, ttl)
				kaCancel()
			}
			if kerr == nil {
				mark := lastExplicit
				if (liveBusy || keepAwakeOff || ttlGrew || prefRaised || leaseEnds || workEnded) && now.After(mark) {
					mark = now
				}
				if prefRaised && raisedAt.After(mark) {
					mark = raisedAt
				}
				if !mark.IsZero() {
					s.markSandboxActivityRenewed(h.ID, mark, got)
				}
			}
		}
		if liveBusy {
			s.touchSandboxBusy(h.ID, now)
		}
	})
}

// meetSandboxes connects a hub that has just started to the sandboxes whose
// agents went on without it: they wait for its account pool. It does so once
// for each, so that a machine that the user disconnects later stays so.
func (s *Server) meetSandboxes(ctx context.Context, _ time.Time) {
	slots := make(chan struct{}, 8)
	s.eachRunningSandbox(ctx, func(h protocol.Host) {
		if _, met := s.metSandboxes.Load(h.ID); met || h.Status == protocol.HostStatusProvisioning {
			return
		}
		slots <- struct{}{}
		defer func() { <-slots }()
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		health, err := s.hosts.ProbeHostHealth(ctx, h.ID)
		if err == nil && health.ActiveRuns > 0 {
			_, err = s.hosts.NoWakePeerClient(ctx, h.ID)
		}
		if err != nil {
			slog.Warn("look at a sandbox after the start", "host", h.ID, "err", client.WithoutURLSecrets(err.Error()))
			return // The next pass tries again.
		}
		s.metSandboxes.Store(h.ID, true)
	})
}

// findOldNovads finds the Boat machines where a setup by an older hub failed and
// left the novad from before it running. Their next use sets them up again. One
// that works is left alone until it is done. It looks once at each: a setup by
// this hub notes itself that it failed.
func (s *Server) findOldNovads(ctx context.Context, _ time.Time) {
	if s.cfg.SkipSandboxBootstrap {
		return
	}
	slots := make(chan struct{}, 8)
	s.eachRunningSandbox(ctx, func(h protocol.Host) {
		_, done := s.setupsLookedAt.Load(h.ID)
		if !h.Sandbox.ProviderID.IsCloudVM() || h.Status == protocol.HostStatusProvisioning ||
			h.Sandbox.NeedsBootstrap || done && !h.Sandbox.SetupFailed {
			return
		}
		slots <- struct{}{}
		defer func() { <-slots }()
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		err := s.whileBoatRuns(ctx, h.ID, func(h protocol.Host, _ func(), _ protocol.SandboxInstance, exec sandboxExec) error {
			left := h.Sandbox.SetupFailed // Its last use left it alone, as it worked.
			if h.Sandbox.NeedsBootstrap {
				return nil
			}
			if !left {
				var err error
				if left, err = sandbox.OldNovadLeft(exec); err != nil {
					return err
				}
			}
			if left {
				if works, err := s.novadWorks(ctx, h.ID); err != nil || works {
					return err // The next pass looks again.
				}
				slog.Info("an older novad runs in a sandbox after a failed setup", "host", h.ID)
				s.noteSetupFailed(ctx, h.ID)
			}
			s.setupsLookedAt.Store(h.ID, true)
			return nil
		})
		if err != nil {
			slog.Warn("look at the setup of a sandbox", "host", h.ID, "err", client.WithoutURLSecrets(err.Error()))
		}
	})
}

type sandboxExec = func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)

func (s *Server) execIn(ctx context.Context, sb *protocol.HostSandboxMeta) sandboxExec {
	return func(p protocol.SandboxExecParams) (protocol.SandboxExecResult, error) {
		return s.sandboxes.Exec(ctx, sb.ProviderID, sb.SandboxID, p)
	}
}

// whileBoatRuns calls do with the current record of a Boat machine, if Boat says
// that it runs now, and keeps the hub from stopping it or setting it up until do
// returns. It never wakes one.
func (s *Server) whileBoatRuns(ctx context.Context, hostID string, do func(h protocol.Host, disconnect func(), inst protocol.SandboxInstance, exec sandboxExec) error) (err error) {
	s.hosts.WithHostLock(ctx, hostID, func(disconnect func()) {
		var h protocol.Host
		if h, err = s.store.GetHost(ctx, hostID); err != nil || h.Sandbox == nil {
			return
		}
		id := h.Sandbox.SandboxID
		// Same lock order as Connect -> wakeSandboxHost.
		unlock := s.sandboxLifecycleLocks.Lock(id)
		defer unlock()
		if h, err = s.store.GetHost(ctx, hostID); err != nil || !h.Enabled || h.Sandbox == nil ||
			h.Sandbox.SandboxState != sandbox.StateRunning || h.Status == protocol.HostStatusStopped {
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		inst, gerr := s.sandboxes.Get(checkCtx, h.Sandbox.ProviderID, id)
		cancel()
		if gerr != nil || inst.State != sandbox.StateRunning {
			err = gerr // The idle pass records what became of it.
			return
		}
		inst.HostID = hostID
		err = do(h, disconnect, inst, s.execIn(ctx, h.Sandbox))
	})
	return err
}

// novadWorks reports whether a sandbox's novad has something that a restart
// would end.
func (s *Server) novadWorks(ctx context.Context, hostID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	health, err := s.hosts.ProbeHostHealth(ctx, hostID)
	return err == nil && (health.ActiveRuns > 0 || health.ActiveTerminals > 0), err
}

// prepareMessageHost has a machine ready for one request, and wakes it if needed.
// The request has to use the returned context, which wakes it no more.
//
// A websocket may still look connected after Boat starts archiving. Confirm
// the state before the first remote RPC, never replay a possibly delivered turn.
func (s *Server) prepareMessageHost(ctx context.Context, hostID string) (context.Context, error) {
	return s.prepareHost(ctx, hostID, true)
}

// prepareAwakeHost is prepareMessageHost for a machine that is awake. It wakes
// none, and returns errMachineAsleep.
func (s *Server) prepareAwakeHost(ctx context.Context, hostID string) (context.Context, error) {
	return s.prepareHost(ctx, hostID, false)
}

func (s *Server) reachedForTest(step string) {
	if s.atStepForTest != nil {
		s.atStepForTest(step)
	}
}

// connectAwake is Connect for a machine that runs, with a context that doesn't
// wake it. With repair, it also starts novad there if that is dead or marked.
func (s *Server) connectAwake(ctx context.Context, hostID string, repair bool) (protocol.Host, error) {
	h, err := s.store.GetHost(ctx, hostID)
	if err != nil {
		return h, err
	}
	marked := h.Sandbox != nil && h.Sandbox.NeedsBootstrap
	if !marked && h.Sandbox != nil && h.Sandbox.SetupFailed { // An older one was left alone, as it worked.
		if works, err := s.novadWorks(ctx, hostID); err == nil && !works {
			s.noteSetupFailed(ctx, hostID)
			marked = true
		}
	}
	marked = marked && repair // Without, the connection below fails.
	if !marked {
		h, err = s.hosts.Connect(ctx, hostID)
		if reason, _ := whyNotReached(err); err == nil || !repair || ctx.Err() != nil || reason != notReached {
			return h, err
		}
		s.reachedForTest("unreached")
	}
	// Nothing was sent yet.
	switch done, rerr := s.repairNovad(ctx, hostID, repairForUse); {
	case rerr != nil:
		return h, rerr
	case done == repairNotNeeded && !marked:
		// Another use may have repaired it and connected meanwhile. Without that, no
		// second try: the first one may have ended because another login was saved.
		if s.hosts.ConnectedPeerClient(hostID) == nil {
			return h, err
		}
		return s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	}
	s.reachedForTest("repaired")
	return s.hosts.Connect(ctx, hostID)
}

// enterHost is asked before work goes to a machine. If an older novad was left alone
// there, as it worked, and is done, this replaces it first, so that no new work starts
// on it. A message has seen to that when it comes here.
func (s *Server) enterHost(ctx context.Context, hostID, method string) (func(), error) {
	leave, err := s.enterSandbox(ctx, hostID, method)
	if err != nil || !hosts.MayWake(ctx, hostID) || s.cfg.SkipSandboxBootstrap {
		return leave, err
	}
	if strings.HasPrefix(method, "terminal.") && method != protocol.MethodTerminalCreate {
		return leave, nil // A terminal that is open is work itself, and each key comes here.
	}
	h, err := s.store.GetHost(ctx, strings.TrimSpace(hostID))
	if err != nil || !h.Enabled || h.Sandbox == nil || !h.Sandbox.SetupFailed || h.Sandbox.SandboxState != sandbox.StateRunning ||
		!h.Sandbox.ProviderID.IsCloudVM() || h.Status == protocol.HostStatusStopped {
		return leave, nil // The call itself wakes it, or says what is wrong.
	}
	_, err = s.connectAwake(ctx, h.ID, true)
	return leave, err
}

// prepareHost is one attempt to have a machine ready. It decides once whether that
// may wake it: only if wake is set and it doesn't run. If it turns out to be asleep
// later, the attempt ends with errMachineAsleep.
func (s *Server) prepareHost(ctx context.Context, hostID string, wake bool) (context.Context, error) {
	h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err == nil && !wake && h.Enabled && hosts.NeedsWake(h) {
		return ctx, errMachineAsleep
	}
	if err != nil || h.Sandbox == nil || !h.Sandbox.ProviderID.IsCloudVM() || !h.Enabled {
		return ctx, err
	}
	state := h.Sandbox.SandboxState
	if state == sandbox.StateRunning || state == sandbox.StateError || state == "" {
		state = s.reconcileBoatState(ctx, h, nil)
	}
	switch state {
	case sandbox.StateDeleted:
		return ctx, protocol.NewRPCError(protocol.ErrCodeNotFound, h.Sandbox.ProviderID.CloudName()+" machine was deleted. This message was not sent.", false)
	case sandbox.StateError:
		return ctx, protocol.NewRPCError(protocol.ErrCodeUnavailable, h.Sandbox.ProviderID.CloudName()+" reported a machine error. Check Machines & sandboxes before retrying.", true)
	}
	if !wake && state != sandbox.StateRunning && state != "" {
		return ctx, errMachineAsleep
	}
	// Connect serializes concurrent wake requests and verifies novad identity
	// and readiness before any permission check or message is forwarded.
	mayWake := wake && (state != sandbox.StateRunning || h.Status == protocol.HostStatusStopped)
	awake := hosts.WithoutWaking(ctx, hostID)
	var connected protocol.Host
	if mayWake || s.cfg.SkipSandboxBootstrap {
		connected, err = s.hosts.Connect(ctx, hostID)
	} else {
		connected, err = s.connectAwake(awake, hostID, wake)
	}
	if err != nil {
		return ctx, err
	}
	ctx = awake
	// Mark active admission before returning so a concurrent idle-reaper pass
	// acquiring the host lock after Connect sees fresh activity and aborts stop.
	now := time.Now().UTC()
	s.touchSandboxActivity(hostID, now)
	// A message sent just before Boat's archive deadline could otherwise start
	// a run that Boat archives before the next 30-second reaper tick. A machine
	// that was woken just now has only the time of an idle one. If this fails
	// there, the message goes all the same, and the next tick renews.
	if s.sandboxes != nil {
		ttl := s.effectiveBoatTTLSeconds(ctx, connected.Sandbox)
		last := s.sandboxRenewed(h.ID)
		refreshWindow := min(defaultSandboxIdleCheckInterval, time.Duration(max(ttl/2, 1))*time.Second)
		if last.at.IsZero() || now.Sub(last.at) >= refreshWindow || (last.ttl > 0 && max(ttl, workingBoatTTL) > last.ttl) {
			got, kerr := s.keepBoatWorking(ctx, h.Sandbox, ttl)
			if kerr == nil {
				s.markSandboxActivityRenewed(h.ID, now, got)
			} else if state == sandbox.StateRunning {
				// Boat may have started archiving between the state check and
				// the renewal. Reconcile using the post-Connect host snapshot
				// so a prior state transition does not skip the live lookup.
				state = s.reconcileBoatState(ctx, connected, nil)
				switch state {
				case sandbox.StateDeleted:
					return ctx, protocol.NewRPCError(protocol.ErrCodeNotFound, h.Sandbox.ProviderID.CloudName()+" machine was deleted. This message was not sent.", false)
				case sandbox.StateError:
					return ctx, protocol.NewRPCError(protocol.ErrCodeUnavailable, h.Sandbox.ProviderID.CloudName()+" reported a machine error. Check Machines & sandboxes before retrying.", true)
				case sandbox.StateStopping, sandbox.StateStopped, sandbox.StateStarting:
					return ctx, errMachineAsleep
				default:
					return ctx, protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("Could not confirm %s machine before sending: %v", h.Sandbox.ProviderID.CloudName(), kerr), true)
				}
			}
		}
	}
	s.reachedForTest("prepared")
	return ctx, nil
}
