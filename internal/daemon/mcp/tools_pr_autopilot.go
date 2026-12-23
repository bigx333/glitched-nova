package mcp

import (
	"context"
	"encoding/json"

	"glitched-nova/internal/protocol"
)

func (s *Server) registerPRAutopilotTools() {
	s.registerTool("pr_autopilot_status", "Read PR Autopilot, review status and fix budgets for the current thread.", objSchema(map[string]any{}), s.autopilotRead(false))
	s.registerTool("pr_autopilot_set", "Configure PR Autopilot for this thread. Enabling authorizes bounded automatic fixes, commits and non-force pushes. Auto-review posts COMMENT reviews.", objSchema(map[string]any{
		"enabled":             boolSchema("Watch and automatically fix this PR."),
		"auto_review_enabled": boolSchema("Independently review each new PR head."),
		"repo_full_name":      strSchema("GitHub owner/repository. Required on first configuration."),
		"number":              intMinSchema("PR number. Required on first configuration.", 1),
	}), s.autopilotSet)
	s.registerTool("pr_autopilot_trigger", "Schedule an immediate recheck of this thread's enabled PR Autopilot.", objSchema(map[string]any{}), s.autopilotRead(true))
}

func (s *Server) autopilotRead(trigger bool) toolHandler {
	return func(ctx context.Context, _ json.RawMessage) (any, error) {
		id, err := s.requireThreadID()
		if err != nil {
			return nil, err
		}
		if err = s.requireClient(); err != nil {
			return nil, err
		}
		p := protocol.PRAutopilotParams{ThreadID: id}
		if trigger {
			return s.client.PRAutopilotTrigger(ctx, p)
		}
		return s.client.PRAutopilotGet(ctx, p)
	}
}

func (s *Server) autopilotSet(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Repo    string `json:"repo_full_name"`
		Number  int    `json:"number"`
		Enabled *bool  `json:"enabled"`
		Review  *bool  `json:"auto_review_enabled"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if args.Enabled == nil && args.Review == nil {
		return nil, errInvalidArgs("provide enabled or auto_review_enabled")
	}
	id, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err = s.requireClient(); err != nil {
		return nil, err
	}
	return s.client.PRAutopilotSet(ctx, protocol.PRAutopilotSetParams{ThreadID: id, RepoFullName: args.Repo, PRNumber: args.Number, Enabled: args.Enabled, AutoReviewEnabled: args.Review})
}
