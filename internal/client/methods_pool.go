package client

import (
	"context"

	"glitched-nova/internal/protocol"
)

// --- pool.* ---

func (c *Client) PoolStatus(ctx context.Context) (*protocol.PoolStatus, error) {
	var out protocol.PoolStatus
	if err := c.Call(ctx, protocol.MethodPoolStatus, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolConfigGet(ctx context.Context) (*protocol.PoolConfig, error) {
	var out protocol.PoolConfig
	if err := c.Call(ctx, protocol.MethodPoolConfigGet, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolConfigSet(ctx context.Context, p protocol.PoolConfigUpdate) (*protocol.PoolConfig, error) {
	var out protocol.PoolConfig
	if err := c.Call(ctx, protocol.MethodPoolConfigSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountList(ctx context.Context) (*protocol.PoolAccountListResult, error) {
	var out protocol.PoolAccountListResult
	if err := c.Call(ctx, protocol.MethodPoolAccountList, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountAdd(ctx context.Context, p protocol.PoolAccountAddParams) (*protocol.PoolAccountAddResult, error) {
	var out protocol.PoolAccountAddResult
	if err := c.Call(ctx, protocol.MethodPoolAccountAdd, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountRemove(ctx context.Context, id string) (*protocol.PoolAccountRemoveResult, error) {
	var out protocol.PoolAccountRemoveResult
	if err := c.Call(ctx, protocol.MethodPoolAccountRemove, protocol.PoolAccountIDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountEnable(ctx context.Context, id string) (*protocol.PoolAccountSummary, error) {
	var out protocol.PoolAccountSummary
	if err := c.Call(ctx, protocol.MethodPoolAccountEnable, protocol.PoolAccountIDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountDisable(ctx context.Context, id string) (*protocol.PoolAccountSummary, error) {
	var out protocol.PoolAccountSummary
	if err := c.Call(ctx, protocol.MethodPoolAccountDisable, protocol.PoolAccountIDParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountSetPriority(ctx context.Context, p protocol.PoolAccountSetPriorityParams) (*protocol.PoolAccountSummary, error) {
	var out protocol.PoolAccountSummary
	if err := c.Call(ctx, protocol.MethodPoolAccountSetPriority, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountReorder(ctx context.Context, p protocol.PoolAccountReorderParams) (*protocol.PoolAccountListResult, error) {
	var out protocol.PoolAccountListResult
	if err := c.Call(ctx, protocol.MethodPoolAccountReorder, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolAccountRefreshUsage(ctx context.Context, id string) (*protocol.PoolAccountSummary, error) {
	var out protocol.PoolAccountSummary
	if err := c.Call(ctx, protocol.MethodPoolAccountRefreshUsage, protocol.PoolAccountRefreshParams{ID: id}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolLoginClaudeStart(ctx context.Context) (*protocol.PoolClaudeLoginStartResult, error) {
	var out protocol.PoolClaudeLoginStartResult
	if err := c.Call(ctx, protocol.MethodPoolLoginClaudeStart, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolLoginClaudeComplete(ctx context.Context, p protocol.PoolClaudeLoginCompleteParams) (*protocol.PoolAccountSummary, error) {
	var out protocol.PoolAccountSummary
	if err := c.Call(ctx, protocol.MethodPoolLoginClaudeComplete, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolLoginCodexStart(ctx context.Context) (*protocol.PoolCodexLoginStartResult, error) {
	var out protocol.PoolCodexLoginStartResult
	if err := c.Call(ctx, protocol.MethodPoolLoginCodexStart, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolLoginCodexPoll(ctx context.Context, sessionID string) (*protocol.PoolCodexLoginPollResult, error) {
	var out protocol.PoolCodexLoginPollResult
	if err := c.Call(ctx, protocol.MethodPoolLoginCodexPoll, protocol.PoolCodexLoginPollParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolLoginCodexCancel(ctx context.Context, sessionID string) (*protocol.PoolCodexLoginCancelResult, error) {
	var out protocol.PoolCodexLoginCancelResult
	if err := c.Call(ctx, protocol.MethodPoolLoginCodexCancel, protocol.PoolCodexLoginCancelParams{SessionID: sessionID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolRoutingSet(ctx context.Context, p protocol.PoolRoutingSetParams) (*protocol.PoolAvailability, error) {
	var out protocol.PoolAvailability
	if err := c.Call(ctx, protocol.MethodPoolRoutingSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolBypassSet(ctx context.Context, p protocol.PoolBypassSetParams) (*protocol.PoolBypassStatus, error) {
	var out protocol.PoolBypassStatus
	if err := c.Call(ctx, protocol.MethodPoolBypassSet, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolBypassGet(ctx context.Context, threadID string) (*protocol.PoolBypassStatus, error) {
	var out protocol.PoolBypassStatus
	if err := c.Call(ctx, protocol.MethodPoolBypassGet, protocol.PoolBypassGetParams{ThreadID: threadID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) PoolTokenRotate(ctx context.Context, hostID string) (*protocol.PoolHubTokenSummary, error) {
	var out protocol.PoolHubTokenSummary
	if err := c.Call(ctx, protocol.MethodPoolTokenRotate, protocol.PoolTokenRotateParams{HostID: hostID}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
