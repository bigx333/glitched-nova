package server

import (
	"context"

	"glitched-nova/internal/protocol"
)

func (s *Server) instaBoxCaptain(ctx context.Context, captainID string) bool {
	if provider, _ := s.crewSandboxProvider(); provider == protocol.SandboxProviderInstaBox {
		return true
	}
	linked, err := s.hasInstaBoxCrew(ctx, captainID)
	return linked || err != nil // Fail closed when placement cannot be verified.
}

func (s *Server) hasInstaBoxCrew(ctx context.Context, captainID string) (bool, error) {
	links, err := s.store.CrewLinksOf(ctx, captainID)
	if err != nil {
		return false, err
	}
	for _, l := range links {
		if l.Archived || !s.isRemoteHost(l.HostID) {
			continue
		}
		h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: l.HostID})
		if err != nil {
			return false, err
		}
		if h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderInstaBox {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) checkInstaBoxPlacement(ctx context.Context, captain protocol.Thread, target crewTarget, userSelected bool) (bool, error) {
	if target.provider == protocol.SandboxProviderInstaBox {
		return true, nil
	}
	if target.hostID != "" && s.isRemoteHost(target.hostID) {
		h, err := s.hosts.GetHost(ctx, protocol.HostGetParams{ID: target.hostID})
		if err != nil {
			return false, err
		}
		if h.Sandbox != nil && h.Sandbox.ProviderID == protocol.SandboxProviderInstaBox {
			if !userSelected {
				return false, forbidden("Only the user can select an existing InstaBox VM for a new crew.")
			}
			return true, nil
		}
	}
	if !userSelected && s.instaBoxCaptain(ctx, captain.ID) {
		return false, forbidden("This Captain runs crew on InstaBox. Only the user can select a different machine. Do not start a local worker.")
	}
	return false, nil
}
