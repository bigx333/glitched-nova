package server

import (
	"context"
	"errors"
	"strings"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (s *Server) handlePRAutopilotRPC(ctx context.Context, req protocol.Request) (any, error) {
	if req.Method == protocol.MethodPRAutopilotList {
		p, err := decodeParams[protocol.PRAutopilotListParams](req.Params)
		if err != nil {
			return nil, err
		}
		if hostID := s.resolveProjectHost(ctx, p.ProjectID); hostID != "" {
			var remote protocol.PRAutopilotListResult
			if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
				return nil, err
			}
			return remote, nil
		}
		items, err := s.store.ListPRAutopilots(ctx, p)
		return protocol.PRAutopilotListResult{Items: items}, err
	}
	p, err := decodeParams[protocol.PRAutopilotSetParams](req.Params)
	if err != nil {
		return nil, err
	}
	p.ThreadID = strings.TrimSpace(p.ThreadID)
	if p.ThreadID == "" {
		return nil, store.ErrInvalidInput
	}
	if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
		var remote protocol.PRAutopilot
		if err := s.proxyTypedRPC(ctx, hostID, req.Method, p, &remote); err != nil {
			return nil, err
		}
		return remote, nil
	}
	if req.Method == protocol.MethodPRAutopilotSet {
		return s.autopilot.Set(ctx, p)
	}
	a, err := s.store.GetPRAutopilot(ctx, p.ThreadID)
	if errors.Is(err, store.ErrNotFound) && req.Method == protocol.MethodPRAutopilotGet {
		th, err := s.store.GetThread(ctx, p.ThreadID)
		if err != nil {
			return nil, err
		}
		return protocol.PRAutopilot{ThreadID: th.ID, ProjectID: th.ProjectID}, nil
	}
	if err != nil {
		return nil, err
	}
	if req.Method == protocol.MethodPRAutopilotTrigger {
		if !a.Enabled {
			return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "Autopilot is disabled", false)
		}
		s.autopilot.Trigger(p.ThreadID)
	}
	return a, nil
}
