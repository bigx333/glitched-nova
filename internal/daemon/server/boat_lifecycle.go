package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/store"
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
		if _, err := s.store.GetHost(ctx, h.ID); errors.Is(err, store.ErrNotFound) {
			return // It was deleted while this waited; the record of the sandbox goes next.
		}
		stored, err := s.store.GetSandbox(ctx, id)
		if err != nil || stored.HostID != h.ID || stored.ProviderID != protocol.SandboxProviderBoat {
			return
		}
		state = stored.State
		if state == sandbox.StateDeleted || state != h.Sandbox.SandboxState {
			return
		}
		if listed != nil && listed.State == state {
			// Refresh mutable provider details even when there was no state
			// change. Preserve the endpoint, routing and last wake error.
			updateBoatDetails(&stored, *listed)
			_, _ = s.store.UpsertSandbox(ctx, stored)
			return
		}
		checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		live, err := s.sandboxes.Get(checkCtx, protocol.SandboxProviderBoat, id)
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
		stored.State, stored.LastError = live.State, live.LastError
		updateBoatDetails(&stored, live)
		saved, err := s.store.UpsertSandbox(ctx, stored)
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
		if state == sandbox.StateDeleted {
			if err := s.keepDeletedMachine(ctx, h); err != nil {
				slog.Error("keep the chats of a deleted sandbox", "err", err)
			}
		}
		scope := protocol.HintScopes{HostID: h.ID}
		s.engine.EmitHint(ctx, protocol.TableSandboxes, protocol.HintUpdate, id, scope)
		s.engine.EmitHint(ctx, protocol.TableHosts, protocol.HintUpdate, h.ID, scope)
	})
	return state
}

// saveListedSandbox stores a sandbox as its provider listed it. The list can be
// older than a delete, so one that was known must still be, and none may be
// about to go.
func (s *Server) saveListedSandbox(ctx context.Context, inst protocol.SandboxInstance, known bool) {
	unlock, ok := s.sandboxDeleteLocks.TryLock(inst.ID)
	if !ok {
		return
	}
	defer unlock()
	if _, err := s.store.GetSandbox(ctx, inst.ID); known && errors.Is(err, store.ErrNotFound) {
		return
	}
	if saved, err := s.store.UpsertSandbox(ctx, inst); err == nil {
		s.syncSandboxHostRecord(ctx, saved, nil, false, 0, false)
	}
}

func updateBoatDetails(stored *protocol.SandboxInstance, live protocol.SandboxInstance) {
	stored.Name = firstString(live.Name, stored.Name)
	stored.Size = firstString(live.Size, stored.Size)
	stored.DesktopURL = live.DesktopURL
	stored.Labels, stored.ProviderMeta = live.Labels, live.ProviderMeta
}

// A websocket may still look connected after Boat starts archiving. Confirm
// the state before the first remote RPC, never replay a possibly delivered turn.
func (s *Server) prepareMessageHost(ctx context.Context, hostID string) error {
	return s.prepareHost(ctx, hostID, true)
}

// prepareAwakeHost is prepareMessageHost for a machine that is awake. It wakes
// none, and returns errMachineAsleep.
func (s *Server) prepareAwakeHost(ctx context.Context, hostID string) error {
	return s.prepareHost(ctx, hostID, false)
}

func (s *Server) prepareHost(ctx context.Context, hostID string, wake bool) error {
	h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: hostID})
	if err == nil && !wake && h.Enabled && hosts.NeedsWake(h) {
		return errMachineAsleep
	}
	if err != nil || h.Sandbox == nil || h.Sandbox.ProviderID != protocol.SandboxProviderBoat || !h.Enabled {
		return err
	}
	state := h.Sandbox.SandboxState
	if state == sandbox.StateRunning || state == sandbox.StateError || state == "" {
		state = s.reconcileBoatState(ctx, h, nil)
	}
	switch state {
	case sandbox.StateDeleted:
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "Boat machine was deleted. This message was not sent.", false)
	case sandbox.StateError:
		return protocol.NewRPCError(protocol.ErrCodeUnavailable, "Boat reported a machine error. Check Machines & sandboxes before retrying.", true)
	}
	if !wake && state != sandbox.StateRunning && state != "" {
		return errMachineAsleep
	}
	// Connect serializes concurrent wake requests and verifies novad identity
	// and readiness before any permission check or message is forwarded.
	connected, err := s.hosts.Connect(ctx, hostID)
	if err != nil {
		return err
	}
	// Mark active admission before returning so a concurrent idle-reaper pass
	// acquiring the host lock after Connect sees fresh activity and aborts stop.
	now := time.Now().UTC()
	s.touchSandboxActivity(hostID, now)
	// A message sent just before Boat's archive deadline could otherwise start
	// a run that Boat archives before the next 30-second reaper tick.
	if s.sandboxes != nil && state == sandbox.StateRunning {
		ttl := s.effectiveBoatTTLSeconds(ctx, connected.Sandbox)
		last := s.sandboxRenewed(h.ID)
		refreshWindow := min(defaultSandboxIdleCheckInterval, time.Duration(max(ttl/2, 1))*time.Second)
		if last.at.IsZero() || now.Sub(last.at) >= refreshWindow || (last.ttl > 0 && ttl > last.ttl) {
			kaCtx, kaCancel := context.WithTimeout(ctx, 5*time.Second)
			kerr := s.sandboxes.KeepAlive(kaCtx, protocol.SandboxProviderBoat, h.Sandbox.SandboxID, ttl)
			kaCancel()
			if kerr == nil {
				s.markSandboxActivityRenewed(h.ID, now, ttl)
			} else {
				// Boat may have started archiving between the state check and
				// the renewal. Reconcile using the post-Connect host snapshot
				// so a prior state transition does not skip the live lookup.
				state = s.reconcileBoatState(ctx, connected, nil)
				switch state {
				case sandbox.StateDeleted:
					return protocol.NewRPCError(protocol.ErrCodeNotFound, "Boat machine was deleted. This message was not sent.", false)
				case sandbox.StateError:
					return protocol.NewRPCError(protocol.ErrCodeUnavailable, "Boat reported a machine error. Check Machines & sandboxes before retrying.", true)
				case sandbox.StateStopping, sandbox.StateStopped, sandbox.StateStarting:
					if !wake {
						return errMachineAsleep
					}
					_, err = s.hosts.Connect(ctx, hostID)
					return err
				default:
					return protocol.NewRPCError(protocol.ErrCodeUnavailable, fmt.Sprintf("Could not confirm Boat machine before sending: %v", kerr), true)
				}
			}
		}
	}
	return nil
}
