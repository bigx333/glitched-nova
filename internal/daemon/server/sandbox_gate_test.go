package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	gateBox       = "sbx_boat_sbx-1"
	gateSettingUp = "still being set up"
	gateDeleting  = "is being deleted"
)

// startWork tries to start each kind of work on the first sandbox, as other
// agents and the user would, and returns the errors.
func startWork(t *testing.T, cli *client.Client) map[string]error {
	t.Helper()
	ctx := context.Background()
	parent, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Agent", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := cli.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, HostID: gateBox, Title: "Sub", Prompt: "do", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	return map[string]error{
		"chat":     cli.Call(ctx, protocol.MethodThreadCreate, protocol.ThreadCreateParams{HostID: gateBox, Title: "Chat", WorktreeMode: "scratch"}, nil),
		"subagent": cli.Call(ctx, protocol.MethodSubagentStart, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: draft.Thread.ID, Placement: protocol.SubagentPlacementShared}, nil),
		"terminal": cli.Call(ctx, protocol.MethodTerminalCreate, protocol.TerminalCreateParams{HostID: gateBox, Cwd: dir}, nil),
		"file":     cli.Call(ctx, protocol.MethodFSWrite, protocol.FSWriteParams{HostID: gateBox, RootPath: dir, RelPath: "a.txt", Content: "work"}, nil),
		"command":  cli.Call(ctx, protocol.MethodSandboxExec, protocol.SandboxExecParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: "sbx-1", Command: "make"}, nil),
		"move":     cli.Call(ctx, protocol.MethodThreadMoveHost, protocol.ThreadMoveHostParams{ThreadID: parent.ID, TargetHostID: gateBox}, nil),
	}
}

func wantClosed(t *testing.T, cli *client.Client, why string) {
	t.Helper()
	for what, err := range startWork(t, cli) {
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s on a sandbox that %s: %v", what, why, err)
		}
	}
	// Looking at it is fine.
	if _, err := cli.ThreadList(context.Background(), protocol.ThreadListParams{HostID: gateBox}); err != nil {
		t.Errorf("list its threads: %v", err)
	}
}

func wantOpen(t *testing.T, cli *client.Client) {
	t.Helper()
	for what, err := range startWork(t, cli) {
		// Whether the stand-in for a sandbox can do it doesn't matter here.
		if err != nil && (strings.Contains(err.Error(), gateSettingUp) || strings.Contains(err.Error(), gateDeleting)) {
			t.Errorf("%s is still refused: %v", what, err)
		} else if err != nil && (what == "chat" || what == "command" || what == "subagent") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if listedAsSettingUp(t, cli) {
		t.Error("host.list still says that it is being set up")
	}
}

func listedAsSettingUp(t *testing.T, cli *client.Client) bool {
	t.Helper()
	res, err := cli.HostList(context.Background(), protocol.HostListParams{})
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(res.Hosts, func(h protocol.Host) bool { return h.ID == gateBox && h.Sandbox != nil && h.Sandbox.SettingUp })
}

// slowClone makes clones of the project's remote wait until release is called,
// and then fail. waitClone waits until one has begun.
func slowClone(t *testing.T) (waitClone, release func()) {
	t.Helper()
	started, gate := make(chan struct{}, 16), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-gate
		http.Error(w, "gone", http.StatusNotFound)
	}))
	released := false
	release = func() {
		if !released {
			released = true
			close(gate)
		}
	}
	t.Cleanup(func() { release(); srv.Close() })
	if err := os.WriteFile(os.Getenv("GIT_CONFIG_GLOBAL"), []byte("[url \""+srv.URL+"/app.git\"]\n\tinsteadOf = https://example.com/acme/app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		select {
		case <-started:
		case <-time.After(20 * time.Second):
			t.Fatal("no clone began")
		}
	}, release
}

func captainLaunch(projectID string) protocol.LaunchStartParams {
	return protocol.LaunchStartParams{ID: "gate", Title: "Captain", Captain: &protocol.CaptainCreateParams{
		HostID: "cloud:boat", ProjectID: projectID, Branch: "main", ProviderID: "mock", ModelID: "mock-sonnet",
	}}
}

// Nobody else can work on a sandbox while a launch sets it up, because it goes
// if that fails. Whatever ends the launch opens the sandbox if it is still there.
func TestSandboxIsClosedDuringItsSetup(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, cli *client.Client, release func()){
		"fails": func(_ *testing.T, _ *client.Client, release func()) { release() },
		"dismissed": func(t *testing.T, cli *client.Client, _ func()) {
			if err := cli.Call(context.Background(), protocol.MethodLaunchDismiss, protocol.IDParams{ID: "gate"}, nil); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLaunchFixture(t)
			close(f.adapter.gate)
			cli := f.client(t)
			proj := f.project(t, cli)
			waitClone, release := slowClone(t)
			startLaunch(t, cli, captainLaunch(proj.ID))
			waitClone()
			if !listedAsSettingUp(t, cli) {
				t.Error("host.list doesn't say that it is being set up")
			}
			wantClosed(t, cli, gateSettingUp)

			// A provider may take other names for the sandbox than its ID.
			f.adapter.mu.Lock()
			f.adapter.sandboxes["its-name"] = f.adapter.sandboxes["sbx-1"]
			f.adapter.sandboxes["docker-id"] = f.adapter.sandboxes["sbx-1"]
			f.adapter.mu.Unlock()
			if _, err := f.hub.Store().UpsertSandbox(t.Context(), protocol.SandboxInstance{ID: "docker-id", ProviderID: protocol.SandboxProviderDocker, Name: "other", State: "running"}); err != nil {
				t.Fatal(err)
			}
			execs := f.adapter.execCalls.Load()
			for name, why := range map[string]string{"its-name": gateSettingUp, "docker-id": gateSettingUp, "no-such-name": "not found"} {
				err := cli.Call(t.Context(), protocol.MethodSandboxExec, protocol.SandboxExecParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: name, Command: "make"}, nil)
				if err == nil || !strings.Contains(err.Error(), why) {
					t.Errorf("command on %s: %v, want %q", name, err, why)
				}
			}
			if n := f.adapter.execCalls.Load() - execs; n != 0 {
				t.Errorf("%d commands reached the provider", n)
			}

			f.adapter.failDelete.Store(true)
			var tried atomic.Bool
			// The first turn of its Captain can fail before the launch is over.
			f.adapter.onDelete = func() {
				tried.Store(true)
				for range 20 {
					if !listedAsSettingUp(t, cli) {
						t.Error("host.list doesn't say that it is being set up during a cleanup")
						return
					}
				}
			}
			f.hub.CleanUpAfterFailedCaptain(gateBox, "thr_none")
			if !tried.Swap(false) {
				t.Error("the cleanup didn't run")
			}

			f.adapter.onDelete = func() { wantClosed(t, cli, gateSettingUp); tried.Store(true) }
			end(t, cli, release)
			eventually(t, 20*time.Second, func() bool { return tried.Load() && !listedAsSettingUp(t, cli) }, "the launch never ended")
			f.adapter.onDelete = nil
			wantOpen(t, cli)
		})
	}
}

func TestSandboxOpensOnceItsLaunchIsDone(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	startLaunch(t, cli, captainLaunch(f.project(t, cli).ID))
	l := waitLaunch(t, cli, "gate", protocol.LaunchDone)
	if _, err := cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: l.Thread.ID, Text: "hi", ProviderID: "mock", ModelID: "mock-sonnet"}); err != nil {
		t.Errorf("message to the new Captain: %v", err)
	}
	wantOpen(t, cli)
}

// The launch is over when the first turn of its Captain fails.
func TestSandboxIsClosedDuringTheCleanup(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	startLaunch(t, cli, captainLaunch(f.project(t, cli).ID))
	captain := waitLaunch(t, cli, "gate", protocol.LaunchDone).Thread
	if !f.hub.SandboxIsFresh(gateBox) {
		t.Fatal("its own launch counted as other work")
	}

	f.adapter.failDelete.Store(true)
	deletes := 0
	f.adapter.onDelete = func() { deletes++; wantClosed(t, cli, gateDeleting) }
	f.hub.CleanUpAfterFailedCaptain(gateBox, captain.ID)
	if deletes != 1 {
		t.Fatalf("sandbox deletes = %d, want 1", deletes)
	}

	// Someone else's clone that began before the cleanup is no thread that the
	// sandbox could list.
	waitClone, release := slowClone(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cli.Call(context.Background(), protocol.MethodProjectClone, protocol.ProjectCloneParams{
			HostID: gateBox, RemoteURL: "https://example.com/acme/app.git", TargetDir: filepath.Join(t.TempDir(), "app"),
		}, nil)
	}()
	waitClone()
	f.hub.CleanUpAfterFailedCaptain(gateBox, captain.ID)
	release()
	<-done
	if deletes != 1 {
		t.Error("the sandbox was deleted under a running clone")
	}
	wantOpen(t, cli)
}

// A chat that the app starts on the sandbox is a launch as well, but another one.
func TestAnotherLaunchIsOtherWork(t *testing.T) {
	f := newLaunchFixture(t)
	close(f.adapter.gate)
	cli := f.client(t)
	startLaunch(t, cli, captainLaunch(f.project(t, cli).ID))
	waitLaunch(t, cli, "gate", protocol.LaunchDone)
	second := boatThread("", "")
	second.HostID, second.WorktreeMode = gateBox, "scratch"
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "second", Title: "Second", Thread: second})
	waitLaunch(t, cli, "second", protocol.LaunchDone)
	if f.hub.SandboxIsFresh(gateBox) {
		t.Error("a failed Captain would still delete this sandbox")
	}
}

// wantKept waits until Nova has given up deleting the first sandbox by itself.
func wantKept(t *testing.T, f *launchFixture, cli *client.Client) {
	t.Helper()
	eventually(t, 20*time.Second, func() bool {
		res, err := cli.SandboxList(context.Background(), protocol.SandboxListParams{})
		return err == nil && len(res.Sandboxes) == 1 && strings.Contains(res.Sandboxes[0].LastError, "others may work on it")
	}, "the sandbox isn't listed with the reason why it was kept")
	if n := f.adapter.deleteCalls.Load(); n != 0 {
		t.Errorf("sandbox deletes = %d, want 0", n)
	}
	eventually(t, 20*time.Second, func() bool { return !f.hub.SandboxIsBlocked(gateBox) }, "the sandbox never opened again")
}

// The block ends on its own when a cleanup hangs, which then may not delete the
// sandbox any more.
func TestCleanupThatHangsKeepsTheSandbox(t *testing.T) {
	for name, limit := range map[string]time.Duration{
		"launch":  time.Second - server.SandboxLaunchTimeout, // counts from its start
		"captain": 500 * time.Millisecond,
	} {
		t.Run(name, func(t *testing.T) {
			f := newLaunchFixture(t)
			t.Cleanup(server.SetSandboxCleanupLimit(limit))
			close(f.adapter.gate)
			cli := f.client(t)
			proj := f.project(t, cli)
			// Right before the delete, the cleanup collects news of crew, also of
			// one that leaves. That waits here.
			link := store.CrewLink{ThreadID: "thr_left", HostID: gateBox, CaptainID: "captain"}
			if err := f.hub.Store().SaveCrewLink(t.Context(), link); err != nil {
				t.Fatal(err)
			}
			if err := f.hub.Store().LeaveCrewLink(t.Context(), link.ThreadID, link.CaptainID); err != nil {
				t.Fatal(err)
			}
			resume := sync.OnceFunc(f.hub.LockCrewOn(gateBox))
			t.Cleanup(resume)
			blocked := func() bool { return f.hub.SandboxIsBlocked(gateBox) }
			if name == "launch" {
				_, fail := slowClone(t)
				fail()
				startLaunch(t, cli, captainLaunch(proj.ID))
			} else {
				startLaunch(t, cli, captainLaunch(proj.ID))
				captain := waitLaunch(t, cli, "gate", protocol.LaunchDone).Thread
				go f.hub.CleanUpAfterFailedCaptain(gateBox, captain.ID)
			}
			eventually(t, 10*time.Second, blocked, "the sandbox was never closed")
			eventually(t, 10*time.Second, func() bool { return !blocked() }, "the sandbox never opened again")
			resume()
			wantKept(t, f, cli)
		})
	}
}

// The setup of the sandbox itself fails, but only after others could work on it.
func TestLateBootstrapFailureKeepsTheSandbox(t *testing.T) {
	f := newLaunchFixture(t)
	t.Cleanup(server.SetSandboxCleanupLimit(-server.SandboxLaunchTimeout))
	close(f.adapter.gate)
	f.adapter.mu.Lock()
	f.adapter.targetServer = nil // No novad can be reached.
	f.adapter.mu.Unlock()
	cli := f.client(t)
	startLaunch(t, cli, protocol.LaunchStartParams{ID: "gate", Thread: boatThread("", "")})
	waitLaunch(t, cli, "gate", protocol.LaunchFailed)
	wantKept(t, f, cli)
}

// Nothing kept others off the sandbox of a crew launch since the hub that ran it
// ended.
func TestRestartKeepsTheSandboxOfACrewLaunch(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	if _, err := f.app.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "box", Ephemeral: true}); err != nil {
		t.Fatal(err)
	}
	p := protocol.LaunchStartParams{ID: "gate", Title: "Painter", Thread: boatThread(f.project.ID, "main"), Crew: &protocol.LaunchCrew{ThreadID: "thr_painter", CaptainID: f.captain.ID}}
	rec := store.LaunchRecord{Launch: protocol.NewLaunch(p, time.Now().UTC()), Params: p}
	rec.Launch.MadeHostID = gateBox
	if err := f.hub.Store().SaveLaunch(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	wantKept(t, f.launchFixture, f.app)
	wantOpen(t, f.app)
	f.waitTold(t, "Painter", "restarted")
}
