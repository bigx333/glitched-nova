package mcp_test

import (
	"context"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// A Claude Captain's crew on Codex got the Captain's Claude model (CAP-18).
func TestCrewOnAnotherProviderGetsItsModel(t *testing.T) {
	reg := provider.NewRegistry()
	for id, model := range map[string]string{provider.ClaudeDriverID: "claude-opus-5-6", provider.CodexDriverID: "gpt-6.2-sol"} {
		m := provider.NewMockAdapter()
		m.SetDriverID(id)
		m.SetModels([]protocol.ModelInfo{{ID: model, ProviderID: id}})
		reg.Register(m)
	}
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	user := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := user.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "P", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	const wrong = `belongs to provider "claude", not "codex"`
	if _, err := user.CaptainCreate(t.Context(), protocol.CaptainCreateParams{Title: "C", ProjectID: proj.ID, WorktreeMode: "checkout", ProviderID: "codex", ModelID: "claude-opus-5-6"}); err == nil || !strings.Contains(err.Error(), wrong) {
		t.Errorf("a Codex Captain with a Claude model: %v", err)
	}
	captain, err := user.CaptainCreate(t.Context(), protocol.CaptainCreateParams{Title: "C", ProjectID: proj.ID, WorktreeMode: "checkout", ProviderID: "claude", ModelID: "claude-opus-5-6"})
	h := newServerHarness(t, mcp.Config{Client: user, ThreadID: captain.ID, ProjectID: proj.ID, ThreadKind: protocol.ThreadKindCaptain})

	type spawned struct {
		Thread struct{ ProviderID, ModelID string }
	}
	res, _ := h.callTool("crew_spawn", map[string]any{"title": "Codex", "provider_id": "codex", "prompt": "go"})
	if got := decodeToolJSON[spawned](t, res).Thread; got.ProviderID != "codex" || got.ModelID != "gpt-6.2-sol" {
		t.Errorf("crew on Codex got %+v", got)
	}
	res, _ = h.callTool("crew_spawn", map[string]any{"title": "Same"})
	if got := decodeToolJSON[spawned](t, res).Thread; got.ProviderID != "claude" || got.ModelID != "claude-opus-5-6" {
		t.Errorf("crew on the Captain's provider got %+v", got)
	}
	res, _ = h.callTool("crew_spawn", map[string]any{"title": "Wrong", "provider_id": "codex", "model_id": "claude-opus-5-6"})
	if !res.IsError || !strings.Contains(res.Content[0].Text, wrong) {
		t.Errorf("crew on Codex with a Claude model: %+v", res)
	}
}
