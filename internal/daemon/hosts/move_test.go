package hosts_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@nova.local", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@nova.local")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// moveEnv is a hub with a thread in a worktree of its own branch, and a peer
// with a clone of the same repository.
type moveEnv struct {
	hub, peer    *server.Server
	agent        *provider.MockAdapter // of the hub
	cli          *client.Client
	repoA, repoB string
	wt           string // the thread's worktree on the hub
	thread       protocol.Thread
	target       protocol.Project // on the peer
}

func newMoveEnv(t *testing.T) *moveEnv {
	t.Helper()
	ctx := t.Context()
	agent := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"the last words"}, WaitUntilStopped: true, StopDelay: 300 * time.Millisecond})
	hub, err := server.New(server.Config{DataDir: hosts.DataDirForTest(t), ListenAddr: "127.0.0.1:0", Version: "0.2.0-hub",
		Registry: provider.NewRegistry(agent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	e := &moveEnv{hub: hub, agent: agent, peer: startTestDaemon(t, "peer")}
	if e.cli, err = client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{HTTPURL: hub.URL(), WSURL: hub.WSURL(), Token: hub.Tokens().Full, Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion}}); err != nil {
		t.Fatal(err)
	}
	if err := e.cli.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.cli.Close() })
	if _, err := e.cli.HostAdd(ctx, protocol.HostAddParams{Name: "Peer", Transport: protocol.HostTransportDirect, HTTPURL: e.peer.URL(), WSURL: e.peer.WSURL(), Token: e.peer.Tokens().Full}); err != nil {
		t.Fatal(err)
	}
	e.repoA, e.repoB = initSharedClonedRepos(t)
	e.wt = filepath.Join(t.TempDir(), "wt")
	gitIn(t, e.repoA, "worktree", "add", "-b", "nova/feature", "--", e.wt)
	if e.target, err = e.peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "Shared", RootPath: e.repoB, DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if e.thread, err = hub.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Feature", ProviderID: provider.MockDriverID, ModelID: "mock-fast", WorktreeMode: "worktree", WorktreePath: e.wt, BaseBranch: "nova/feature"}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *moveEnv) move(t *testing.T, stop bool) (protocol.ThreadMoveHostResult, error) {
	t.Helper()
	var res protocol.ThreadMoveHostResult
	err := e.cli.Call(t.Context(), protocol.MethodThreadMoveHost, protocol.ThreadMoveHostParams{
		ThreadID: e.thread.ID, TargetHostID: e.peer.HostID(), TargetProjectID: e.target.ID, ForceStop: stop,
	}, &res)
	return res, err
}

// A branch of that name on the other machine may be at something else.
func TestMoveWithAWorktreeStartsAtTheLastCommit(t *testing.T) {
	e := newMoveEnv(t)
	gitIn(t, e.repoB, "branch", "nova/feature", gitIn(t, e.repoB, "commit-tree", "HEAD^{tree}", "-m", "other"))
	want := gitIn(t, e.wt, "rev-parse", "HEAD")
	res, err := e.move(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, res.TargetWorktreePath, "rev-parse", "HEAD"); got != want || res.TargetWorktreePath == e.repoB {
		t.Fatalf("the new worktree %s is at %s, want %s", res.TargetWorktreePath, got, want)
	}
	again, err := e.move(t, false)
	if err != nil || again.TargetWorktreePath == res.TargetWorktreePath {
		t.Fatalf("another move went to the first one's worktree %s (%v)", again.TargetWorktreePath, err)
	}
}

// Work that the other machine can't get would stay behind.
func TestMoveIsRefusedWithoutTheCommits(t *testing.T) {
	e := newMoveEnv(t)
	gitIn(t, e.wt, "commit", "--allow-empty", "-m", "only here")
	e.start(t)
	_, err := e.move(t, true)
	if err == nil || !strings.Contains(err.Error(), "neither the branch nova/feature nor its last commit") {
		t.Fatalf("err = %v", err)
	}
	if !e.hub.Engine().HasActiveRun(e.thread.ID) {
		t.Fatal("the turn was stopped for a move that can't be done")
	}
	if res, _ := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{}); len(res.Threads) != 0 {
		t.Fatal("a thread was made for a move that can't be done")
	}
}

func (e *moveEnv) start(t *testing.T) {
	t.Helper()
	if _, err := e.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: e.thread.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !e.hub.Engine().HasActiveRun(e.thread.ID); {
		if time.Now().After(deadline) {
			t.Fatal("no turn")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // it says something
}

func TestMoveStopsTheTurnFirst(t *testing.T) {
	e := newMoveEnv(t)
	e.start(t)
	res, err := e.move(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if th, _ := e.hub.Store().GetThread(t.Context(), e.thread.ID); th.ActiveRunID != "" || e.hub.Engine().HasActiveRun(e.thread.ID) {
		t.Fatalf("the source still runs: %s", th.Status)
	}
	msgs, err := e.peer.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: res.TargetThread.ID})
	if err != nil || len(msgs.Messages) == 0 || !strings.Contains(msgs.Messages[0].Text, "the last words") {
		t.Fatalf("what the agent said last didn't go along: %+v (%v)", msgs.Messages, err)
	}
}

func TestMoveToAnotherProviderLeavesTheModelBehind(t *testing.T) {
	e := newMoveEnv(t)
	res, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: e.thread.ID, TargetHostID: e.peer.HostID(), TargetProjectID: e.target.ID, ProviderID: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if th := res.TargetThread; th.ProviderID != "codex" || th.ModelID != "" {
		t.Errorf("moved to %s with %q", th.ProviderID, th.ModelID)
	}

	away, err := e.peer.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Away", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: away.ID, TargetHostID: "local", ProviderID: "codex", ModelID: "claude-opus-5-6"}); err == nil || !strings.Contains(err.Error(), `belongs to provider "claude"`) {
		t.Errorf("moved here on Codex with a Claude model: %v", err)
	}
}

func (e *moveEnv) hubMove(t *testing.T, p protocol.ThreadMoveHostParams) (protocol.ThreadMoveHostResult, error) {
	t.Helper()
	var res protocol.ThreadMoveHostResult
	err := e.cli.Call(t.Context(), protocol.MethodThreadMoveHost, p, &res)
	return res, err
}

// A thread that follows the default of its machine doesn't get more on one that
// allows more by default, there or back.
func TestMoveKeepsTheDefaultAccess(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	e := newMoveEnv(t)
	e.defaults(t, plan, full)
	res, err := e.move(t, false)
	if err != nil || res.TargetThread.PermissionMode != plan {
		t.Errorf("moved there: %q, %v", res.TargetThread.PermissionMode, err)
	}
	e.defaults(t, full, plan)
	away, err := e.peer.Store().CreateThread(t.Context(), protocol.ThreadCreateParams{Title: "Away", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	res, err = e.hubMove(t, protocol.ThreadMoveHostParams{ThreadID: away.ID, TargetHostID: "local"})
	if err != nil || res.TargetThread.PermissionMode != plan {
		t.Errorf("moved here: %q, %v", res.TargetThread.PermissionMode, err)
	}
}

func (e *moveEnv) defaults(t *testing.T, hub, peer protocol.PermissionMode) {
	t.Helper()
	for srv, mode := range map[*server.Server]protocol.PermissionMode{e.hub: hub, e.peer: peer} {
		if _, err := srv.Store().UpdatePreferences(t.Context(), []byte(`{"defaultPermissions":"`+string(mode)+`"}`)); err != nil {
			t.Error(err)
		}
	}
}

// The user lowers the access while the move waits for the turn to end.
func TestMoveTakesTheAccessThatWasLoweredMeanwhile(t *testing.T) {
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	for name, lower := range map[string]func(*testing.T, *moveEnv){
		"the default": func(t *testing.T, e *moveEnv) { e.defaults(t, plan, full) },
		"its own": func(t *testing.T, e *moveEnv) {
			mode := plan
			if _, err := e.hub.Store().UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: e.thread.ID, PermissionMode: &mode}); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newMoveEnv(t)
			e.defaults(t, full, full)
			e.start(t)
			lowered := make(chan struct{})
			go func() {
				defer close(lowered)
				for e.agent.Sessions()[0].StopCount() == 0 && t.Context().Err() == nil {
					time.Sleep(5 * time.Millisecond)
				}
				lower(t, e)
			}()
			res, err := e.move(t, true)
			<-lowered
			if err != nil || res.TargetThread.PermissionMode != plan {
				t.Errorf("moved with %q, %v", res.TargetThread.PermissionMode, err)
			}
		})
	}
}

// The access can't be read once the new thread is there: its first turn could
// have more than the user allows by now.
func TestMoveWithoutTheAccessStartsNothing(t *testing.T) {
	e := newMoveEnv(t)
	reads := 0
	res, err := hosts.MoveThreadToHost(t.Context(), e.hub.Store(), git.NewRunner(), e.hub.Hosts(), e.hub.Engine(), protocol.ThreadMoveHostParams{
		ThreadID: e.thread.ID, TargetHostID: e.peer.HostID(), TargetProjectID: e.target.ID,
		ArchiveSource: true,
		CaptainAccess: func(context.Context) (protocol.PermissionMode, error) {
			if reads++; reads > 1 {
				return "", errors.New("the machine is gone")
			}
			return protocol.PermissionFullAccess, nil
		},
	})
	if err == nil || reads != 2 || res.TargetThread.ID == "" {
		t.Fatalf("after %d reads: %+v, %v", reads, res.TargetThread, err)
	}
	for _, want := range []string{"the conversation didn't arrive, so the old thread stays active", `"Empty: Feature"`, "the machine is gone"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the user reads %v, without %q", err, want)
		}
	}
	if old, err := e.hub.Store().GetThread(t.Context(), e.thread.ID); err != nil || old.Archived {
		t.Errorf("the old thread is archived: %v, %v", old.Archived, err)
	}
	msgs, err := e.peer.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: res.TargetThread.ID})
	if err != nil || len(msgs.Messages) != 0 {
		t.Errorf("it was sent %+v, %v", msgs.Messages, err)
	}
}

func TestACallThatCantBeMadeIsNotSent(t *testing.T) {
	e := newMoveEnv(t)
	want := errors.New("no access")
	_, err := e.hub.Hosts().ProxyRPC(t.Context(), e.peer.HostID(), protocol.MethodThreadCreate, hosts.AtSend(func(context.Context) (any, error) {
		return protocol.ThreadCreateParams{Title: "Never", ProviderID: provider.MockDriverID}, want
	}))
	if !errors.Is(err, hosts.ErrNotSent) || !errors.Is(err, want) || err.Error() != "no access" {
		t.Errorf("err = %v", err)
	}
	if threads, err := e.peer.Store().ListThreads(t.Context(), protocol.ThreadListParams{}); err != nil || len(threads.Threads) != 0 {
		t.Errorf("the machine has %+v, %v", threads, err)
	}
}

// Whatever goes wrong before the request is on its way, the caller knows that
// it did nothing. What the machine answers is something else.
func TestWhatFailsBeforeTheRequestIsNotSent(t *testing.T) {
	e := newMoveEnv(t)
	call := func(ctx context.Context, hostID string, at hosts.AtSend) error {
		_, err := e.hub.Hosts().ProxyRPC(ctx, hostID, protocol.MethodThreadGet, at)
		return err
	}
	params := func(context.Context) (any, error) { return protocol.IDParams{ID: "thr_none"}, nil }
	if err := call(t.Context(), e.peer.HostID(), params); err == nil || errors.Is(err, hosts.ErrNotSent) {
		t.Errorf("answered: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err := call(ctx, e.peer.HostID(), func(ctx context.Context) (any, error) {
		cancel()
		return params(ctx)
	})
	if !errors.Is(err, hosts.ErrNotSent) || !errors.Is(err, context.Canceled) {
		t.Errorf("out of time after the parameters: %v", err)
	}
	if err := call(t.Context(), "host_unknown", params); !errors.Is(err, hosts.ErrNotSent) {
		t.Errorf("no such machine: %v", err)
	}
	down, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	_ = e.peer.Shutdown(down)
	// Until the hub sees the close it can still try to write to the old
	// connection. A failed write can't tell us whether the request was sent.
	eventually(t, "the hub to notice the shutdown", func() bool {
		if err := down.Err(); err != nil {
			t.Fatal(err)
		}
		return e.hub.Hosts().ConnectedPeerClient(e.peer.HostID()) == nil
	})
	if err := call(down, e.peer.HostID(), params); !errors.Is(err, hosts.ErrNotSent) {
		t.Errorf("the machine is off: %v", err)
	}
}
