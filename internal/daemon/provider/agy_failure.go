package provider

import (
	"encoding/json"
	"regexp"
	"strings"
)

// agy ends a turn that failed, such as for a login that expired or a used-up
// plan, like one that went well: with "end_turn", and its error as a last
// message. ACP has no field that says so. What tells it from a model that
// writes the same words is that agy reports tokens for each answer of a model,
// and none here. Its words are no help: they are the server's. agyFailure holds such a message until it is known which it is.
type agyFailure struct {
	held     *AgentEvent
	answered bool // A model has answered since the last tool call.
}

var agyFailureForm = regexp.MustCompile(`(?s)^\n⚠ \S.*\n$`)

func (f *agyFailure) holdLocked(ev AgentEvent) bool {
	if f.answered || !agyFailureForm.MatchString(ev.TextDelta.Delta) {
		return false
	}
	f.held = &ev
	return true
}

// takeLocked returns the error that has ended the turn, or "".
func (f *agyFailure) takeLocked() string {
	if f.held == nil {
		return ""
	}
	text := f.held.TextDelta.Delta
	f.held = nil
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "⚠"))
}

// releaseHeldText passes on a held message that was no error after all.
func (s *acpSession) releaseHeldText() {
	s.stateMu.Lock()
	ev := s.failure.held
	s.failure.held = nil
	s.stateMu.Unlock()
	if ev != nil {
		s.emit(*ev)
	}
}

func reportsAgyTurnUsage(update json.RawMessage) bool {
	var p struct {
		Meta struct {
			Antigravity struct {
				TurnUsage *struct{} `json:"turnUsage"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	return json.Unmarshal(update, &p) == nil && p.Meta.Antigravity.TurnUsage != nil
}

// explainAgyFailure says what the user can do about an error of agy.
func explainAgyFailure(detail, loginHint string) (code, message string) {
	switch {
	case strings.HasPrefix(detail, "UNAUTHENTICATED "), strings.Contains(detail, "(code 401)"),
		strings.Contains(detail, "oauth2: "):
		return "auth", "Antigravity's sign-in has expired or was refused. " + loginHint + "\n\n" + detail
	case strings.HasPrefix(detail, "RESOURCE_EXHAUSTED "), strings.Contains(detail, "(code 429)"),
		strings.Contains(detail, "exhausted your quota"):
		return "rate_limit", "Antigravity's usage limit is reached. Try again later, or choose another model.\n\n" + detail
	case strings.Contains(detail, "model not specified"):
		return "no_models", "Antigravity got no list of models from Google. Its sign-in may have expired, or its usage limit may be reached. " + loginHint + "\n\n" + detail
	}
	return "agent_error", "Antigravity stopped with an error.\n\n" + detail
}
