package server

import (
	"context"
	"errors"
	"time"

	"glitched-nova/internal/protocol"
)

// Only reuse a VM linked to this Captain. A configured account alone doesn't
// grant access to another Captain's machine.
func (s *Server) instaBoxCrewHost(ctx context.Context, captainID string) (string, error) {
	links, err := s.store.CrewLinksOf(ctx, captainID)
	if err != nil {
		return "", err
	}
	for _, l := range links {
		if l.Archived || !s.isRemoteHost(l.HostID) {
			continue
		}
		h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: l.HostID})
		if err != nil {
			return "", err
		}
		if h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderInstaBox {
			return l.HostID, nil
		}
	}
	return "", nil
}

func (s *Server) instaBoxCaptain(ctx context.Context, captainID string) bool {
	if provider, _ := s.crewSandboxProvider(); provider == protocol.SandboxProviderInstaBox {
		return true
	}
	host, err := s.instaBoxCrewHost(ctx, captainID)
	return err != nil || host != ""
}

func (s *Server) crewQueue(ctx context.Context, captain protocol.Thread, target crewTarget) (bool, error) {
	if target.provider == protocol.SandboxProviderInstaBox {
		return true, nil
	}
	if target.hostID != "" && s.isRemoteHost(target.hostID) {
		h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: target.hostID})
		if err != nil {
			return false, err
		}
		if h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderInstaBox {
			return true, nil
		}
	}
	if rpcScopeFromContext(ctx) == protocol.ScopeAgent && s.instaBoxCaptain(ctx, captain.ID) {
		return false, forbidden("This Captain queues work on InstaBox. Only the user can select a different machine. Do not start a local worker.")
	}
	return false, nil
}

func (it *launchItem) queuedForInstaBox() bool {
	return it.Params.Crew != nil && it.Params.Crew.InstaBoxQueue && len(it.Launch.Steps) > 0 && it.Launch.Steps[0].Key == protocol.LaunchStepCrewQueue && it.Launch.Steps[0].Status == protocol.LaunchStepRunning
}

// Only setup consumes a VM reservation. Persist the transition before starting
// any work so a restart can resume waiting launches without replaying setup.
func (m *launchManager) admitInstaBox(ctx context.Context, it *launchItem, hostID string, timeout time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.checkCrewLimitLocked(ctx, hostID); err != nil {
		return err
	}
	now := time.Now().UTC()
	it.until = now.Add(timeout + sandboxCleanupLimit)
	if it.Launch.HostID != hostID {
		thread := *it.Params.Thread
		thread.HostID = hostID
		it.Params.Thread = &thread
		it.Launch.HostID = hostID
		it.Launch.Steps = protocol.NewLaunch(it.Params, now).Steps
	}
	it.Launch.SetStep(protocol.LaunchStepCrewQueue, "", "", protocol.LaunchStepDone, "", now)
	it.Launch.Rev++
	if err := m.s.store.SaveLaunch(ctx, it.LaunchRecord); err != nil {
		return err
	}
	m.publishLocked(it.Launch)
	return nil
}

func (m *launchManager) firstInQueue(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.items[id]
	if current == nil || current.Launch.Status != protocol.LaunchRunning {
		return false
	}
	for _, other := range m.items {
		if other == current || other.Params.Crew == nil || !other.Params.Crew.InstaBoxQueue || other.Params.Crew.CaptainID != current.Params.Crew.CaptainID || other.cancel == nil {
			continue
		}
		if d := other.Launch.StartedAt.Compare(current.Launch.StartedAt); d < 0 || d == 0 && other.Launch.ID < id {
			return false
		}
	}
	return true
}

// The host's active_runs summary can lag. Ask the VM for the actual threads
// before dispatching, including background work and turns awaiting approval.
func (m *launchManager) waitInstaBox(ctx context.Context, p *protocol.LaunchStartParams) error {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.firstInQueue(p.ID) {
			hostID := p.Thread.HostID
			if _, cloud := protocol.ParseCloudProviderHostID(hostID); cloud {
				var err error
				hostID, err = m.s.instaBoxCrewHost(ctx, p.Crew.CaptainID)
				if err != nil {
					return err
				}
				if hostID == "" {
					return nil
				}
			}
			var list protocol.ThreadListResult
			done, err := m.wake(ctx, hostID)
			if err != nil {
				return err
			}
			probe, cancel := context.WithTimeout(ctx, launchTimeout)
			err = m.s.proxyTypedRPC(probe, hostID, protocol.MethodCaptainCrewList, protocol.IDParams{ID: p.Crew.CaptainID}, &list)
			cancel()
			done()
			if err != nil {
				return m.s.withoutAddress(ctx, hostID, err)
			}
			busy := false
			for _, th := range list.Threads {
				if th.AtWork() || th.Status == protocol.ThreadStatusWaiting || th.Status == "starting" {
					busy = true
					break
				}
			}
			if !busy {
				if len(list.Threads) == 0 && p.Crew.ShareWith != "" {
					return errors.New("the shared InstaBox crew is no longer available")
				}
				p.Thread.HostID = hostID
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
