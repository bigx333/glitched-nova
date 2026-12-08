package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/pstack"
	"glitched-nova/internal/protocol"
)

type driverOverrideAdapter struct {
	*provider.MockAdapter
	driverID string
}

func (a *driverOverrideAdapter) DriverID() string { return a.driverID }

func installTestPstackPack(t *testing.T, mgr *pstack.Manager) {
	t.Helper()
	srcDir := t.TempDir()
	entryDir := filepath.Join(srcDir, "skills", "poteto-mode")
	leafDir := filepath.Join(srcDir, "skills", "principle-leaf")
	if err := os.MkdirAll(entryDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leafDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entryDir, "SKILL.md"), []byte("---\nname: poteto-mode\ndescription: Primary pstack skill\n---\n\nEntry instructions.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leafDir, "SKILL.md"), []byte("---\nname: principle-leaf\ndescription: Leaf principle\ndisable-model-invocation: true\n---\n\nLeaf instructions.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "session-start.md"), []byte("## Custom Pstack Preamble\nFollow poteto-mode."), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.InstallOrUpdate(context.Background(), true, false, "", srcDir); err != nil {
		t.Fatalf("InstallOrUpdate: %v", err)
	}
}

func TestEnginePstackPromptSkillsAndSessionInvalidation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	st := openTestStore(t)
	mgr := pstack.NewManager(st.DataDir(), pstack.WithNovaVersion("1.0.0"))
	installTestPstackPack(t, mgr)

	claudeAdapter := &driverOverrideAdapter{
		MockAdapter: provider.NewMockAdapter(),
		driverID:    provider.ClaudeDriverID,
	}
	codexAdapter := &driverOverrideAdapter{
		MockAdapter: provider.NewMockAdapter(),
		driverID:    provider.CodexDriverID,
	}

	engine, err := NewEngine(Config{
		Store:    st,
		Registry: provider.NewRegistry(claudeAdapter, codexAdapter),
		Pstack:   mgr,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer func() { _ = engine.Shutdown(ctx) }()

	projDir := t.TempDir()
	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "PstackProj", RootPath: projDir})
	if err != nil {
		t.Fatal(err)
	}
	rootThread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Root",
		ProviderID: provider.ClaudeDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatal(err)
	}
	subThread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: rootThread.ID,
		Kind:           protocol.ThreadKindSubagent,
		Title:          "Subagent",
		ProviderID:     provider.ClaudeDriverID,
		ModelID:        "mock-fast",
	})
	if err != nil {
		t.Fatal(err)
	}
	captainThread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Kind:       protocol.ThreadKindCaptain,
		Title:      "Captain",
		ProviderID: provider.ClaudeDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Pstack disabled by default: no pstack prompt section, no pstack overlay skills.
	disabledPreview, err := engine.BuildContextPreview(ctx, rootThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview(disabled): %v", err)
	}
	if !strings.Contains(disabledPreview.SystemPrompt, "provider_capabilities") || !strings.Contains(disabledPreview.SystemPrompt, "pstack_status") {
		t.Fatalf("expected Nova base prompt to mention provider_capabilities and pstack_status, got:\n%s", disabledPreview.SystemPrompt)
	}
	if strings.Contains(disabledPreview.SystemPrompt, "Custom Pstack Preamble") {
		t.Fatalf("unexpected pstack preamble when pstack disabled")
	}
	if slices.Contains(disabledPreview.Skills, "poteto-mode") {
		t.Fatalf("unexpected pstack skill in preview when disabled: %v", disabledPreview.Skills)
	}
	if sk := engine.prepareRunSkills(ctx, rootThread, projDir); len(sk.List) != 0 {
		t.Fatalf("expected no run skills when pstack disabled, got %+v", sk.List)
	}

	// Enable pstack.
	if _, err := st.UpdatePreferences(ctx, json.RawMessage(`{"pstackEnabled":true}`)); err != nil {
		t.Fatalf("enable pstack: %v", err)
	}

	// prepareRunSkills stages both entry and leaf skills and preserves DisableModelInvocation.
	runSkills := engine.prepareRunSkills(ctx, rootThread, projDir)
	if len(runSkills.List) != 2 {
		t.Fatalf("expected 2 staged pstack skills, got %+v", runSkills.List)
	}
	byName := make(map[string]provider.SessionSkill, len(runSkills.List))
	for _, sk := range runSkills.List {
		byName[sk.Name] = sk
	}
	if byName["poteto-mode"].DisableModelInvocation {
		t.Fatalf("expected poteto-mode DisableModelInvocation=false")
	}
	if !byName["principle-leaf"].DisableModelInvocation {
		t.Fatalf("expected principle-leaf DisableModelInvocation=true")
	}

	// BuildContextPreview includes pstack section for root and Captain, but not subagent.
	rootPreview, err := engine.BuildContextPreview(ctx, rootThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview(root): %v", err)
	}
	if !strings.Contains(rootPreview.SystemPrompt, "Custom Pstack Preamble") {
		t.Fatalf("expected pstack preamble in root preview, got:\n%s", rootPreview.SystemPrompt)
	}
	if !slices.Contains(rootPreview.Skills, "poteto-mode") {
		t.Fatalf("expected poteto-mode in root preview skills, got %v", rootPreview.Skills)
	}

	capPreview, err := engine.BuildContextPreview(ctx, captainThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview(captain): %v", err)
	}
	if !strings.Contains(capPreview.SystemPrompt, "Custom Pstack Preamble") {
		t.Fatalf("expected pstack preamble in Captain preview")
	}

	subPreview, err := engine.BuildContextPreview(ctx, subThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview(subagent): %v", err)
	}
	if strings.Contains(subPreview.SystemPrompt, "Custom Pstack Preamble") {
		t.Fatalf("expected subagent preview to omit pstack SessionStart section")
	}

	// Claude ensureSession reuses on identical effort/pstackHash, restarts on effort change,
	// and restarts on pstackHash change (models.md edit).
	s1, err := engine.ensureSession(ctx, rootThread, claudeAdapter, "mock-fast", projDir, protocol.EffortMedium, "", "")
	if err != nil {
		t.Fatalf("ensureSession 1: %v", err)
	}
	s2, err := engine.ensureSession(ctx, rootThread, claudeAdapter, "mock-fast", projDir, protocol.EffortMedium, "", "")
	if err != nil {
		t.Fatalf("ensureSession 2: %v", err)
	}
	if s1 != s2 {
		t.Fatalf("expected identical Claude session to be reused")
	}

	// Changing effort restarts Claude session.
	s3, err := engine.ensureSession(ctx, rootThread, claudeAdapter, "mock-fast", projDir, protocol.EffortHigh, "", "")
	if err != nil {
		t.Fatalf("ensureSession 3 (effort change): %v", err)
	}
	if s3 == s2 {
		t.Fatalf("expected Claude session restart when effort changes")
	}

	// Editing models.md changes pstackHash and restarts session.
	if err := mgr.SaveModelsSheet("# defaults: 3\nfeature, refactoring: claude/claude-opus-4-6 effort=high\n"); err != nil {
		t.Fatalf("SaveModelsSheet: %v", err)
	}
	s4, err := engine.ensureSession(ctx, rootThread, claudeAdapter, "mock-fast", projDir, protocol.EffortHigh, "", "")
	if err != nil {
		t.Fatalf("ensureSession 4 (models.md change): %v", err)
	}
	if s4 == s3 {
		t.Fatalf("expected session restart when pstack models.md changes")
	}

	// Non-Claude adapter (Codex) reuses session across effort changes.
	codexThread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Codex",
		ProviderID: provider.CodexDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatal(err)
	}
	cs1, err := engine.ensureSession(ctx, codexThread, codexAdapter, "mock-fast", projDir, protocol.EffortMedium, "", "")
	if err != nil {
		t.Fatalf("codex ensureSession 1: %v", err)
	}
	cs2, err := engine.ensureSession(ctx, codexThread, codexAdapter, "mock-fast", projDir, protocol.EffortHigh, "", "")
	if err != nil {
		t.Fatalf("codex ensureSession 2: %v", err)
	}
	if cs1 != cs2 {
		t.Fatalf("expected non-Claude session to be reused when only effort changes")
	}

	// Forked user thread and side thread keep pstack SessionStart preamble.
	for _, kind := range []protocol.ThreadKind{protocol.ThreadKindThread, protocol.ThreadKindSideThread} {
		child, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
			ProjectID:      proj.ID,
			ParentThreadID: rootThread.ID,
			Kind:           kind,
			Title:          "NonSubagent-" + string(kind),
			ProviderID:     provider.ClaudeDriverID,
			ModelID:        "mock-fast",
		})
		if err != nil {
			t.Fatal(err)
		}
		preview, err := engine.BuildContextPreview(ctx, child.ID)
		if err != nil {
			t.Fatalf("BuildContextPreview(%s): %v", kind, err)
		}
		if !strings.Contains(preview.SystemPrompt, "Custom Pstack Preamble") {
			t.Fatalf("expected %s thread with ParentThreadID to keep pstack preamble, got:\n%s", kind, preview.SystemPrompt)
		}
	}
}
