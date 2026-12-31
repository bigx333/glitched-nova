package provider

import (
	"encoding/json"
	"strings"
)

// PlanUpdatedEvent is the whole to-do list that the agent keeps with a tool of
// its own. It replaces the one before; no steps means that the list is empty.
type PlanUpdatedEvent struct {
	Steps []PlanStep `json:"steps"`
}

// PlanStep is one step of the agent's plan.
type PlanStep struct {
	Title  string `json:"title"`
	Status string `json:"status"` // As in protocol.TodoItem.
}

// planEvent returns the event for a plan as the agents send it, with the text
// of a step in one of two fields. It returns false if raw has no list.
func planEvent(raw json.RawMessage, rawLine []byte) (AgentEvent, bool) {
	var steps []struct {
		Content string `json:"content"` // Claude Code and ACP
		Step    string `json:"step"`    // Codex
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(raw, &steps); err != nil || steps == nil {
		return AgentEvent{}, false
	}
	plan := &PlanUpdatedEvent{Steps: make([]PlanStep, 0, len(steps))}
	for _, st := range steps {
		title := strings.TrimSpace(st.Content + st.Step)
		if title == "" {
			continue
		}
		status := "pending"
		switch strings.ToLower(strings.TrimSpace(st.Status)) {
		case "in_progress", "inprogress":
			status = "in_progress"
		case "completed", "done":
			status = "completed"
		case "canceled", "cancelled":
			status = "canceled"
		}
		plan.Steps = append(plan.Steps, PlanStep{Title: title, Status: status})
	}
	return AgentEvent{Kind: EventPlanUpdated, Raw: append(json.RawMessage(nil), rawLine...), PlanUpdated: plan}, true
}
