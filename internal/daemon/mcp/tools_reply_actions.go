package mcp

import (
	"context"
	"encoding/json"
	"strings"

	"glitched-nova/internal/protocol"
)

func (s *Server) registerReplyActionTools() {
	s.registerTool(
		"reply_actions",
		"Attach clickable action buttons to your reply. Offer 1 to 4 concrete, self-contained next steps. Pick target 'subagent' when the work feeds back into this conversation: it runs as a child of this thread and its result wakes you. Pick target 'thread' for separate work the user may follow on its own. Nothing runs until the user clicks a button, and a click never interrupts this thread. Call it before you write the reply text, then put each returned markdown link, [Label](action:<id>), inline on the bullet or line it belongs to. Buttons you do not place inline render below the reply.",
		objSchema(map[string]any{
			"actions": map[string]any{
				"type":        "array",
				"description": "Buttons to attach, in display order.",
				"minItems":    1,
				"items": objSchema(map[string]any{
					"label":    strSchema("Short button label, e.g. 'Write the migration'."),
					"prompt":   strSchema("Complete, self-contained brief sent as the first message of the new thread or subagent."),
					"target":   enumSchema("string", "'subagent' reports back to this thread; 'thread' starts standalone work.", string(protocol.ReplyActionTargetThread), string(protocol.ReplyActionTargetSubagent)),
					"model":    strSchema("Optional model override, as 'model' or 'provider/model'. Defaults to this thread's model."),
					"model_id": strSchema("Alias for model."),
					"modelId":  strSchema("Alias for model."),
					"cwd":      strSchema("Optional working directory inside this thread's workspace or project."),
				}, "label", "prompt", "target"),
			},
		}, "actions"),
		s.handleReplyActions,
	)
}

func (s *Server) handleReplyActions(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeToolArgs[struct {
		Actions []struct {
			Label        string `json:"label"`
			Prompt       string `json:"prompt"`
			Target       string `json:"target"`
			Model        string `json:"model"`
			ModelIDSnake string `json:"model_id"`
			ModelID      string `json:"modelId"`
			Cwd          string `json:"cwd"`
		} `json:"actions"`
	}](raw)
	if err != nil {
		return nil, err
	}
	if len(args.Actions) == 0 {
		return nil, errInvalidArgs("actions must hold at least one button")
	}
	inputs := make([]protocol.ReplyActionInput, len(args.Actions))
	for i, a := range args.Actions {
		target := protocol.ReplyActionTarget(strings.TrimSpace(a.Target))
		switch {
		case strings.TrimSpace(a.Label) == "":
			return nil, errInvalidArgs("actions[%d].label is required", i)
		case strings.TrimSpace(a.Prompt) == "":
			return nil, errInvalidArgs("actions[%d].prompt is required", i)
		case !target.Valid():
			return nil, errInvalidArgs("actions[%d].target must be 'thread' or 'subagent'", i)
		}
		inputs[i] = protocol.ReplyActionInput{
			Label:   a.Label,
			Prompt:  a.Prompt,
			Target:  target,
			ModelID: firstNonEmptyStr(a.Model, a.ModelIDSnake, a.ModelID),
			Cwd:     a.Cwd,
		}
	}

	threadID, err := s.requireThreadID()
	if err != nil {
		return nil, err
	}
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	res, err := s.client.ReplyActionCreate(ctx, protocol.ReplyActionCreateParams{ThreadID: threadID, Actions: inputs})
	if err != nil {
		return nil, err
	}
	out := replyActionsResult{Actions: make([]placedReplyAction, len(res.Actions)), PlacementHint: replyActionPlacementHint}
	for i, a := range res.Actions {
		out.Actions[i] = placedReplyAction{ReplyAction: a, Markdown: protocol.FormatReplyActionMarkdown(a)}
	}
	return out, nil
}

const replyActionPlacementHint = "Put each [label](action:<id>) inline in your reply on the bullet or sentence it belongs to. Any button you do not place inline still renders below the reply."

// replyActionsResult is the reply_actions response: the created actions, each
// with the Markdown link that places its button inline in the reply.
type replyActionsResult struct {
	Actions       []placedReplyAction `json:"actions"`
	PlacementHint string              `json:"placementHint"`
}

type placedReplyAction struct {
	protocol.ReplyAction
	Markdown string `json:"markdown,omitempty"`
}
