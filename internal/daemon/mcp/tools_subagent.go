package mcp

import (
	"context"
	"encoding/json"
	"fmt"

	"glitched-nova/internal/protocol"
)

// All public names and aliases are normalized here. The parent always comes
// from the MCP session, never from agent-supplied arguments.
type subagentArgs struct {
	protocol.SubagentDraftParams
	Subagent        string                     `json:"subagent"`
	ThreadID        string                     `json:"thread_id"`
	ThreadIDCamel   string                     `json:"threadId"`
	InitialPrompt   string                     `json:"initialPrompt"`
	Project         string                     `json:"project_id"`
	Host            string                     `json:"host_id"`
	Provider        string                     `json:"provider_id"`
	Model           string                     `json:"model_id"`
	Permission      string                     `json:"permission_mode"`
	Worktree        string                     `json:"worktree"`
	WorktreeMode    string                     `json:"worktreeMode"`
	Placement       protocol.SubagentPlacement `json:"placement"`
	StackOn         string                     `json:"stack_on"`
	StackOnCamel    string                     `json:"stackOn"`
	BaseBranch      string                     `json:"base_branch"`
	BaseBranchCamel string                     `json:"baseBranch"`
	Text            string                     `json:"text"`
	Message         string                     `json:"message"`
	Path            string                     `json:"path"`
	Limit           int                        `json:"limit"`
	Body            string                     `json:"body"`
	Draft           bool                       `json:"draft"`
	CommitMessage   string                     `json:"commit_message"`
}

func (s *Server) subagentHandler(op string) toolHandler {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		a, err := decodeToolArgs[subagentArgs](raw)
		if err != nil {
			return nil, err
		}
		ref := firstNonEmptyStr(a.Ref, a.Subagent, a.ThreadID, a.ThreadIDCamel)
		if ref == "" && op != "create" && op != "draft" {
			return nil, errInvalidArgs("ref is required")
		}
		id, err := s.requireThreadID()
		if err != nil {
			return nil, err
		}
		if err := s.requireClient(); err != nil {
			return nil, err
		}
		start := protocol.SubagentStartParams{ParentThreadID: id, Ref: ref, Placement: a.Placement, StackOn: firstNonEmptyStr(a.StackOn, a.StackOnCamel), BaseBranch: firstNonEmptyStr(a.BaseBranch, a.BaseBranchCamel)}
		switch op {
		case "draft", "create":
			d := a.SubagentDraftParams
			d.ParentThreadID = id
			d.Ref = ref
			d.Prompt = firstNonEmptyStr(a.Prompt, a.InitialPrompt)
			d.ProjectID = firstNonEmptyStr(a.Project, a.ProjectID)
			d.ProviderID = firstNonEmptyStr(a.Provider, a.ProviderID)
			d.ModelID = firstNonEmptyStr(a.Model, a.ModelID)
			d.PermissionMode = protocol.PermissionMode(firstNonEmptyStr(a.Permission, string(a.PermissionMode)))
			if op == "create" && ref != "" {
				return nil, errInvalidArgs("revise an existing draft with subagent_draft")
			}
			worktree := firstNonEmptyStr(a.Worktree, a.WorktreeMode)
			if worktree != "" && worktree != "worktree" {
				return nil, errInvalidArgs("worktree %q is only for a Captain's crew, so nothing was done; use placement 'shared' (read-only) or 'fresh' (a new Git worktree with a branch of its own)", worktree)
			}
			if d.PermissionMode != "" {
				current, err := s.client.ThreadGet(ctx, id)
				if err != nil {
					return nil, err
				}
				if err := enforcePermissionCeiling(current.PermissionMode, d.PermissionMode); err != nil {
					return nil, err
				}
			}
			if host := firstNonEmptyStr(a.Host, a.HostID); host != "" {
				target, err := s.resolveTargetHost(ctx, host)
				if err != nil {
					return nil, err
				}
				d.HostID = target.ID
			}
			if start.Placement == "" {
				start.Placement = protocol.SubagentPlacementShared
				if worktree != "" || start.StackOn != "" || start.BaseBranch != "" {
					start.Placement = protocol.SubagentPlacementFresh
				}
			}
			result, err := s.client.SubagentDraft(ctx, d)
			if err != nil || op == "draft" || d.Prompt == "" {
				return result, err
			}
			start.Ref = result.Thread.ID
			started, err := s.client.SubagentStart(ctx, start)
			if err != nil {
				return nil, fmt.Errorf("draft %s was saved but could not start: %w", start.Ref, err)
			}
			return started, nil
		case "start":
			return s.client.SubagentStart(ctx, start)
		case "message":
			return s.client.SubagentMessage(ctx, protocol.SubagentMessageParams{ParentThreadID: id, Ref: ref, Text: firstNonEmptyStr(a.Text, a.Message)})
		case "read":
			return s.client.SubagentRead(ctx, protocol.SubagentReadParams{ParentThreadID: id, Ref: ref, Limit: a.Limit})
		case "diff":
			return s.client.SubagentDiff(ctx, protocol.SubagentDiffParams{ParentThreadID: id, Ref: ref, Path: a.Path})
		case "openPR":
			return s.client.SubagentOpenPR(ctx, protocol.SubagentOpenPRParams{ParentThreadID: id, Ref: ref, Title: a.Title, Body: a.Body, Draft: a.Draft, CommitMessage: a.CommitMessage})
		default:
			return nil, errInvalidArgs("unknown subagent operation")
		}
	}
}
