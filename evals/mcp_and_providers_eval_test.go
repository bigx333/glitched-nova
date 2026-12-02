//go:build eval

package evals

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestMain(m *testing.M) {
	os.Exit(runEvalTestMain(m))
}

func runProviderMCPSmokeTurn(t *testing.T, providerID, preferredModel string) {
	t.Helper()

	env := startEvalEnv(t)
	info := requireProvider(t, env.Client, providerID)

	modelID := strings.TrimSpace(preferredModel)
	if modelID == "" {
		modelID = strings.TrimSpace(info.DefaultModel)
	}
	t.Logf("running live eval against provider=%s version=%q model=%q binary=%q",
		info.ID, info.Version, modelID, info.BinaryPath)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repoDir := initEvalGitRepo(t)
	proj, err := env.Client.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Eval MCP " + providerID,
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("project.create: %v", err)
	}

	thread, err := env.Client.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		Title:          "Eval " + providerID + " MCP smoke",
		ProviderID:     providerID,
		ModelID:        modelID,
		WorktreeMode:   "checkout",
		PermissionMode: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatalf("thread.create (%s): %v", providerID, err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_, _ = env.Client.ThreadStop(stopCtx, protocol.ThreadStopParams{ThreadID: thread.ID, Teardown: true})
	})

	prompt := "Confirm you are ready in 1-2 short sentences and briefly state your workspace/MCP availability status. Do not modify any files."
	sendCtx, sendCancel := context.WithTimeout(context.Background(), 30*time.Second)
	sendRes, err := env.Client.MessageSend(sendCtx, protocol.MessageSendParams{
		ThreadID:       thread.ID,
		Text:           prompt,
		ProviderID:     providerID,
		ModelID:        modelID,
		PermissionMode: protocol.PermissionFullAccess,
	})
	sendCancel()
	if err != nil {
		t.Fatalf("message.send (%s): %v", providerID, err)
	}
	if sendRes == nil || sendRes.Run == nil {
		t.Fatalf("message.send (%s) returned no active run: %+v", providerID, sendRes)
	}

	settled, msgs := waitForTurnSettle(t, env.Client, thread.ID, 2*time.Minute)
	assertNoSchemaErrorString(t, "thread.lastError", settled.LastError)
	assertNoProviderSchemaErrors(t, msgs)

	if settled.Status == protocol.ThreadStatusError {
		t.Fatalf("provider %s turn ended in error status (lastError=%q)", providerID, settled.LastError)
	}
	if strings.TrimSpace(settled.LastError) != "" {
		t.Fatalf("provider %s thread recorded lastError=%q", providerID, settled.LastError)
	}

	reply := assistantResponseText(msgs)
	if reply == "" {
		t.Fatalf("provider %s produced empty assistant response (messages=%d)", providerID, len(msgs))
	}
	t.Logf("%s assistant response (%d chars): %s", providerID, len(reply), truncateEvalText(reply, 400))
}

func TestEval_AntigravityMCPSchemaAndTurn(t *testing.T) {
	modelID := strings.TrimSpace(os.Getenv("NOVA_EVAL_ANTIGRAVITY_MODEL"))
	if modelID == "" {
		modelID = "gemini-4-neon"
	}
	runProviderMCPSmokeTurn(t, provider.AntigravityDriverID, modelID)
}

func TestEval_ClaudeBasicTurnWithMCP(t *testing.T) {
	runProviderMCPSmokeTurn(t, provider.ClaudeDriverID, strings.TrimSpace(os.Getenv("NOVA_EVAL_CLAUDE_MODEL")))
}

func TestEval_CodexBasicTurnWithMCP(t *testing.T) {
	runProviderMCPSmokeTurn(t, provider.CodexDriverID, strings.TrimSpace(os.Getenv("NOVA_EVAL_CODEX_MODEL")))
}
