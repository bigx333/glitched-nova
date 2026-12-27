package skills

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

	"glitched-nova/internal/protocol"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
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

func setupTestSkillRepo(t *testing.T) (reposRoot, workDir, firstCommit string) {
	t.Helper()
	tmp := t.TempDir()
	reposRoot = filepath.Join(tmp, "repos")
	bareDir := filepath.Join(reposRoot, "acme", "agent-skills.git")
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	runGitTest(t, bareDir, "init", "--bare")

	workDir = filepath.Join(tmp, "work")
	runGitTest(t, "", "clone", bareDir, workDir)
	runGitTest(t, workDir, "checkout", "-b", "main")

	skillDir := filepath.Join(workDir, "skills", "test-skill")
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	skillMD := "---\nname: test-skill\ndescription: Initial version\nalwaysApply: false\n---\n\n# Test Skill v1\n\nHello from v1.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "guide.md"), []byte("guide v1\n"), 0o644); err != nil {
		t.Fatalf("write ref: %v", err)
	}

	runGitTest(t, workDir, "add", ".")
	runGitTest(t, workDir, "commit", "-m", "feat: add test-skill v1")
	runGitTest(t, workDir, "push", "-u", "origin", "main")
	// Point bare repo HEAD to main so `git clone` and `git ls-remote HEAD` resolve main.
	runGitTest(t, bareDir, "symbolic-ref", "HEAD", "refs/heads/main")
	firstCommit = runGitTest(t, workDir, "rev-parse", "HEAD")
	return reposRoot, workDir, firstCommit
}

func TestRegistrySearchInstallCheckAndUpdateLifecycle(t *testing.T) {
	ctx := context.Background()
	reposRoot, workDir, firstCommit := setupTestSkillRepo(t)

	var lastQuery, lastLimit string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/search" {
			http.NotFound(w, r)
			return
		}
		lastQuery = r.URL.Query().Get("q")
		lastLimit = r.URL.Query().Get("limit")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"query": lastQuery,
			"skills": []map[string]any{
				{
					"id":          "acme/agent-skills/test-skill",
					"source":      "acme/agent-skills",
					"skill_id":    "test-skill",
					"name":        "Test Skill",
					"description": "Reusable agent workflow skill",
					"installs":    1337,
					"hash":        "abc123",
				},
			},
		})
	}))
	defer srv.Close()

	fakeHome := filepath.Join(t.TempDir(), "home")
	fakeData := filepath.Join(t.TempDir(), "data")
	projectRoot := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(projectRoot, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	reg := &Registry{
		BaseURL:      srv.URL,
		HTTPClient:   srv.Client(),
		GitCloneBase: reposRoot,
		HomeDir:      fakeHome,
		DataDir:      fakeData,
	}

	// 1. Search with empty query falls back to default term ("agent").
	items, err := reg.Search(ctx, "", 15)
	if err != nil {
		t.Fatalf("Search empty query: %v", err)
	}
	if lastQuery != "agent" || lastLimit != "15" {
		t.Fatalf("expected q=agent&limit=15, got q=%q limit=%q", lastQuery, lastLimit)
	}
	if len(items) != 1 || items[0].SkillID != "test-skill" || items[0].Source != "acme/agent-skills" || items[0].Installs != 1337 {
		t.Fatalf("unexpected search results: %+v", items)
	}
	if items[0].URL != srv.URL+"/acme/agent-skills/test-skill" {
		t.Fatalf("expected derived URL, got %q", items[0].URL)
	}

	// 2. Install into project scope and verify version 2 skills-lock.json + copied files.
	res, err := reg.Install(ctx, InstallOptions{
		Source:      "acme/agent-skills@test-skill",
		Scope:       "project",
		ProjectID:   "proj_1",
		ProjectRoot: projectRoot,
	})
	if err != nil {
		t.Fatalf("Install project scope: %v", err)
	}
	expectedDir := filepath.Join(projectRoot, ".agents", "skills", "test-skill")
	if res.Path != expectedDir {
		t.Fatalf("expected install path %q, got %q", expectedDir, res.Path)
	}
	if res.LockEntry.Source != "acme/agent-skills" ||
		res.LockEntry.Commit != firstCommit ||
		res.LockEntry.SourceType != "github" ||
		res.LockEntry.SkillPath != "skills/test-skill/SKILL.md" ||
		len(res.LockEntry.ComputedHash) != 64 {
		t.Fatalf("unexpected lock entry: %+v", res.LockEntry)
	}
	if res.Skill.Name != "test-skill" || !strings.Contains(res.Skill.Content, "Hello from v1.") {
		t.Fatalf("unexpected parsed skill: %+v", res.Skill)
	}
	if _, err := os.Stat(filepath.Join(expectedDir, "references", "guide.md")); err != nil {
		t.Fatalf("expected reference file copied: %v", err)
	}

	lockPath := filepath.Join(projectRoot, "skills-lock.json")
	lf, err := ReadLockFile(lockPath)
	if err != nil {
		t.Fatalf("ReadLockFile: %v", err)
	}
	if lf.Version != 2 {
		t.Fatalf("expected lockfile version 2, got %d", lf.Version)
	}
	if lf.Skills["test-skill"] != res.LockEntry {
		t.Fatalf("lockfile entry mismatch: got %+v want %+v", lf.Skills["test-skill"], res.LockEntry)
	}

	// 3. CheckUpdates right after install -> no update available.
	updates, err := reg.CheckUpdates(ctx, lockPath)
	if err != nil {
		t.Fatalf("CheckUpdates v1: %v", err)
	}
	if len(updates) != 1 || updates[0].UpdateAvailable || updates[0].InstalledCommit != firstCommit || updates[0].LatestCommit != firstCommit {
		t.Fatalf("expected up-to-date after install, got %+v", updates)
	}

	// 4. Push an upstream commit changing SKILL.md.
	skillMDv2 := "---\nname: test-skill\ndescription: Updated v2\n---\n\n# Test Skill v2\n\nHello from v2!\n"
	if err := os.WriteFile(filepath.Join(workDir, "skills", "test-skill", "SKILL.md"), []byte(skillMDv2), 0o644); err != nil {
		t.Fatalf("write SKILL.md v2: %v", err)
	}
	runGitTest(t, workDir, "add", ".")
	runGitTest(t, workDir, "commit", "-m", "feat: update test-skill to v2")
	runGitTest(t, workDir, "push", "origin", "main")
	secondCommit := runGitTest(t, workDir, "rev-parse", "HEAD")

	// 5. CheckUpdates now detects the upstream commit.
	updates, err = reg.CheckUpdates(ctx, lockPath)
	if err != nil {
		t.Fatalf("CheckUpdates v2: %v", err)
	}
	if len(updates) != 1 || !updates[0].UpdateAvailable || updates[0].InstalledCommit != firstCommit || updates[0].LatestCommit != secondCommit {
		t.Fatalf("expected update available (%s -> %s), got %+v", firstCommit, secondCommit, updates)
	}

	// 6. Update re-installs and refreshes skills-lock.json.
	updRes, err := reg.Update(ctx, lockPath, filepath.Join(projectRoot, ".agents", "skills"), nil)
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if len(updRes.Updated) != 1 || updRes.Updated[0] != "test-skill" || len(updRes.Errors) != 0 {
		t.Fatalf("unexpected Update result: %+v", updRes)
	}

	rawAfter, err := os.ReadFile(filepath.Join(expectedDir, "SKILL.md"))
	if err != nil || !strings.Contains(string(rawAfter), "Hello from v2!") {
		t.Fatalf("expected updated SKILL.md content, got %q err=%v", string(rawAfter), err)
	}
	lfAfter, err := ReadLockFile(lockPath)
	if err != nil {
		t.Fatalf("ReadLockFile after update: %v", err)
	}
	if lfAfter.Skills["test-skill"].Commit != secondCommit {
		t.Fatalf("expected commit %s in lockfile, got %s", secondCommit, lfAfter.Skills["test-skill"].Commit)
	}
	if lfAfter.Skills["test-skill"].ComputedHash == res.LockEntry.ComputedHash {
		t.Fatalf("expected computedHash to change after content update")
	}

	// 7. Subsequent Update reports UpToDate.
	updRes2, err := reg.Update(ctx, lockPath, filepath.Join(projectRoot, ".agents", "skills"), nil)
	if err != nil {
		t.Fatalf("second Update: %v", err)
	}
	if len(updRes2.Updated) != 0 || len(updRes2.UpToDate) != 1 || updRes2.UpToDate[0] != "test-skill" {
		t.Fatalf("expected upToDate=[test-skill], got %+v", updRes2)
	}

	// 8. Verify global and drive scopes install into their expected locations.
	globalRes, err := reg.Install(ctx, InstallOptions{
		Source:  "acme/agent-skills",
		SkillID: "test-skill",
		Scope:   "global",
	})
	if err != nil {
		t.Fatalf("Install global: %v", err)
	}
	if globalRes.Path != filepath.Join(fakeHome, ".agents", "skills", "test-skill") {
		t.Fatalf("unexpected global path: %q", globalRes.Path)
	}

	driveRes, err := reg.Install(ctx, InstallOptions{
		Source:  "acme/agent-skills",
		SkillID: "test-skill",
		Scope:   "drive",
	})
	if err != nil {
		t.Fatalf("Install drive: %v", err)
	}
	if driveRes.Path != filepath.Join(fakeData, "drive", "skills", "test-skill") {
		t.Fatalf("unexpected drive path: %q", driveRes.Path)
	}
}

func TestParseSourceRejectsTraversalAndInjection(t *testing.T) {
	badCases := []struct {
		source  string
		skillID string
	}{
		{"", ""},
		{"only-one-segment", ""},
		{"../evil/repo", ""},
		{"owner/../repo", ""},
		{"-flag/repo", ""},
		{"owner/-repo", ""},
		{"owner/repo", "../escape"},
		{"owner/repo@../../etc/passwd", ""},
		{"owner/repo", "nested/skill"},
		{"owner/repo", ".."},
		{"owner/repo/extra", ""},
	}
	for _, tc := range badCases {
		if _, _, _, err := ParseSource(tc.source, tc.skillID); err == nil {
			t.Errorf("expected error for source=%q skillID=%q, got nil", tc.source, tc.skillID)
		}
	}

	owner, repo, skillID, err := ParseSource("https://github.com/google-gemini/demolab@gemini-frontend-design", "")
	if err != nil {
		t.Fatalf("valid github URL source failed: %v", err)
	}
	if owner != "google-gemini" || repo != "demolab" || skillID != "gemini-frontend-design" {
		t.Fatalf("unexpected parsed result: %q %q %q", owner, repo, skillID)
	}
}

func TestInstallRejectsSymlinkEscape(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	outsideFile := filepath.Join(tmp, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	reposRoot := filepath.Join(tmp, "repos")
	bareDir := filepath.Join(reposRoot, "evil", "escape.git")
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	runGitTest(t, bareDir, "init", "--bare")

	workDir := filepath.Join(tmp, "work")
	runGitTest(t, "", "clone", bareDir, workDir)
	runGitTest(t, workDir, "checkout", "-b", "main")

	skillDir := filepath.Join(workDir, "skills", "bad-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skillDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: bad-skill\n---\nbody\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(skillDir, "leak.txt")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	runGitTest(t, workDir, "add", ".")
	runGitTest(t, workDir, "commit", "-m", "add escaping symlink")
	runGitTest(t, workDir, "push", "-u", "origin", "main")
	runGitTest(t, bareDir, "symbolic-ref", "HEAD", "refs/heads/main")

	reg := &Registry{
		GitCloneBase: reposRoot,
		HomeDir:      filepath.Join(tmp, "home"),
		DataDir:      filepath.Join(tmp, "data"),
	}
	_, err := reg.Install(ctx, InstallOptions{
		Source:  "evil/escape",
		SkillID: "bad-skill",
		Scope:   "global",
	})
	if err == nil {
		t.Fatalf("expected symlink escape install to fail, got nil")
	}

	// Confirm SkillLockFile version 2 JSON schema compatibility with repo root skills-lock.json.
	sample := protocol.SkillLockFile{
		Version: 2,
		Skills: map[string]protocol.SkillLockEntry{
			"gemini-frontend-design": {
				Source:       "google-gemini/demolab",
				Commit:       "6a5e364114af46a31afd64f833a41e3d83271da6",
				SourceType:   "github",
				SkillPath:    "skills/gemini-frontend-design/SKILL.md",
				ComputedHash: "9a0cfd9094b4e4c762c4a218b0da34178453004bbf350baef81f3f31800dfd36",
			},
		},
	}
	lp := filepath.Join(tmp, "skills-lock.json")
	if err := WriteLockFile(lp, sample); err != nil {
		t.Fatalf("WriteLockFile: %v", err)
	}
	got, err := ReadLockFile(lp)
	if err != nil || got.Version != 2 || got.Skills["gemini-frontend-design"] != sample.Skills["gemini-frontend-design"] {
		t.Fatalf("lockfile roundtrip failed: got=%+v err=%v", got, err)
	}
}

func TestRegistryInstallFromGlitchedNovaRepoPath(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	reposRoot := filepath.Join(tmp, "repos")
	bareDir := filepath.Join(reposRoot, "acme", "nova-skills.git")
	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatalf("mkdir bare: %v", err)
	}
	runGitTest(t, bareDir, "init", "--bare")

	workDir := filepath.Join(tmp, "work")
	runGitTest(t, "", "clone", bareDir, workDir)
	runGitTest(t, workDir, "checkout", "-b", "main")

	skillDir := filepath.Join(workDir, ".glitched-nova", "skills", "custom-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: custom-skill\ndescription: Custom Nova skill\n---\n\nFollow rules.\n"), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	runGitTest(t, workDir, "add", ".")
	runGitTest(t, workDir, "commit", "-m", "feat: add custom-skill")
	runGitTest(t, workDir, "push", "-u", "origin", "main")
	runGitTest(t, bareDir, "symbolic-ref", "HEAD", "refs/heads/main")

	reg := &Registry{
		GitCloneBase: reposRoot,
		HomeDir:      filepath.Join(tmp, "home"),
		DataDir:      filepath.Join(tmp, "data"),
	}
	res, err := reg.Install(ctx, InstallOptions{
		Source:  "acme/nova-skills",
		SkillID: "custom-skill",
		Scope:   "global",
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if res.Skill.Name != "custom-skill" {
		t.Fatalf("installed skill name = %q, want custom-skill", res.Skill.Name)
	}
}

func TestSkillsKeepWhatTheUserDid(t *testing.T) {
	ctx := context.Background()
	reposRoot, workDir, _ := setupTestSkillRepo(t)
	root := t.TempDir()
	reg := NewRegistry(t.TempDir())
	reg.GitCloneBase = reposRoot
	target, lock := filepath.Join(root, "skills"), filepath.Join(root, "skills-lock.json")
	opts := InstallOptions{Source: "acme/agent-skills", SkillID: "test-skill", TargetRoot: target, LockPath: lock}
	file := filepath.Join(target, "test-skill", "SKILL.md")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// One the user wrote under the same name.
	write(file, "mine")
	if _, err := reg.Install(ctx, opts); err == nil {
		t.Error("installing replaced a skill of the user's")
	}
	if raw, _ := os.ReadFile(file); string(raw) != "mine" {
		t.Errorf("the user's skill has %q", raw)
	}
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install(ctx, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Install(ctx, opts); err != nil {
		t.Errorf("installing the same skill again: %v", err)
	}

	write(filepath.Join(workDir, "skills", "test-skill", "SKILL.md"), "---\nname: test-skill\ndescription: v2\n---\nv2\n")
	runGitTest(t, workDir, "commit", "-am", "v2")
	runGitTest(t, workDir, "push", "origin", "main")

	// Changed here: kept, and said.
	original, _ := os.ReadFile(file)
	write(file, string(original)+"my own line\n")
	res, err := reg.Update(ctx, lock, target, nil)
	if err != nil || len(res.Updated) != 0 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "changed here") {
		t.Errorf("updating a changed skill: %+v, %v", res, err)
	}
	if raw, _ := os.ReadFile(file); !strings.Contains(string(raw), "my own line") {
		t.Error("the user's change is gone")
	}
	// Deleted: stays so, unless it is asked for by name.
	if err := os.RemoveAll(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if res, err = reg.Update(ctx, lock, target, nil); err != nil || len(res.Updated) != 0 {
		t.Errorf("updating brought back a deleted skill: %+v, %v", res, err)
	}
	if res, err = reg.Update(ctx, lock, target, []string{"test-skill"}); err != nil || len(res.Updated) != 1 {
		t.Errorf("updating by name: %+v, %v", res, err)
	}
}

// An update finds the skill where it was in the repository, and puts it in
// the folder it has here (75).
func TestUpdateGoesByWhereTheSkillWas(t *testing.T) {
	ctx := context.Background()
	reposRoot, workDir, _ := setupTestSkillRepo(t)
	reg := NewRegistry(t.TempDir())
	reg.GitCloneBase = reposRoot
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	push := func(message string) {
		t.Helper()
		runGitTest(t, workDir, "add", "-A")
		runGitTest(t, workDir, "commit", "-m", message)
		runGitTest(t, workDir, "push", "origin", "main")
	}
	// The skill's folder is a link, and the repository is itself one skill
	// with a name that makes no folder.
	write(filepath.Join(workDir, "shared", "real-place", "SKILL.md"), "---\nname: linked\ndescription: v1\n---\n")
	if err := os.Symlink(filepath.Join("..", "shared", "real-place"), filepath.Join(workDir, "skills", "linked")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(workDir, "SKILL.md"), "---\nname: Whole Thing!\ndescription: v1\n---\n")
	push("two more")
	for _, skill := range []string{"linked", ""} {
		root := t.TempDir()
		target, lock := filepath.Join(root, "skills"), filepath.Join(root, "skills-lock.json")
		if _, err := reg.Install(ctx, InstallOptions{Source: "acme/agent-skills", SkillID: skill, TargetRoot: target, LockPath: lock}); err != nil {
			t.Fatalf("install %q: %v", skill, err)
		}
		before, _ := os.ReadDir(target)
		write(filepath.Join(workDir, "shared", "real-place", "SKILL.md"), "---\nname: linked\ndescription: v2 "+skill+"\n---\n")
		write(filepath.Join(workDir, "SKILL.md"), "---\nname: Whole Thing!\ndescription: v2 "+skill+"\n---\n")
		push("changed " + skill)
		res, err := reg.Update(ctx, lock, target, nil)
		after, _ := os.ReadDir(target)
		if err != nil || len(res.Updated) != 1 || len(res.Errors) != 0 || len(after) != 1 || after[0].Name() != before[0].Name() {
			t.Fatalf("update %q: %+v %v, folders %v then %v", skill, res, err, before, after)
		}
		if raw, _ := os.ReadFile(filepath.Join(target, after[0].Name(), "SKILL.md")); !strings.Contains(string(raw), "v2") {
			t.Fatalf("%q isn't updated: %s", skill, raw)
		}
	}
}
