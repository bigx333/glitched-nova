package server_test

import (
	"os"
	"path/filepath"
	"testing"

	"glitched-nova/internal/protocol"
)

func TestDriveSyncMountRPC(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	cwd := initTempGitRepo(t)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Sync", RootPath: cwd})
	if err != nil {
		t.Fatal(err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, WorktreeMode: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	p := protocol.DriveSyncMountParams{ThreadID: th.ID}
	info, err := cli.DriveSyncMount(ctx, p)
	if err != nil || info.Mounted || info.Path != filepath.Join(cwd, ".nova", "drive", th.ID) {
		t.Fatalf("inspect %+v %v", info, err)
	}
	if _, err := os.Stat(info.Path); !os.IsNotExist(err) {
		t.Fatal("inspect modified the worktree")
	}
	p.Action = "mount"
	if _, err := agent.DriveSyncMount(ctx, p); err == nil {
		t.Fatal("agent was allowed to force checkout")
	}
	vol, err := cli.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{Scope: "project", ScopeID: proj.ID, Name: "Project"})
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if _, err := cli.DriveWrite(ctx, protocol.DriveWriteParams{VolumeID: vol.ID, Path: path, Content: body}); err != nil {
			t.Fatal(err)
		}
	}
	write("doc", "initial")
	mounted, err := cli.DriveSyncMount(ctx, p)
	if err != nil || !mounted.Mounted || mounted.Path != info.Path {
		t.Fatal(mounted, err)
	}
	dir := filepath.Join(info.Path, "project")
	if err := os.WriteFile(filepath.Join(dir, "doc"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	write("other", "from UI")
	p.Action = "sync"
	res, err := cli.DriveSyncMount(ctx, p)
	if err != nil || len(res.Warnings) > 0 {
		t.Fatal(res, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "other")); err != nil || string(data) != "from UI" {
		t.Fatal(string(data), err)
	}
	got, err := cli.DriveRead(ctx, protocol.DriveReadParams{VolumeID: vol.ID, Path: "doc"})
	if err != nil || got.Content != "changed" {
		t.Fatal(got, err)
	}
	p.Action = "bogus"
	if _, err := cli.DriveSyncMount(ctx, p); err == nil {
		t.Fatal("accepted invalid action")
	}
}
