package server

import (
	"context"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/protocol"
)

func (s *Server) handleProviderCapabilities(ctx context.Context, req protocol.Request) (any, error) {
	var p protocol.ProviderCapabilitiesParams
	if len(req.Params) > 0 {
		var err error
		p, err = decodeParams[protocol.ProviderCapabilitiesParams](req.Params)
		if err != nil {
			return nil, err
		}
	}
	if s.isRemoteHost(p.HostID) {
		hostID := p.HostID
		p.HostID = ""
		var remote protocol.ProviderCapabilitiesResult
		if err := s.proxyTypedRPC(ctx, hostID, protocol.MethodProviderCapabilities, p, &remote); err != nil {
			return nil, err
		}
		for i := range remote.Providers {
			remote.Providers[i].Models = stampModelHostID(remote.Providers[i].Models, hostID)
		}
		return remote, nil
	}

	var (
		infos []protocol.ProviderInfo
		err   error
	)
	if p.Refresh {
		infos, err = s.registry.Refresh(ctx)
	} else {
		infos, err = s.registry.Providers(ctx)
	}
	if err != nil {
		return nil, err
	}

	summaries := make([]protocol.ProviderCapabilitySummary, 0, len(infos))
	for _, info := range infos {
		models := info.Models
		if p.Refresh || len(models) == 0 {
			if fetched, merr := s.registry.Models(ctx, info.ID); merr == nil && len(fetched) > 0 {
				models = fetched
			}
		}
		caps := info.Capabilities
		if ad, aerr := s.registry.Get(info.ID); aerr == nil {
			caps = ad.Capabilities()
		}
		summaries = append(summaries, protocol.ProviderCapabilitySummary{
			ID:            info.ID,
			Name:          info.Name,
			Available:     info.Available,
			Authenticated: info.Authenticated,
			DefaultModel:  info.DefaultModel,
			Models:        stampModelHostID(models, hosts.LocalHostIDAlias),
			Capabilities:  caps,
		})
	}
	if p.Refresh {
		s.engine.EmitHint(ctx, protocol.TableProviders, protocol.HintUpdate, "providers", protocol.HintScopes{})
	}
	return protocol.ProviderCapabilitiesResult{Providers: summaries}, nil
}
