package server

import (
	"context"
	"strings"

	"glitched-nova/internal/protocol"
)

func (s *Server) handleDriveSyncMount(ctx context.Context, req protocol.Request) (any, error) {
	p, err := decodeParams[protocol.DriveSyncMountParams](req.Params)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(p.ThreadID) == "" {
		return nil, protocol.NewRPCError(protocol.ErrCodeInvalidRequest, "threadId is required", false)
	}
	// The MCP agent credential needs only the pre-dispatch Captain flush.
	agent := rpcScopeFromContext(ctx) == protocol.ScopeAgent
	if agent && p.Action != "flush" {
		return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "agent may only flush a Captain mount", false)
	}
	if hostID := s.resolveThreadHost(ctx, p.ThreadID); hostID != "" {
		return s.hosts.ProxyRPC(ctx, hostID, req.Method, p)
	}
	thread, err := s.store.GetThread(ctx, p.ThreadID)
	if err != nil {
		return nil, err
	}
	if agent && thread.Kind != protocol.ThreadKindCaptain {
		return nil, protocol.NewRPCError(protocol.ErrCodeForbidden, "expected Captain thread", false)
	}
	return s.engine.DriveSyncMount(ctx, thread, p.Action, thread.ActiveRunID)
}
