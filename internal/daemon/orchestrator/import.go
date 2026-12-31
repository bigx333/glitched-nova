package orchestrator

import (
	"fmt"
	"maps"
	"strings"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/toolinput"
	"glitched-nova/internal/protocol"
)

// An imported transcript has no Nova thread yet. Its credentials can come from
// any vault, including old values, or answers given to a previous session.
func (e *Engine) importRedactions() map[string]string {
	vals := make(map[string]string)
	maps.Copy(vals, e.redactValues(""))
	add := func(value string) {
		vals[fmt.Sprintf("hidden %d", len(vals)+1)] = value
	}
	if e.vault != nil {
		for _, value := range e.vault.HeldByAll().Values {
			add(value)
		}
	}
	e.secretAnswers.Range(func(_, answers any) bool {
		for _, value := range answers.(map[string]string) {
			add(value)
		}
		return true
	})
	return vals
}

// RedactImportError hides credentials in diagnostics such as file paths.
func (e *Engine) RedactImportError(message string) string {
	return secrets.Redact(message, e.importRedactions())
}

func redactCandidate(c *protocol.ImportCandidate, vals map[string]string) {
	// A credential may itself contain spaces or line breaks.
	line, _, _ := strings.Cut(strings.TrimSpace(secrets.Redact(c.Title, vals)), "\n")
	c.Title = truncateHead(strings.Join(strings.Fields(line), " "), 80)
	c.ProjectPath = secrets.Redact(c.ProjectPath, vals)
	c.SourcePath = secrets.Redact(c.SourcePath, vals)
}

// RedactImportCandidates hides credentials in the scan results sent to the app.
func (e *Engine) RedactImportCandidates(candidates []protocol.ImportCandidate) {
	vals := e.importRedactions()
	for i := range candidates {
		redactCandidate(&candidates[i], vals)
	}
}

// RedactImport prepares an entire session before even its title is persisted.
func (e *Engine) RedactImport(session *provider.ImportedSession) {
	vals := e.importRedactions()
	redactCandidate(&session.Candidate, vals)
	session.Thread.Title = session.Candidate.Title
	session.Thread.ModelID = secrets.Redact(session.Thread.ModelID, vals)
	if session.Thread.WorktreePath != session.Candidate.ProjectPath {
		// A display label isn't a working directory. Leave the project to
		// supply its root when the original directory can't be kept.
		session.Thread.WorktreePath = ""
	}
	for i := range session.Messages {
		m := &session.Messages[i]
		m.ModelID = secrets.Redact(m.ModelID, vals)
		m.Text = secrets.Redact(m.Text, vals)
		m.Reasoning = secrets.Redact(m.Reasoning, vals)
	}
	for i := range session.TurnItems {
		call := &session.TurnItems[i]
		ev := prepareAgentEvent(provider.AgentEvent{ToolCallUpdate: &call.ToolCallUpdateEvent}, vals)
		call.ToolCallUpdateEvent = *ev.ToolCallUpdate
		call.InputSummary = toolinput.ImportSummary(call.InputJSON, call.InputSummary)
		call.InputJSON = storedToolInput(call.ToolName, call.InputJSON)
	}
}
