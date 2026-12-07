package mcp

import (
	"context"
	"encoding/json"

	"glitched-nova/internal/protocol"
)

func (s *Server) registerPstackTools() {
	s.registerTool(
		"provider_capabilities",
		"List installed and authenticated agent providers, available models, and supported reasoning effort levels on the local or target host (used by setup workflows such as /setup-pstack).",
		objSchema(map[string]any{
			"host_id": strSchema("Optional target host ID. Defaults to the local host when omitted."),
			"hostId":  strSchema("Alias for host_id."),
			"refresh": boolSchema("Refresh live provider probe and model discovery when true."),
		}),
		s.handleProviderCapabilities,
	)

	s.registerTool(
		"pstack_status",
		"Inspect Nova's managed pstack skill pack status including enabled state, installed version, packDir, skillsDir, agentsDir, and modelsPath.",
		objSchema(map[string]any{}),
		s.handlePstackStatus,
	)
}

func (s *Server) handleProviderCapabilities(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		HostSnake string `json:"host_id"`
		HostCamel string `json:"hostId"`
		Refresh   bool   `json:"refresh"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	var res protocol.ProviderCapabilitiesResult
	if err := s.client.Call(ctx, protocol.MethodProviderCapabilities, protocol.ProviderCapabilitiesParams{
		HostID:  firstNonEmptyStr(args.HostSnake, args.HostCamel),
		Refresh: args.Refresh,
	}, &res); err != nil {
		return nil, err
	}
	if res.Providers == nil {
		res.Providers = []protocol.ProviderCapabilitySummary{}
	}
	return &res, nil
}

func (s *Server) handlePstackStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	if err := s.requireClient(); err != nil {
		return nil, err
	}

	var res protocol.PstackStatus
	if err := s.client.Call(ctx, protocol.MethodPstackStatus, nil, &res); err != nil {
		return nil, err
	}
	return &res, nil
}
