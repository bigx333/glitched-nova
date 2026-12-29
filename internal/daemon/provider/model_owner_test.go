package provider

import (
	"testing"

	"glitched-nova/internal/protocol"
)

func TestCheckModel(t *testing.T) {
	r := NewRegistry()
	for _, id := range []string{ClaudeDriverID, CodexDriverID, AntigravityDriverID} {
		m := NewMockAdapter()
		m.SetDriverID(id)
		m.SetModels(nil) // As while its CLI has no login.
		if id == ClaudeDriverID {
			m.SetModels([]protocol.ModelInfo{{ID: "gpt-behind-a-gateway"}})
		}
		r.Register(m)
	}
	for _, c := range []struct {
		provider, model string
		ok              bool
	}{
		{CodexDriverID, "claude-opus-5-6", false},
		{CodexDriverID, "opus", false},
		{CodexDriverID, "gemini-3-pro", false},
		{ClaudeDriverID, "gpt-6.2-sol", false},
		{CodexDriverID, "gpt-6.2-sol", true},
		{ClaudeDriverID, "claude-opus-5-6", true},
		{ClaudeDriverID, "gpt-behind-a-gateway", true},
		{CodexDriverID, "my-own-model", true},
		{CodexDriverID, "default", true},
		{CodexDriverID, "", true},
		{AntigravityDriverID, "claude-opus-5-6", true},
	} {
		if err := r.CheckModel(t.Context(), c.provider, c.model); (err == nil) != c.ok {
			t.Errorf("%s with %q: %v", c.provider, c.model, err)
		}
	}
}

// Codex repeats the model it was asked for. Listed, it would become the
// default of threads without a model.
func TestCodexDoesNotLearnAnotherProvidersModel(t *testing.T) {
	a := NewCodexAdapter(CodexConfig{})
	a.observeSessionModel("claude-opus-5-6")
	a.observeSessionModel("gpt-6.2-sol")
	if models, def := a.CachedModels(); len(models) != 1 || def != "gpt-6.2-sol" {
		t.Fatalf("default %q, models %+v", def, models)
	}
}
