package server

import (
	"context"

	"glitched-nova/internal/protocol"
)

// markPoolAuthenticated reports local Claude/Codex as signed in when the
// account pool will serve their sessions.
func (s *Server) markPoolAuthenticated(ctx context.Context, providers []protocol.ProviderInfo) {
	for i := range providers {
		p := protocol.PoolProvider(providers[i].ID)
		if !p.Valid() || !s.pool.CanServe(ctx, p) {
			continue
		}
		providers[i].Authenticated = true
		if providers[i].AccountLabel == "" {
			providers[i].AccountLabel = "Account Pool"
		}
	}
}

func (s *Server) handlePoolRPC(ctx context.Context, req protocol.Request) (any, error) {
	pool := s.pool
	switch req.Method {
	case protocol.MethodPoolStatus:
		return pool.Status(ctx)

	case protocol.MethodPoolConfigGet:
		return pool.GetConfig(ctx)

	case protocol.MethodPoolConfigSet:
		p, err := decodeParams[protocol.PoolConfigUpdate](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.UpdateConfig(ctx, p)

	case protocol.MethodPoolAccountList:
		accounts, err := pool.ListAccounts(ctx)
		return protocol.PoolAccountListResult{Accounts: accounts}, err

	case protocol.MethodPoolAccountAdd:
		p, err := decodeParams[protocol.PoolAccountAddParams](req.Params)
		if err != nil {
			return nil, err
		}
		account, err := pool.AddAccount(ctx, p)
		return protocol.PoolAccountAddResult{Account: account}, err

	case protocol.MethodPoolAccountRemove:
		p, err := decodeParams[protocol.PoolAccountIDParams](req.Params)
		if err != nil {
			return nil, err
		}
		removed, err := pool.RemoveAccount(ctx, p.ID)
		return protocol.PoolAccountRemoveResult{Removed: removed}, err

	case protocol.MethodPoolAccountEnable, protocol.MethodPoolAccountDisable:
		p, err := decodeParams[protocol.PoolAccountIDParams](req.Params)
		if err != nil {
			return nil, err
		}
		if req.Method == protocol.MethodPoolAccountEnable {
			return pool.EnableAccount(ctx, p.ID)
		}
		return pool.DisableAccount(ctx, p.ID)

	case protocol.MethodPoolAccountSetPriority:
		p, err := decodeParams[protocol.PoolAccountSetPriorityParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.SetPriority(ctx, p.AccountID, p.Priority)

	case protocol.MethodPoolAccountReorder:
		p, err := decodeParams[protocol.PoolAccountReorderParams](req.Params)
		if err != nil {
			return nil, err
		}
		accounts, err := pool.ReorderAccounts(ctx, p.Provider, p.AccountIDs)
		return protocol.PoolAccountListResult{Accounts: accounts}, err

	case protocol.MethodPoolAccountRefreshUsage:
		p, err := decodeParams[protocol.PoolAccountRefreshParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.RefreshUsage(ctx, p.ID)

	case protocol.MethodPoolLoginClaudeStart:
		return pool.StartClaudeLogin(), nil

	case protocol.MethodPoolLoginClaudeComplete:
		p, err := decodeParams[protocol.PoolClaudeLoginCompleteParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.CompleteClaudeLogin(ctx, p.SessionID, p.Pasted)

	case protocol.MethodPoolLoginCodexStart:
		return pool.StartCodexLogin(ctx)

	case protocol.MethodPoolLoginCodexPoll:
		p, err := decodeParams[protocol.PoolCodexLoginPollParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.PollCodexLogin(ctx, p.SessionID), nil

	case protocol.MethodPoolLoginCodexCancel:
		p, err := decodeParams[protocol.PoolCodexLoginCancelParams](req.Params)
		if err != nil {
			return nil, err
		}
		return protocol.PoolCodexLoginCancelResult{Cancelled: pool.CancelCodexLogin(p.SessionID)}, nil

	case protocol.MethodPoolRoutingSet:
		p, err := decodeParams[protocol.PoolRoutingSetParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.SetRouting(ctx, p.Provider, p.Enabled)

	case protocol.MethodPoolBypassSet:
		p, err := decodeParams[protocol.PoolBypassSetParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.SetBypass(ctx, p.ThreadID, p.Bypassed)

	case protocol.MethodPoolBypassGet:
		p, err := decodeParams[protocol.PoolBypassGetParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.GetBypass(ctx, p.ThreadID)

	case protocol.MethodPoolTokenRotate:
		p, err := decodeParams[protocol.PoolTokenRotateParams](req.Params)
		if err != nil {
			return nil, err
		}
		return pool.RotateToken(ctx, p.HostID)
	}
	return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, req.Method, false)
}
