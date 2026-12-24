package client

import (
	"context"

	"glitched-nova/internal/protocol"
)

func (c *Client) SubagentDraft(ctx context.Context, p protocol.SubagentDraftParams) (*protocol.SubagentResult, error) {
	var out protocol.SubagentResult
	if err := c.Call(ctx, protocol.MethodSubagentDraft, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentStart(ctx context.Context, p protocol.SubagentStartParams) (*protocol.SubagentResult, error) {
	var out protocol.SubagentResult
	if err := c.Call(ctx, protocol.MethodSubagentStart, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentMessage(ctx context.Context, p protocol.SubagentMessageParams) (*protocol.SubagentResult, error) {
	var out protocol.SubagentResult
	if err := c.Call(ctx, protocol.MethodSubagentMessage, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentRead(ctx context.Context, p protocol.SubagentReadParams) (*protocol.SubagentReadResult, error) {
	var out protocol.SubagentReadResult
	if err := c.Call(ctx, protocol.MethodSubagentRead, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentList(ctx context.Context, p protocol.SubagentListParams) (*protocol.SubagentListResult, error) {
	var out protocol.SubagentListResult
	if err := c.Call(ctx, protocol.MethodSubagentList, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentStop(ctx context.Context, p protocol.SubagentStopParams) (*protocol.SubagentStopResult, error) {
	var out protocol.SubagentStopResult
	if err := c.Call(ctx, protocol.MethodSubagentStop, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentDiff(ctx context.Context, p protocol.SubagentDiffParams) (*protocol.GitDiffResult, error) {
	var out protocol.GitDiffResult
	if err := c.Call(ctx, protocol.MethodSubagentDiff, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) SubagentOpenPR(ctx context.Context, p protocol.SubagentOpenPRParams) (*protocol.PullRequest, error) {
	var out protocol.PullRequest
	if err := c.Call(ctx, protocol.MethodSubagentOpenPR, p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
