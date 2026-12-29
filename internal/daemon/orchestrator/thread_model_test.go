package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// twoProviderEngine has Claude and Codex, and a user whose default is Claude's
// claude-fable-5-2.
func twoProviderEngine(t *testing.T) (*Engine, *store.Store) {
	t.Helper()
	reg := provider.NewRegistry()
	for id, model := range map[string]string{provider.ClaudeDriverID: "claude-opus-5-6", provider.CodexDriverID: "gpt-6.2-sol"} {
		m := provider.NewMockAdapter()
		m.SetDriverID(id)
		m.SetModels([]protocol.ModelInfo{{ID: model, ProviderID: id}})
		reg.Register(m)
	}
	st := openTestStore(t)
	e, err := NewEngine(Config{Store: st, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	if _, err := st.UpdatePreferences(t.Context(), json.RawMessage(`{"defaultProviderId":"claude","defaultModelId":"claude-fable-5-2"}`)); err != nil {
		t.Fatal(err)
	}
	return e, st
}

func TestTurnWithoutAModelUsesTheProvidersOwn(t *testing.T) {
	e, st := twoProviderEngine(t)
	for _, c := range []struct {
		name           string
		thread         protocol.ThreadCreateParams
		send           string // the provider given with the message
		provider, want string
	}{
		{"the provider's default", protocol.ThreadCreateParams{ProviderID: "codex"}, "", "codex", "gpt-6.2-sol"},
		{"the user's default", protocol.ThreadCreateParams{ProviderID: "claude"}, "", "claude", "claude-fable-5-2"},
		{"no provider either", protocol.ThreadCreateParams{}, "", "claude", "claude-fable-5-2"},
		{"the thread's own", protocol.ThreadCreateParams{ProviderID: "claude", ModelID: "claude-opus-5-6"}, "", "claude", "claude-opus-5-6"},
		{"another provider's, from before that was refused", protocol.ThreadCreateParams{ProviderID: "codex", ModelID: "claude-opus-5-6"}, "", "codex", "gpt-6.2-sol"},
		{"moved to another provider", protocol.ThreadCreateParams{ProviderID: "claude", ModelID: "claude-opus-5-6"}, "codex", "codex", "gpt-6.2-sol"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.send == "" {
				th, err := st.CreateThread(t.Context(), c.thread)
				if err != nil {
					t.Fatal(err)
				}
				if p, m, _, _, _, _ := e.resolveThreadExecutionConfigLocked(t.Context(), th); p != c.provider || m != c.want {
					t.Errorf("a turn Nova starts runs on %s with %q", p, m)
				}
			}
			th, err := st.CreateThread(t.Context(), c.thread)
			if err != nil {
				t.Fatal(err)
			}
			res, err := e.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: th.ID, Text: "hi", ProviderID: c.send})
			if err != nil {
				t.Fatal(err)
			}
			if res.Run.ProviderID != c.provider || res.Run.ModelID != c.want {
				t.Errorf("runs on %s with %q, want %s with %q", res.Run.ProviderID, res.Run.ModelID, c.provider, c.want)
			}
		})
	}
}

func TestChildTakesItsParentsModelOnlyOnTheSameProvider(t *testing.T) {
	e, st := twoProviderEngine(t)
	parent, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Parent", ProviderID: "claude", ModelID: "claude-opus-5-6"})
	if err != nil {
		t.Fatal(err)
	}
	draft := func(p protocol.SubagentDraftParams) (protocol.Thread, error) {
		p.ParentThreadID, p.Title = parent.ID, "Child"
		res, err := e.DraftSubagent(t.Context(), p)
		return res.Thread, err
	}
	crew := func(p protocol.SubagentDraftParams) (protocol.Thread, error) {
		return e.SpawnCrewThread(t.Context(), parent.ID, protocol.ThreadCreateParams{Title: "Crew", ProviderID: p.ProviderID, ModelID: p.ModelID})
	}
	for name, create := range map[string]func(protocol.SubagentDraftParams) (protocol.Thread, error){"draft": draft, "crew": crew} {
		if th, err := create(protocol.SubagentDraftParams{}); err != nil || th.ModelID != "claude-opus-5-6" {
			t.Errorf("%s on the same provider: model %q, %v", name, th.ModelID, err)
		}
		if th, err := create(protocol.SubagentDraftParams{ProviderID: "codex"}); err != nil || th.ProviderID != "codex" || th.ModelID != "" {
			t.Errorf("%s on Codex: %s with %q, %v", name, th.ProviderID, th.ModelID, err)
		}
		if _, err := create(protocol.SubagentDraftParams{ProviderID: "codex", ModelID: "claude-opus-5-6"}); !errors.Is(err, store.ErrInvalidInput) {
			t.Errorf("%s on Codex with a Claude model: %v", name, err)
		}
	}

	th, err := draft(protocol.SubagentDraftParams{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := draft(protocol.SubagentDraftParams{Ref: th.ID, ModelID: "gpt-6.2-sol"}); !errors.Is(err, store.ErrInvalidInput) {
		t.Errorf("a Claude draft took a GPT model: %v", err)
	}
	if th, err = draft(protocol.SubagentDraftParams{Ref: th.ID, ProviderID: "codex"}); err != nil || th.ProviderID != "codex" || th.ModelID != "" {
		t.Errorf("a draft moved to Codex: %s with %q, %v", th.ProviderID, th.ModelID, err)
	}
}

func TestAutomationWithAnotherProvidersModelFails(t *testing.T) {
	e, st := twoProviderEngine(t)
	auto, err := st.CreateAutomation(t.Context(), protocol.AutomationCreateParams{Name: "Nightly", Prompt: "go", CronExpr: "0 9 * * *", ProviderID: "codex", ModelID: "claude-opus-5-6"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := NewScheduler(st, e).TriggerNow(t.Context(), auto.ID)
	if !errors.Is(err, store.ErrInvalidInput) || run.Status != protocol.AutomationRunFailed || run.Error == "" || run.ThreadID != "" {
		t.Fatalf("run %+v, %v", run, err)
	}
	if auto, err = st.GetAutomation(t.Context(), auto.ID); err != nil || auto.LastRunStatus != string(protocol.AutomationRunFailed) {
		t.Fatalf("the automation shows %q, %v", auto.LastRunStatus, err)
	}
}
