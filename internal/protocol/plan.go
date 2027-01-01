package protocol

import (
	"encoding/json"
	"strings"
)

// ToolExitPlan is the tool with which Claude Code hands in its plan and asks to
// leave plan mode.
const ToolExitPlan = "ExitPlanMode"

// CapabilityPlanAccess is advertised by a daemon that knows
// RuntimeRequestResolution.Access.
const CapabilityPlanAccess = "plan-access"

// EndsPlan reports whether allowing r ends plan mode.
func (r RuntimeRequest) EndsPlan() bool {
	return r.Kind == RequestKindPermission && strings.EqualFold(r.ToolName, ToolExitPlan)
}

// Plan returns the plan that r asks to carry out, as Markdown, or "". An older
// hub asks without it.
func (r RuntimeRequest) Plan() string {
	if !r.EndsPlan() || !r.RawInput {
		return ""
	}
	return r.Description
}

// PlanAccessProblem is why the agent can't carry out the plan of r with access, or
// "". An older hub doesn't say all of them.
func (r RuntimeRequest) PlanAccessProblem(access PermissionMode) string {
	switch access {
	case PermissionFullAccess:
		return r.FullAccessProblem
	case PermissionAutoEdit:
		return r.AutoEditProblem
	}
	return ""
}

// Allows reports whether decision, of an answer, is a yes.
func Allows(decision string) bool {
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "allow", "always":
		return true
	}
	return false
}

// PlanCall is what TurnItem.Meta keeps of the call that handed in a plan, so
// that it can be read after the answer too.
type PlanCall struct {
	Plan     string `json:"plan"`
	Decision string `json:"planDecision,omitempty"` // of the answer, "" before it
	Note     string `json:"planNote,omitempty"`     // what the user wants changed
	Problem  string `json:"planProblem,omitempty"`  // why the agent didn't begin an allowed one
}

// PlanCall returns the plan that t handed in, if any.
func (t TurnItem) PlanCall() (PlanCall, bool) {
	var c PlanCall
	if len(t.Meta) == 0 || !strings.EqualFold(t.ToolName, ToolExitPlan) || json.Unmarshal(t.Meta, &c) != nil {
		return PlanCall{}, false
	}
	return c, c.Plan != ""
}
