package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func driveTestEngine(t *testing.T, scripts ...provider.MockTurnScript) (*Engine, protocol.Thread, *provider.MockAdapter) {
	t.Helper()
	st := openTestStore(t)
	mock := provider.NewMockAdapter(scripts...)
	e, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(mock), EffectPollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	dir := t.TempDir()
	project, err := st.CreateProject(t.Context(), protocol.ProjectCreateParams{Name: "Drive", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	th, err := st.CreateThread(t.Context(), protocol.ThreadCreateParams{ProjectID: project.ID, WorktreePath: dir, ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	return e, th, mock
}

func mountTestFile(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func checkMountFile(t *testing.T, name, body string) {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil || string(data) != body {
		t.Fatalf("%s: got %q, %v, want %q", name, data, err, body)
	}
}

func checkDriveFile(t *testing.T, e *Engine, id, name, want string) {
	t.Helper()
	data, entry, err := e.store.ReadDriveContent(t.Context(), id, name, 0)
	if err != nil || string(data) != want || mountDigest(data) != entry.SHA256 {
		t.Fatalf("%s: got %q, %v, want %q", name, data, err, want)
	}
}

func mountTestThread(t *testing.T, e *Engine, th protocol.Thread) string {
	t.Helper()
	res, err := e.MountForThread(t.Context(), th)
	if err != nil || !res.Mounted || len(res.Warnings) > 0 {
		t.Fatalf("mount: %+v %v", res, err)
	}
	return res.Path
}

func flushTestThread(t *testing.T, e *Engine, th protocol.Thread) {
	t.Helper()
	res, err := e.SyncFromThread(t.Context(), th, "run-42")
	if err != nil || !res.Mounted || len(res.Warnings) > 0 {
		t.Fatalf("flush: %+v %v", res, err)
	}
}

func TestDriveMountRoundTrip(t *testing.T) {
	ctx := t.Context()
	e, th, _ := driveTestEngine(t)
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = th.WorktreePath
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
		return string(out)
	}
	git("init", "-q")
	vol, err := e.store.CreateDriveVolume(ctx, protocol.DriveVolumeCreateParams{Scope: protocol.DriveScopeProject, ScopeID: th.ProjectID, Name: "Docs"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.store.PutDriveEntry(ctx, vol.ID, "docs/file", []byte("v1"), "", "init", false); err != nil {
		t.Fatal(err)
	}
	root := mountTestThread(t, e, th)
	if root != filepath.Join(th.WorktreePath, ".nova", "drive", th.ID) {
		t.Fatal(root)
	}
	checkMountFile(t, filepath.Join(filepath.Dir(root), ".gitignore"), "*\n")
	file := filepath.Join(root, "project", "docs", "file")
	checkMountFile(t, file, "v1")
	stat, _ := os.Stat(file)
	mountTestThread(t, e, th)
	now, err := os.Stat(file)
	if err != nil || !os.SameFile(stat, now) || !stat.ModTime().Equal(now.ModTime()) {
		t.Fatal("unchanged file was replaced")
	}
	for _, scope := range []string{"thread", "captain"} {
		if _, err := os.Stat(filepath.Join(root, scope)); !os.IsNotExist(err) {
			t.Fatalf("unexpected %s directory", scope)
		}
	}
	flushTestThread(t, e, th)
	sub := e.hub.Subscribe(EventFilter{HintsOnly: true})
	defer sub.Close()
	mountTestFile(t, file, "v2")
	mountTestFile(t, filepath.Join(root, "user", "new.bin"), "\x00\xff")
	mountTestFile(t, filepath.Join(root, "thread", "draft"), "notes")
	mountTestFile(t, filepath.Join(root, "user", ".ignored.lock"), "skip")
	mountTestFile(t, filepath.Join(root, "user", ".gitignore"), "skip")
	flushTestThread(t, e, th)
	if status := git("status", "--porcelain", "--untracked-files=all"); status != "" {
		t.Fatalf("Drive appears in git status: %s", status)
	}
	checkDriveFile(t, e, vol.ID, "docs/file", "v2")
	for scope, rel := range map[protocol.DriveVolumeScope]string{"thread": "draft", "user": "new.bin"} {
		vols, err := e.store.ListDriveVolumes(ctx, protocol.DriveVolumeListParams{Scope: scope})
		if err != nil || len(vols) != 1 || vols[0].FileCount != 1 {
			t.Fatalf("unexpected volumes %+v %v", vols, err)
		}
		want := "notes"
		if scope == "user" {
			want = "\x00\xff"
		}
		checkDriveFile(t, e, vols[0].ID, rel, want)
	}
	raw, err := os.ReadFile(filepath.Join(root, driveStateFile))
	var state map[string]driveBase
	if err != nil || json.Unmarshal(raw, &state) != nil || state["project/docs/file"] != (driveBase{vol.ID, mountDigest([]byte("v2")), 2}) || len(state) != 3 {
		t.Fatalf("bad state %s, %v", raw, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	flushTestThread(t, e, th)
	if _, _, err := e.store.ReadDriveContent(ctx, vol.ID, "docs/file", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("local delete not synced: %v", err)
	}
	versions, err := e.store.ListDriveVersions(ctx, vol.ID)
	if err != nil || len(versions) != 3 || versions[0].Version != 3 || !strings.Contains(versions[0].Message, th.ID) || !strings.Contains(versions[0].Message, "run-42") {
		t.Fatalf("versions: %+v %v", versions, err)
	}
	seen := map[string]bool{}
	for !seen[protocol.TableDriveVolumes] || !seen[protocol.TableDriveVersions] || !seen["delete"] {
		h := recvRealtime(t, sub.Events(), 2*time.Second).Hint
		if h.Scopes.VolumeID != vol.ID {
			continue
		}
		seen[h.Table] = true
		if h.Table == protocol.TableDriveEntries && h.Op == protocol.HintDelete {
			seen["delete"] = true
		}
	}
}

func TestDriveMountConflictAndRemotePruning(t *testing.T) {
	e, th, _ := driveTestEngine(t)
	ctx := t.Context()
	root := mountTestThread(t, e, th)
	file := filepath.Join(root, "project", "rules", "AGENTS.md")
	mountTestFile(t, file, "one")
	flushTestThread(t, e, th)
	vols, err := e.store.ListDriveVolumes(ctx, protocol.DriveVolumeListParams{Scope: "project"})
	if err != nil || len(vols) != 1 {
		t.Fatal(vols, err)
	}
	id := vols[0].ID
	for _, deleteLocal := range []bool{true, false} {
		mountTestThread(t, e, th)
		if deleteLocal {
			if err := os.Remove(file); err != nil {
				t.Fatal(err)
			}
		} else {
			mountTestFile(t, file, "local")
		}
		want := "new"
		if !deleteLocal {
			want = "newer"
		}
		if _, err := e.store.PutDriveEntry(ctx, id, "rules/AGENTS.md", []byte(want), "", "UI", false); err != nil {
			t.Fatal(err)
		}
		res, err := e.SyncFromThread(ctx, th, "run")
		if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "conflict") {
			t.Fatalf("expected conflict: %+v %v", res, err)
		}
		checkDriveFile(t, e, id, "rules/AGENTS.md", want)
		// Pre-turn remount must preserve retained local edits/deletes and keep surfacing the conflict.
		res, err = e.MountForThread(ctx, th)
		if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "conflict") {
			t.Fatalf("expected preserved conflict on remount: %+v %v", res, err)
		}
		if deleteLocal {
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatalf("remount restored conflicted local delete: %v", err)
			}
		} else {
			checkMountFile(t, file, "local")
		}
		// Explicit mount resets to remote once the operator opts to discard local conflict.
		if res, err := e.DriveSyncMount(ctx, th, "mount", ""); err != nil || len(res.Warnings) > 0 {
			t.Fatalf("explicit mount reset: %+v %v", res, err)
		}
		checkMountFile(t, file, want)
	}
	// Concurrent local + remote deletion retires mount state cleanly without a permanent conflict.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.DeleteDriveEntry(ctx, id, "rules/AGENTS.md", "UI"); err != nil {
		t.Fatal(err)
	}
	if res, err := e.MountForThread(ctx, th); err != nil || len(res.Warnings) > 0 {
		t.Fatalf("concurrent delete should retire cleanly: %+v %v", res, err)
	}
	if _, err := os.Stat(filepath.Dir(file)); !os.IsNotExist(err) {
		t.Fatalf("stale remote directory: %v", err)
	}
}

func TestDriveMountUnsafePathsAndLimits(t *testing.T) {
	for _, path := range []string{"", ".", "..", "/escape", "a/../b", "a//b", "x\x00y", "..\\escape", "a/.git/config", "C:/escape"} {
		if validDriveFile(path) {
			t.Errorf("accepted %q", path)
		}
	}
	e, th, _ := driveTestEngine(t)
	ctx := t.Context()
	th.ID = "../bad/id !"
	root := mountTestThread(t, e, th)
	if filepath.Base(root) != "___bad_id__" {
		t.Fatal(root)
	}
	out := t.TempDir()
	f := filepath.Join(out, "safe")
	mountTestFile(t, f, "outside")
	link := filepath.Join(root, "project", "link")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	vol, err := e.store.CreateDriveVolume(ctx, protocol.DriveVolumeCreateParams{Scope: "project", ScopeID: th.ProjectID, Name: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.PutDriveEntry(ctx, vol.ID, "link/safe", []byte("db"), "", "", false); err != nil {
		t.Fatal(err)
	}
	res, err := e.MountForThread(ctx, th)
	if err != nil || len(res.Warnings) == 0 {
		t.Fatalf("expected symlink refusal: %+v %v", res, err)
	}
	checkMountFile(t, f, "outside")
	big := filepath.Join(root, "project", "big")
	mountTestFile(t, big, "")
	if err := os.Truncate(big, driveFileLimit+1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f, filepath.Join(root, "project", "leak")); err != nil {
		t.Fatal(err)
	}
	state := map[string]driveBase{"project/../../safe": {VolumeID: vol.ID, SHA256: "fake"}, "project/link/safe": {VolumeID: vol.ID, SHA256: mountDigest([]byte("db"))}}
	raw, _ := json.Marshal(state)
	mountTestFile(t, filepath.Join(root, driveStateFile), string(raw))
	res, err = e.SyncFromThread(ctx, th, "run")
	if err != nil || len(res.Warnings) < 3 {
		t.Fatalf("expected oversized file and symlink warnings: %+v %v", res, err)
	}
	checkDriveFile(t, e, vol.ID, "link/safe", "db")
	after, _ := e.store.GetDriveVolume(ctx, vol.ID)
	if after.FileCount != 1 {
		t.Fatalf("unsafe import %+v", after)
	}
	th.WorktreePath = t.TempDir()
	if err := os.Symlink(out, filepath.Join(th.WorktreePath, ".nova")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.MountForThread(ctx, th); err == nil {
		t.Fatal("accepted symlinked .nova")
	}
	if _, err := os.Stat(filepath.Join(out, "drive")); !os.IsNotExist(err) {
		t.Fatal("escaped worktree")
	}
}

func TestDriveMountConcurrentFirstWrite(t *testing.T) {
	e, a, _ := driveTestEngine(t)
	b := a
	b.ID = "another"
	for _, th := range []protocol.Thread{a, b} {
		mountTestFile(t, filepath.Join(mountTestThread(t, e, th), "project", th.ID), "shared")
	}
	var wg sync.WaitGroup
	for _, th := range []protocol.Thread{a, b} {
		wg.Go(func() {
			res, err := e.SyncFromThread(t.Context(), th, "run")
			if err != nil || len(res.Warnings) > 0 {
				t.Errorf("flush: %+v %v", res, err)
			}
		})
	}
	wg.Wait()
	vols, err := e.store.ListDriveVolumes(t.Context(), protocol.DriveVolumeListParams{Scope: "project"})
	if err != nil || len(vols) != 1 || vols[0].CurrentVersion != 2 || vols[0].FileCount != 2 {
		t.Fatalf("concurrent first writes %+v %v", vols, err)
	}
}

func TestDriveMountLegacyVolume(t *testing.T) {
	e, th, _ := driveTestEngine(t)
	legacy := workspace.NewDriveStore(e.store.DataDir())
	v, err := legacy.CreateVolume("project", th.ProjectID, "existing")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := legacy.Write(v.ID, "doc", []byte("before"), "before"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(mountTestThread(t, e, th), "project", "doc")
	checkMountFile(t, file, "before")
	mountTestFile(t, file, "after")
	flushTestThread(t, e, th)
	for version, want := range map[int]string{1: "before", 2: "after"} {
		got, err := legacy.Read(v.ID, "doc", version)
		if err != nil || got.Content != want {
			t.Fatalf("legacy v%d: %+v %v", version, got, err)
		}
	}
}

func TestDriveMountProviderTerminalPaths(t *testing.T) {
	for _, outcome := range []string{"settled", "interrupted", "error"} {
		t.Run(outcome, func(t *testing.T) {
			e, th, mock := driveTestEngine(t, provider.MockTurnScript{WaitUntilStopped: true})
			ctx := t.Context()
			e.StartEffectWorkers(ctx)
			res, err := e.SendMessage(ctx, "cmd", protocol.MessageSendParams{ThreadID: th.ID, Text: "drive test"})
			if err != nil || res.Run == nil {
				t.Fatal(res, err)
			}
			waitUntil(t, 3*time.Second, func() bool { return len(mock.Sessions()) > 0 && len(mock.Sessions()[0].SentTurns()) > 0 }, "provider did not start")
			rel := ".nova/drive/" + th.ID + "/"
			if prompt := mock.Sessions()[0].Request().SystemPrompt; !strings.Contains(prompt, rel) || !strings.Contains(prompt, "project/") {
				t.Fatalf("missing mount prompt: %s", prompt)
			}
			f := filepath.Join(th.WorktreePath, rel, "project", "test")
			if _, err := os.Stat(filepath.Dir(f)); err != nil {
				t.Fatal(err)
			}
			mountTestFile(t, f, "partial")
			if outcome == "interrupted" {
				if err := e.StopThread(ctx, "stop", protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
					t.Fatal(err)
				}
			} else {
				e.sessionsMu.Lock()
				as := e.sessions[th.ID]
				e.sessionsMu.Unlock()
				e.settleTurnTerminal(ctx, as, outcome, "", nil)
			}
			waitUntil(t, 3*time.Second, func() bool {
				vols, err := e.store.ListDriveVolumes(ctx, protocol.DriveVolumeListParams{Scope: "project"})
				return err == nil && len(vols) == 1 && vols[0].FileCount == 1
			}, "terminal path lost Drive changes")
		})
	}
}

func TestDriveMountScopeChange(t *testing.T) {
	e, th, _ := driveTestEngine(t)
	ctx := t.Context()
	captain, err := e.store.CreateCaptain(ctx, protocol.CaptainCreateParams{Title: "Owner", ProjectID: th.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	capRoot := mountTestThread(t, e, captain)
	mountTestFile(t, filepath.Join(capRoot, "captain", "AGENTS.md"), "Owner instructions")
	mountTestFile(t, filepath.Join(capRoot, "project", "AGENTS.md"), "Project instructions")
	flushTestThread(t, e, captain)
	prompt := provider.JoinInstructions(e.buildInstructions(ctx, captain, protocol.AppPreferences{}, th.WorktreePath))
	if strings.Count(prompt, "Owner instructions") != 1 {
		t.Fatalf("Captain instructions missing or repeated: %s", prompt)
	}
	th.CaptainID = captain.ID
	root := mountTestThread(t, e, th)
	checkMountFile(t, filepath.Join(root, "captain", "AGENTS.md"), "Owner instructions")
	checkMountFile(t, filepath.Join(root, "project", "AGENTS.md"), "Project instructions")
	if prompt := e.drivePrompt(ctx, th); !strings.Contains(prompt, "captain/ (read-only for crew)") {
		t.Fatal(prompt)
	}
	th.CaptainID = ""
	th.ProjectID = ""
	mountTestThread(t, e, th)
	for _, scope := range []string{"project", "captain"} {
		if _, err := os.Stat(filepath.Join(root, scope)); !os.IsNotExist(err) {
			t.Errorf("scope %q was not pruned: %v", scope, err)
		}
	}
	checkMountFile(t, filepath.Join(root, driveStateFile), "{}")
}

func TestDriveMountUnavailableWorktreeDoesNotBreakTurn(t *testing.T) {
	e, th, mock := driveTestEngine(t)
	if err := os.Remove(th.WorktreePath); err != nil {
		t.Fatal(err)
	}
	e.StartEffectWorkers(t.Context())
	sent, err := e.SendMessage(t.Context(), "cmd", protocol.MessageSendParams{ThreadID: th.ID, Text: "continue"})
	if err != nil || sent.Run == nil {
		t.Fatal(sent, err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		run, err := e.store.GetRun(t.Context(), sent.Run.ID)
		return err == nil && run.Status == protocol.RunStatusCompleted
	}, "missing worktree blocked provider turn")
	if strings.Contains(mock.Sessions()[0].Request().SystemPrompt, ".nova/drive/") {
		t.Fatal("unavailable mount advertised")
	}
	if _, err := os.Stat(th.WorktreePath); !os.IsNotExist(err) {
		t.Fatal("worktree recreated")
	}
}
