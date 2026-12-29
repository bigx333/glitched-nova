//go:build eval

package evals

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func pickFirstAuthenticatedProvider(t *testing.T, env *evalEnv, order ...string) (protocol.ProviderInfo, string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	res, err := env.Client.ProviderList(ctx)
	if err != nil {
		t.Fatalf("provider.list failed: %v", err)
	}

	byID := make(map[string]protocol.ProviderInfo, len(res.Providers))
	for _, p := range res.Providers {
		if p.HostID != "" && p.HostID != "local" {
			continue
		}
		byID[p.ID] = p
	}

	for _, id := range order {
		p, ok := byID[id]
		if !ok || !p.Available || !p.Authenticated {
			continue
		}
		modelID := strings.TrimSpace(p.DefaultModel)
		if id == provider.AntigravityDriverID {
			if override := strings.TrimSpace(os.Getenv("NOVA_EVAL_ANTIGRAVITY_MODEL")); override != "" {
				modelID = override
			} else if modelID == "" {
				modelID = "gemini-4-neon"
			}
		}
		return p, modelID
	}

	t.Skipf("skipping local Captain eval: none of %v are installed and authenticated locally", order)
	return protocol.ProviderInfo{}, ""
}

func TestEval_LocalCaptainBootstrap(t *testing.T) {
	env := startEvalEnvIn(t, captaintest.InSandbox(t))
	prov, modelID := pickFirstAuthenticatedProvider(
		t,
		env,
		provider.AntigravityDriverID,
		provider.ClaudeDriverID,
		provider.CodexDriverID,
	)
	t.Logf("bootstrapping local Captain with provider=%s model=%q", prov.ID, modelID)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	repoDir := initEvalGitRepo(t)
	proj, err := env.Client.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Eval Captain Project",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("project.create: %v", err)
	}

	captain, err := env.Client.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:          "Eval Local Captain",
		ProjectID:      proj.ID,
		WorktreeMode:   "checkout",
		ProviderID:     prov.ID,
		ModelID:        modelID,
		PermissionMode: protocol.PermissionFullAccess,
		AutoStart:      true,
		Meta: protocol.CaptainMeta{
			Alias:       "eval-captain",
			Description: "Real-model eval Captain verifying bootstrap prompt and MCP orchestration",
		},
	})
	if err != nil {
		t.Fatalf("captain.create: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_, _ = env.Client.ThreadStop(stopCtx, protocol.ThreadStopParams{ThreadID: captain.ID, Teardown: true})
	})

	settled, msgs := waitForTurnSettle(t, env.Client, captain.ID, 3*time.Minute)
	assertNoSchemaErrorString(t, "captain.lastError", settled.LastError)
	assertNoProviderSchemaErrors(t, msgs)

	if settled.Status == protocol.ThreadStatusError {
		t.Fatalf("local Captain bootstrap ended in error status (lastError=%q)", settled.LastError)
	}
	if strings.TrimSpace(settled.LastError) != "" {
		t.Fatalf("local Captain bootstrap recorded lastError=%q", settled.LastError)
	}

	intro := assistantResponseText(msgs)
	if intro == "" {
		t.Fatalf("local Captain bootstrap produced empty assistant introduction (messages=%d)", len(msgs))
	}
	t.Logf("Captain introduction (%d chars): %s", len(intro), truncateEvalText(intro, 400))

	verifyCtx, verifyCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer verifyCancel()

	capList, err := env.Client.CaptainList(verifyCtx)
	if err != nil {
		t.Fatalf("captain.list: %v", err)
	}
	found := false
	for _, c := range capList.Captains {
		if c.ID == captain.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("captain.list did not return created Captain %s (got %d captains)", captain.ID, len(capList.Captains))
	}

	crewRes, err := env.Client.CaptainCrewList(verifyCtx, captain.ID)
	if err != nil {
		t.Fatalf("captain.crewList(%s): %v", captain.ID, err)
	}
	if crewRes == nil {
		t.Fatalf("captain.crewList(%s) returned nil result", captain.ID)
	}
}
