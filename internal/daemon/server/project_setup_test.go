package server_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// A phone that sleeps drops its connection. The setup it started goes on, and
// how it went is there afterwards.
func TestSetupRunOutlivesTheConnection(t *testing.T) {
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	dir := t.TempDir()
	proj, err := cli.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: dir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.ProjectSetupUpdate(t.Context(), protocol.ProjectSetupUpdateParams{ProjectID: proj.ID,
		InstallScript: "touch started; while [ ! -e go-on ]; do sleep 0.05; done; echo finished"}); err != nil {
		t.Fatal(err)
	}
	phone := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		_, _ = phone.ProjectSetupRun(t.Context(), protocol.ProjectSetupRunParams{ProjectID: proj.ID})
	}()
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(dir, "started")); return err == nil }, "the script")
	_ = phone.Close()
	<-answered
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	_, err = cli.ProjectSetupRun(t.Context(), protocol.ProjectSetupRunParams{ProjectID: proj.ID, WorktreePath: link + "/"})
	if refused := (*protocol.RPCError)(nil); !errors.As(err, &refused) || refused.Code != protocol.ErrCodeConflict {
		t.Fatalf("a second run beside it: %v", err)
	}
	time.Sleep(100 * time.Millisecond) // for the hub to notice
	if err := os.WriteFile(filepath.Join(dir, "go-on"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		got, err := cli.ProjectSetupGet(t.Context(), proj.ID)
		return err == nil && got.LastStatus == "succeeded" && strings.Contains(got.LastLog, "finished")
	}, "the end")
}

// The setup of a project on another machine runs there.
func TestSetupRunsOnTheProjectsMachine(t *testing.T) {
	hubs := connectedHubs(t, t.Context(), 2, [][2]int{{0, 1}}, (*server.Server).WSURL)
	there := newConnectedClient(t, hubs[1], hubs[1].Tokens().Full, protocol.ScopeFull)
	proj, err := there.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "p", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := there.ProjectSetupUpdate(t.Context(), protocol.ProjectSetupUpdateParams{ProjectID: proj.ID, InstallScript: "echo here"}); err != nil {
		t.Fatal(err)
	}
	app := newConnectedClient(t, hubs[0], hubs[0].Tokens().Full, protocol.ScopeFull)
	got, err := app.ProjectSetupRun(t.Context(), protocol.ProjectSetupRunParams{ProjectID: proj.ID})
	if err != nil || got.LastStatus != "succeeded" || !strings.Contains(got.LastLog, "here") {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// The hub sets a clone up itself, for an app that may be gone by then.
func TestCloneIsSetUpByTheHub(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", src}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	for _, setUp := range []bool{true, false} {
		res, err := cli.ProjectClone(t.Context(), protocol.ProjectCloneParams{RemoteURL: src, TargetDir: filepath.Join(t.TempDir(), "x"), CreateProject: &protocol.ProjectCreateParams{Name: "x"}, SetUp: setUp})
		if err != nil {
			t.Fatal(err)
		}
		proj, err := cli.ProjectGet(t.Context(), res.Project.ID)
		if err != nil {
			t.Fatal(err)
		}
		if has := proj.Setup != nil && proj.Setup.InstallScript != ""; has != setUp || (res.Project.Setup != nil) != setUp {
			t.Errorf("asked %v: project %+v, result %+v", setUp, proj.Setup, res.Project.Setup)
		}
	}
}
