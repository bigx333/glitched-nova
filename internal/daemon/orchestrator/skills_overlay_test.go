package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

func TestEngineStagesGlitchedNovaSkillsAndRebuildsSessionOnChange(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	st := openTestStore(t)
	dataDir := st.DataDir()
	projDir := t.TempDir()

	// Seed one skill in <dataDir>/skills and one in <project>/.glitched-nova/skills.
	globalDir := filepath.Join(dataDir, "skills", "global-helper")
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalDir, "SKILL.md"), []byte("---\nname: global-helper\ndescription: Global skill\n---\n\nDo global thing.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projSkillDir := filepath.Join(projDir, ".glitched-nova", "skills", "proj-helper")
	if err := os.MkdirAll(projSkillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projSkillDir, "SKILL.md"), []byte("---\nname: proj-helper\ndescription: Project v1\n---\n\nV1 body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"turn1"}},
		provider.MockTurnScript{TextChunks: []string{"turn2"}},
	)
	eng, err := NewEngine(Config{
		Store:    st,
		Registry: provider.NewRegistry(mock),
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ctx := context.Background()
	eng.StartEffectWorkers(ctx)

	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "SkillProj", RootPath: projDir})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Skills thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) == 1 && len(sessions[0].SentTurns()) == 1
	}, "first turn sent")

	req1 := mock.Sessions()[0].Request()
	if req1.Skills.Root == "" || len(req1.Skills.List) != 2 {
		t.Fatalf("expected 2 staged skills and non-empty overlay root, got %+v", req1.Skills)
	}
	if _, err := os.Stat(filepath.Join(req1.Skills.Root, ".claude-plugin", "plugin.json")); err != nil {
		t.Fatalf("missing staged plugin.json: %v", err)
	}
	if req1.Skills.List[0].Name != "global-helper" || req1.Skills.List[1].Name != "proj-helper" || req1.Skills.List[1].Description != "Project v1" {
		t.Fatalf("unexpected staged skills list: %+v", req1.Skills.List)
	}

	// Update the project skill on disk -> next turn must restart session with a new overlay hash.
	waitUntil(t, 5*time.Second, func() bool {
		cur, gerr := st.GetThread(ctx, th.ID)
		return gerr == nil && cur.ActiveRunID == ""
	}, "first run settled")
	if err := os.WriteFile(filepath.Join(projSkillDir, "SKILL.md"), []byte("---\nname: proj-helper\ndescription: Project v2\n---\n\nV2 body.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "second"}); err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		sessions := mock.Sessions()
		return len(sessions) == 2 && len(sessions[1].SentTurns()) == 1
	}, "second session started on skill change")

	req2 := mock.Sessions()[1].Request()
	if req2.Skills.Root == "" || req2.Skills.Root == req1.Skills.Root {
		t.Fatalf("expected new overlay root after skill update: req1=%q req2=%q", req1.Skills.Root, req2.Skills.Root)
	}
	if _, err := os.Stat(req1.Skills.Root); !os.IsNotExist(err) {
		t.Fatalf("old overlay %q should have been swept on session replacement, err=%v", req1.Skills.Root, err)
	}

	shutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := eng.Shutdown(shutCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if _, err := os.Stat(skills.OverlayRunsDir(dataDir)); !os.IsNotExist(err) {
		t.Fatalf("Shutdown should clear staged overlays under %s, err=%v", skills.OverlayRunsDir(dataDir), err)
	}
}
