package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/skills"
	"glitched-nova/internal/protocol"
)

func runSkillGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Nova Test",
		"GIT_AUTHOR_EMAIL=test@nova.local",
		"GIT_COMMITTER_NAME=Nova Test",
		"GIT_COMMITTER_EMAIL=test@nova.local",
		"GIT_TERMINAL_PROMPT=0",
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return strings.TrimSpace(out.String())
}

func TestServer_SkillsRegistryRPCsAndAutoUpdater(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	tmp := t.TempDir()
	reposRoot := filepath.Join(tmp, "repos")
	bareDir := filepath.Join(reposRoot, "acme", "demo-skills.git")
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	runSkillGitTest(t, bareDir, "init", "--bare")

	workDir := filepath.Join(tmp, "work")
	runSkillGitTest(t, "", "clone", bareDir, workDir)
	runSkillGitTest(t, workDir, "checkout", "-b", "main")
	skillSrcDir := filepath.Join(workDir, "skills", "demo-skill")
	if err := os.MkdirAll(skillSrcDir, 0o755); err != nil {
		t.Fatalf("mkdir skill src: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillSrcDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: v1\n---\n\nBody v1\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md v1: %v", err)
	}
	runSkillGitTest(t, workDir, "add", ".")
	runSkillGitTest(t, workDir, "commit", "-m", "v1")
	runSkillGitTest(t, workDir, "push", "-u", "origin", "main")
	runSkillGitTest(t, bareDir, "symbolic-ref", "HEAD", "refs/heads/main")

	searchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"skills": []map[string]any{
				{
					"id":          "acme/demo-skills/demo-skill",
					"source":      "acme/demo-skills",
					"skill_id":    "demo-skill",
					"name":        "demo-skill",
					"description": "Demo skill from search",
					"installs":    42,
				},
			},
		})
	}))
	defer searchSrv.Close()

	fakeHome := filepath.Join(tmp, "home")
	dataDir := filepath.Join(tmp, "data")
	reg := &skills.Registry{
		BaseURL:      searchSrv.URL,
		HTTPClient:   searchSrv.Client(),
		GitCloneBase: reposRoot,
		HomeDir:      fakeHome,
		DataDir:      dataDir,
	}

	srv, err := server.New(server.Config{
		DataDir:                     dataDir,
		ListenAddr:                  "127.0.0.1:0",
		SkipLock:                    true,
		SkipWriteFiles:              true,
		SkillRegistry:               reg,
		SkillAutoUpdateInitialDelay: 40 * time.Millisecond,
		SkillAutoUpdateInterval:     40 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Subscribe to skills CDC hints.
	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		Tables: []string{protocol.TableSkills},
	})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer evStream.Cancel()

	// 1. Search before install -> Installed == false.
	searchRes, err := cli.SkillSearch(ctx, protocol.SkillSearchParams{Query: "demo", Limit: 10})
	if err != nil {
		t.Fatalf("SkillSearch: %v", err)
	}
	if len(searchRes.Skills) != 1 || searchRes.Skills[0].Installed {
		t.Fatalf("expected 1 uninstalled skill, got %+v", searchRes.Skills)
	}

	// 2. Install into drive scope -> emits TableSkills hint.
	instRes, err := cli.SkillInstall(ctx, protocol.SkillInstallParams{
		Source:  "acme/demo-skills",
		SkillID: "demo-skill",
		Scope:   "drive",
	})
	if err != nil {
		t.Fatalf("SkillInstall: %v", err)
	}
	if instRes.Skill.Name != "demo-skill" || instRes.LockEntry.Source != "acme/demo-skills" {
		t.Fatalf("unexpected SkillInstallResult: %+v", instRes)
	}

	// Verify TableSkills CDC hint arrives.
	hintCtx, hintCancel := context.WithTimeout(ctx, 3*time.Second)
	defer hintCancel()
	var rt protocol.RealtimeEvent
	ok, err := evStream.NextContext(hintCtx, &rt)
	if err != nil || !ok || rt.Hint == nil || rt.Hint.Table != protocol.TableSkills {
		t.Fatalf("expected TableSkills hint, got ok=%v err=%v rt=%+v", ok, err, rt)
	}

	// 3. Search after install -> Installed == true, InstalledScope == "drive".
	searchRes2, err := cli.SkillSearch(ctx, protocol.SkillSearchParams{Query: "demo"})
	if err != nil {
		t.Fatalf("SkillSearch after install: %v", err)
	}
	if len(searchRes2.Skills) != 1 || !searchRes2.Skills[0].Installed || searchRes2.Skills[0].InstalledScope != "drive" {
		t.Fatalf("expected Installed=true scope=drive, got %+v", searchRes2.Skills)
	}

	// 4. Push v2 upstream commit -> SkillCheckUpdates reports UpdateAvailable=true.
	if err := os.WriteFile(filepath.Join(skillSrcDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: v2\n---\n\nBody v2\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md v2: %v", err)
	}
	runSkillGitTest(t, workDir, "add", ".")
	runSkillGitTest(t, workDir, "commit", "-m", "v2")
	runSkillGitTest(t, workDir, "push", "origin", "main")

	chk, err := cli.SkillCheckUpdates(ctx, protocol.SkillCheckUpdatesParams{Scope: "drive"})
	if err != nil {
		t.Fatalf("SkillCheckUpdates: %v", err)
	}
	if len(chk.Updates) != 1 || !chk.Updates[0].UpdateAvailable || chk.Updates[0].Scope != "drive" {
		t.Fatalf("expected 1 update available in drive scope, got %+v", chk.Updates)
	}

	// 5. SkillUpdate updates the skill.
	upd, err := cli.SkillUpdate(ctx, protocol.SkillUpdateParams{Scope: "drive"})
	if err != nil {
		t.Fatalf("SkillUpdate: %v", err)
	}
	if len(upd.Updated) != 1 || upd.Updated[0] != "demo-skill" {
		t.Fatalf("expected demo-skill updated, got %+v", upd)
	}

	// 6. Push v3 and enable AutoUpdateSkills -> background goroutine auto-updates it!
	if err := os.WriteFile(filepath.Join(skillSrcDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: v3\n---\n\nBody v3\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md v3: %v", err)
	}
	runSkillGitTest(t, workDir, "add", ".")
	runSkillGitTest(t, workDir, "commit", "-m", "v3")
	runSkillGitTest(t, workDir, "push", "origin", "main")

	patch, _ := json.Marshal(map[string]any{"autoUpdateSkills": true})
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: patch}); err != nil {
		t.Fatalf("SettingsUpdate autoUpdateSkills: %v", err)
	}

	installedMD := filepath.Join(dataDir, "drive", "skills", "demo-skill", "SKILL.md")
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		raw, rerr := os.ReadFile(installedMD)
		if rerr == nil && strings.Contains(string(raw), "Body v3") {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	raw, _ := os.ReadFile(installedMD)
	t.Fatalf("expected background auto-updater to install v3, got %q", string(raw))
}
