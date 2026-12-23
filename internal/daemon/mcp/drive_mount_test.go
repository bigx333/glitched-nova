package mcp_test

import (
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestMCPDriveMountCaptainFlushAndCrewReadOnly(t *testing.T) {
	ctx := t.Context()
	srv, dir := startTestDaemon(t)
	cli := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	project, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Crew", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	cap, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{Title: "Captain", ProjectID: project.ID, WorktreeMode: "checkout", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := cli.DriveSyncMount(ctx, protocol.DriveSyncMountParams{ThreadID: cap.ID, Action: "mount"})
	if err != nil || !res.Mounted {
		t.Fatal(res, err)
	}
	file := filepath.Join(res.Path, "captain", "AGENTS.md")
	if err := os.WriteFile(file, []byte("spawn rules"), 0600); err != nil {
		t.Fatal(err)
	}
	h := newServerHarness(t, mcp.Config{DataDir: dir, ThreadID: cap.ID, ProjectID: project.ID, Client: agent})
	out, _ := h.callTool("crew_spawn", map[string]any{"title": "Worker", "prompt": "Read rules"})
	spawn := decodeToolJSON[struct {
		Thread protocol.Thread `json:"thread"`
	}](t, out)
	id := spawn.Thread.ID
	if id == "" {
		t.Fatal(spawn)
	}
	waitForRules := func(want string) string {
		t.Helper()
		out, _ := h.callTool("crew_wait", map[string]any{"thread_id": id, "timeout_seconds": 10})
		if waited := decodeToolJSON[struct {
			TimedOut bool `json:"timedOut"`
		}](t, out); waited.TimedOut {
			t.Fatal("crew_wait timed out")
		}
		res, err := cli.DriveSyncMount(ctx, protocol.DriveSyncMountParams{ThreadID: id, Action: "inspect"})
		if err != nil || !res.Mounted {
			t.Fatalf("crew mount: %+v %v", res, err)
		}
		copy := filepath.Join(res.Path, "captain", "AGENTS.md")
		if data, err := os.ReadFile(copy); err != nil || string(data) != want {
			t.Fatalf("crew got %q, %v; want %q", data, err, want)
		}
		return copy
	}
	crew := newServerHarness(t, mcp.Config{DataDir: dir, ThreadID: id, ProjectID: project.ID, Client: agent})
	vols, err := cli.DriveVolumeList(ctx, protocol.DriveVolumeListParams{Scope: "captain", ScopeID: cap.ID})
	if err != nil || len(vols.Volumes) != 1 {
		t.Fatal(vols, err)
	}
	copy := waitForRules("spawn rules")
	denied, _ := crew.callTool("drive_write", map[string]any{"volumeId": vols.Volumes[0].ID, "path": "AGENTS.md", "content": "crew edit"})
	if !denied.IsError {
		t.Fatalf("crew could write directly to Captain Drive: %+v", denied)
	}
	if err := os.WriteFile(copy, []byte("crew edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(copy), "extra"), []byte("addition"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, remove := range []bool{false, true} {
		if remove {
			if err := os.Remove(copy); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := cli.DriveSyncMount(ctx, protocol.DriveSyncMountParams{ThreadID: id, Action: "flush"}); err != nil {
			t.Fatal(err)
		}
		vols, err := srv.Store().ListDriveVolumes(ctx, protocol.DriveVolumeListParams{Scope: "captain", ScopeID: cap.ID})
		if err != nil || len(vols) != 1 || vols[0].FileCount != 1 || vols[0].CurrentVersion != 1 {
			t.Fatalf("crew changed captain volume: %+v %v", vols, err)
		}
		fc, err := cli.DriveRead(ctx, protocol.DriveReadParams{VolumeID: vols[0].ID, Path: "AGENTS.md"})
		if err != nil || fc.Content != "spawn rules" {
			t.Fatal(fc, err)
		}
	}
	if err := os.WriteFile(file, []byte("message rules"), 0600); err != nil {
		t.Fatal(err)
	}
	msg, _ := h.callTool("crew_message", map[string]any{"thread_id": id, "text": "Read again"})
	_ = decodeToolJSON[protocol.MessageSendResult](t, msg)
	waitForRules("message rules")
	if _, err := os.Stat(filepath.Join(filepath.Dir(copy), "extra")); !os.IsNotExist(err) {
		t.Fatal("crew addition survived remount")
	}
}
