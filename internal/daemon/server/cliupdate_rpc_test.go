package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

type fakeCLILookup struct {
	mu      sync.Mutex
	answers map[string]string
	calls   atomic.Int32
}

func (l *fakeCLILookup) Latest(ctx context.Context, s cliupdate.Source) (string, error) {
	l.calls.Add(1)
	l.mu.Lock()
	defer l.mu.Unlock()
	for substr, ver := range l.answers {
		if strings.Contains(s.URL, substr) {
			return ver, nil
		}
	}
	return "", nil
}

// fakeCLIAdapter is an in-process ProviderAdapter with controllable version,
// binary path, and optional blocking turn execution for busy/whenIdle tests.
type fakeCLIAdapter struct {
	id string

	mu         sync.Mutex
	binaryPath string
	version    string
	available  bool

	holdTurnCh chan struct{} // when non-nil, SendTurn waits for close before settling
	started    func()        // when non-nil, called once a session has started, before its turn
	messages   atomic.Int32  // turns with the text sentText
}

func (a *fakeCLIAdapter) DriverID() string { return a.id }

func (a *fakeCLIAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true}
}

func (a *fakeCLIAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return protocol.ProviderInfo{
		ID:            a.id,
		Name:          cliupdate.Name(a.id),
		BinaryPath:    a.binaryPath,
		Version:       a.version,
		Available:     a.available,
		Authenticated: a.available,
		Capabilities:  a.Capabilities(),
	}, nil
}

func (a *fakeCLIAdapter) Models(ctx context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{{ID: a.id + "-default", ProviderID: a.id, Name: "Default", Enabled: true}}, nil
}

func (a *fakeCLIAdapter) SetVersion(v string) {
	a.mu.Lock()
	a.version = v
	a.mu.Unlock()
}

func (a *fakeCLIAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	hold := a.holdTurnCh
	a.mu.Unlock()
	sess := &fakeCLISession{
		id:         "sess-" + a.id,
		providerID: a.id,
		events:     make(chan provider.AgentEvent, 16),
		done:       make(chan struct{}),
		holdCh:     hold,
		messages:   &a.messages,
		started: sync.OnceFunc(func() {
			if a.started != nil {
				a.started()
			}
		}),
	}
	sess.emit(provider.AgentEvent{
		Kind:      provider.EventSessionStarted,
		Timestamp: time.Now().UTC(),
		SessionStarted: &provider.SessionStartedEvent{
			ProviderID:        a.id,
			ProviderSessionID: sess.id,
			Model:             req.Model,
		},
	})
	return sess, nil
}

const sentText = "Go on with it"

type fakeCLISession struct {
	id         string
	providerID string
	events     chan provider.AgentEvent
	done       chan struct{}
	holdCh     chan struct{}
	started    func()
	messages   *atomic.Int32
	closeOnce  sync.Once

	// emitMu orders sends on events before Close closes it: the engine may
	// close a session while its turn goroutine is still emitting.
	emitMu sync.Mutex
	closed bool
}

func (s *fakeCLISession) emit(ev provider.AgentEvent) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	if s.closed {
		return
	}
	select {
	case s.events <- ev:
	case <-s.done:
	}
}

func (s *fakeCLISession) Events() <-chan provider.AgentEvent { return s.events }

// ProviderSessionID is what the engine asks for first once the session has started.
func (s *fakeCLISession) ProviderSessionID() string {
	s.started()
	return s.id
}
func (s *fakeCLISession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	return nil
}
func (s *fakeCLISession) StopTurn(context.Context) error { return nil }
func (s *fakeCLISession) RespondRequest(context.Context, string, map[string]any) error {
	return nil
}
func (s *fakeCLISession) Close() error {
	s.closeOnce.Do(func() {
		close(s.done)
		s.emitMu.Lock()
		s.closed = true
		close(s.events)
		s.emitMu.Unlock()
	})
	return nil
}
func (s *fakeCLISession) SendTurn(ctx context.Context, in provider.TurnInput) error {
	if in.Text == sentText { // Not a suggestion for the next one.
		s.messages.Add(1)
	}
	s.emit(provider.AgentEvent{
		Kind:      provider.EventTurnStarted,
		Timestamp: time.Now().UTC(),
		TurnStarted: &provider.TurnStartedEvent{
			TurnID:    in.TurnID,
			MessageID: in.MessageID,
		},
	})
	go func() {
		if s.holdCh != nil {
			select {
			case <-s.holdCh:
			case <-ctx.Done():
			}
		}
		s.emit(provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			Timestamp: time.Now().UTC(),
			TextDelta: &provider.TextDeltaEvent{
				MessageID: in.MessageID,
				Delta:     "done",
				Done:      true,
			},
		})
		s.emit(provider.AgentEvent{
			Kind:      provider.EventTurnCompleted,
			Timestamp: time.Now().UTC(),
			TurnCompleted: &provider.TurnCompletedEvent{
				TurnID:    in.TurnID,
				MessageID: in.MessageID,
				Outcome:   "settled",
			},
		})
	}()
	return nil
}

func makeFakeExec(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	testscript.Write(t, path, "#!/bin/sh\n")
	return path
}

func makeFakeSymlink(t *testing.T, target, linkPath string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatal(err)
	}
	return linkPath
}

func resolvedTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestServer_CLIUpdatesLocalCheckManualAndMockUpdate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	home := resolvedTempDir(t)
	// Claude native install (auto-updatable)
	claudeReal := makeFakeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323"))
	claudeBin := makeFakeSymlink(t, claudeReal, filepath.Join(home, ".local/bin/claude"))
	// Codex project-local node_modules (Manual only!)
	codexManualBin := makeFakeExec(t, filepath.Join(home, "myrepo/node_modules/@openai/codex/bin/codex.js"))

	claudeAdapter := &fakeCLIAdapter{
		id:         "claude",
		binaryPath: claudeBin,
		version:    "2.1.323 (Claude Code)",
		available:  true,
	}
	codexAdapter := &fakeCLIAdapter{
		id:         "codex",
		binaryPath: codexManualBin,
		version:    "codex-cli 0.170.0",
		available:  true,
	}

	lookup := &fakeCLILookup{
		answers: map[string]string{
			"claude-code": "2.1.330",
			"codex":       "0.171.0",
		},
	}

	var runnerCalls atomic.Int32
	var lastCommand []string
	var runnerMu sync.Mutex

	srv, err := server.New(server.Config{
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		SkipLock:                true,
		SkipWriteFiles:          true,
		Registry:                provider.NewRegistry(claudeAdapter, codexAdapter),
		CLILookup:               lookup,
		CLIHomeDir:              home,
		DisableCLIUpdateChecker: true,
		CLIRunUpdate: func(ctx context.Context, command, env []string) (string, error) {
			runnerCalls.Add(1)
			runnerMu.Lock()
			lastCommand = append([]string(nil), command...)
			runnerMu.Unlock()
			claudeAdapter.SetVersion("2.1.330 (Claude Code)")
			return "Updated Claude Code to 2.1.330", nil
		},
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// 1. CheckCLIUpdates returns both claude (auto-updatable) and codex (manual).
	chk, err := cli.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{})
	if err != nil {
		t.Fatalf("CheckCLIUpdates: %v", err)
	}
	if len(chk.Updates) != 2 {
		t.Fatalf("expected 2 updates, got %d: %+v", len(chk.Updates), chk.Updates)
	}

	byProvider := map[string]protocol.CLIUpdateStatus{}
	for _, u := range chk.Updates {
		byProvider[u.Provider] = u
	}

	cl := byProvider["claude"]
	if cl.HostID != "local" || cl.HostName == "" || cl.Installed != "2.1.323" || cl.Latest != "2.1.330" || !cl.Available || cl.Manual != "" {
		t.Fatalf("unexpected claude status: %+v", cl)
	}
	if len(cl.Command) != 2 || cl.Command[0] != claudeBin || cl.Command[1] != "update" {
		t.Fatalf("unexpected claude command: %q", cl.Command)
	}

	cx := byProvider["codex"]
	if cx.HostID != "local" || cx.Installed != "0.170.0" || cx.Latest != "0.171.0" || !cx.Available || cx.Manual == "" {
		t.Fatalf("unexpected codex manual status: %+v", cx)
	}

	// Second non-forced check hits cache (no extra lookup calls).
	callsBefore := lookup.calls.Load()
	if _, err := cli.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{}); err != nil {
		t.Fatalf("cached CheckCLIUpdates: %v", err)
	}
	if lookup.calls.Load() != callsBefore {
		t.Fatalf("expected cached check to make 0 extra lookups, got %d -> %d", callsBefore, lookup.calls.Load())
	}

	// 2. Manual update refusal: UpdateProviderCLI for codex returns Manual error and NEVER invokes runner.
	manualRes, err := cli.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{Provider: "codex"})
	if err != nil {
		t.Fatalf("UpdateProviderCLI(codex manual): %v", err)
	}
	if manualRes.Busy || manualRes.Error == "" || !strings.Contains(manualRes.Error, "node_modules") {
		t.Fatalf("expected manual refusal for codex, got %+v", manualRes)
	}
	if runnerCalls.Load() != 0 {
		t.Fatalf("runner must NOT be invoked for Manual install; got %d calls", runnerCalls.Load())
	}

	// 3. Successful mock update for claude: runs updater, re-probes to 2.1.330, Available becomes false.
	updRes, err := cli.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{Provider: "claude"})
	if err != nil {
		t.Fatalf("UpdateProviderCLI(claude): %v", err)
	}
	if updRes.Busy || updRes.Error != "" {
		t.Fatalf("unexpected error updating claude: %+v", updRes)
	}
	if !strings.Contains(updRes.Output, "2.1.330") || updRes.Status.Installed != "2.1.330" || updRes.Status.Available {
		t.Fatalf("expected claude updated to 2.1.330 and Available=false, got %+v", updRes)
	}
	if runnerCalls.Load() != 1 {
		t.Fatalf("expected 1 runner call, got %d", runnerCalls.Load())
	}
	runnerMu.Lock()
	gotCmd := lastCommand
	runnerMu.Unlock()
	if len(gotCmd) != 2 || gotCmd[0] != claudeBin || gotCmd[1] != "update" {
		t.Fatalf("runner invoked with unexpected command: %q", gotCmd)
	}

	// 4. Calling UpdateProviderCLI again when already at 2.1.330 skips running the updater.
	noopRes, err := cli.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{Provider: "claude"})
	if err != nil {
		t.Fatalf("UpdateProviderCLI(claude already current): %v", err)
	}
	if noopRes.Error != "" || !strings.Contains(noopRes.Output, "already at 2.1.330") || runnerCalls.Load() != 1 {
		t.Fatalf("expected already-current no-op, got %+v (runnerCalls=%d)", noopRes, runnerCalls.Load())
	}
}

// A message sent during an update waits for its end, also in a chat whose session
// is open. It goes out even if the update fails.
func TestMessageWaitsForTheUpdateOfItsAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	home := resolvedTempDir(t)
	claude := &fakeCLIAdapter{id: "claude", version: "2.1.323", available: true}
	claude.binaryPath = makeFakeSymlink(t, makeFakeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323")), filepath.Join(home, ".local/bin/claude"))
	updating, endUpdate := make(chan struct{}), make(chan struct{})
	srv, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", SkipLock: true, SkipWriteFiles: true, CLIHomeDir: home, DisableCLIUpdateChecker: true,
		Registry:  provider.NewRegistry(claude),
		CLILookup: &fakeCLILookup{answers: map[string]string{"claude-code": "2.1.330"}},
		CLIRunUpdate: func(context.Context, []string, []string) (string, error) {
			close(updating)
			<-endUpdate
			return "", errors.New("no space left")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(context.Background())
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	project, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Update", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: project.ID, ProviderID: "claude", ModelID: "claude-default", WorktreeMode: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	send := func() {
		if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: sentText}); err != nil {
			t.Fatal(err)
		}
	}
	now := func() protocol.Thread {
		got, err := cli.ThreadGet(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		return *got
	}
	send()
	waitFor(t, func() bool {
		return claude.messages.Load() == 1 && now().Status == protocol.ThreadStatusIdle && srv.Engine().ActiveRunCountForProvider("claude") == 0
	}, "the first turn didn't end")

	updated := make(chan *protocol.ProviderUpdateCLIResult, 1)
	go func() {
		res, _ := cli.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{Provider: "claude"})
		updated <- res
	}()
	select {
	case <-updating:
	case res := <-updated:
		t.Fatalf("no update ran: %+v", res)
	}
	send()
	waitFor(t, func() bool { return now().WaitsForUpdate || claude.messages.Load() > 1 }, "the chat doesn't say that it waits")
	if n := claude.messages.Load(); n != 1 {
		t.Errorf("%d turns were sent during the update, want only the one before", n-1)
	}
	close(endUpdate)
	if res := <-updated; res == nil || res.Error == "" {
		t.Errorf("the update ended with %+v, want its error", res)
	}
	waitFor(t, func() bool { return claude.messages.Load() > 1 && now().Status == protocol.ThreadStatusIdle }, "the message didn't go out after the update")
	if n, th := claude.messages.Load(), now(); n != 2 || th.WaitsForUpdate || th.LastError != "" {
		t.Errorf("%d turns, and the thread is %+v", n, th)
	}
}

func TestServer_CLIUpdateBusyRejectionAndWhenIdle(t *testing.T) {
	t.Run("turn runs", func(t *testing.T) { testCLIUpdateBusy(t, false) })
	t.Run("turn is about to run", func(t *testing.T) { testCLIUpdateBusy(t, true) })
}

// testCLIUpdateBusy asks for updates during a turn. With early, the first ones come
// as its session has started and the turn has not.
func testCLIUpdateBusy(t *testing.T, early bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	home := resolvedTempDir(t)
	claudeReal := makeFakeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323"))
	claudeBin := makeFakeSymlink(t, claudeReal, filepath.Join(home, ".local/bin/claude"))

	releaseTurn := make(chan struct{})
	claudeAdapter := &fakeCLIAdapter{
		id:         "claude",
		binaryPath: claudeBin,
		version:    "2.1.323",
		available:  true,
		holdTurnCh: releaseTurn,
	}

	reached, begin := make(chan struct{}), make(chan struct{})
	letBegin := sync.OnceFunc(func() { close(begin) })
	if early {
		claudeAdapter.started = func() {
			close(reached)
			<-begin
		}
	}

	lookup := &fakeCLILookup{answers: map[string]string{"claude-code": "2.1.330"}}
	var runnerCalls atomic.Int32

	srv, err := server.New(server.Config{
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		SkipLock:                true,
		SkipWriteFiles:          true,
		Registry:                provider.NewRegistry(claudeAdapter),
		CLILookup:               lookup,
		CLIHomeDir:              home,
		DisableCLIUpdateChecker: true,
		CLIRunUpdate: func(ctx context.Context, command, env []string) (string, error) {
			select {
			case <-releaseTurn:
			default:
				t.Error("updater ran while the turn was held")
			}
			runnerCalls.Add(1)
			claudeAdapter.SetVersion("2.1.330")
			return "updated", nil
		},
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())
	defer letBegin() // Shutdown waits for the turn's start.

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Start an active turn on "claude".
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "CLIUpdateBusyProj",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "Active Claude Turn",
		ProviderID:   "claude",
		ModelID:      "claude-default",
		WorktreeMode: "checkout",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "hold open",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}

	turnRuns := func() bool {
		runID, _ := srv.Engine().ActiveTurnContext(th.ID)
		return runID != ""
	}
	if early {
		select {
		case <-reached:
		case <-ctx.Done():
			t.Fatal("timed out waiting for the claude session")
		}
		if turnRuns() {
			t.Fatal("the turn runs already")
		}
	} else {
		eventually(t, 4*time.Second, func() bool { return srv.Engine().ActiveRunCountForProvider("claude") > 0 }, "timed out waiting for active claude run")
	}

	// 1. Immediate update without whenIdle MUST be rejected with Busy: true.
	busyRes, err := cli.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{
		Provider: "claude",
		WhenIdle: false,
	})
	if err != nil {
		t.Fatalf("UpdateProviderCLI(busy): %v", err)
	}
	if !busyRes.Busy || busyRes.Error == "" || runnerCalls.Load() != 0 {
		t.Fatalf("expected Busy=true rejection without running updater, got %+v (runnerCalls=%d)", busyRes, runnerCalls.Load())
	}

	// 2. Update with WhenIdle: true waits until the active turn finishes, then runs cleanly.
	type resPair struct {
		res *protocol.ProviderUpdateCLIResult
		err error
	}
	hub := srv.Engine().Hub()
	before := hub.SubscriberCount()
	doneCh := make(chan resPair, 1)
	go func() {
		r, uerr := cli.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{
			Provider: "claude",
			WhenIdle: true,
		})
		doneCh <- resPair{res: r, err: uerr}
	}()

	// waitProviderIdle subscribes to turn ends. Until it has done so,
	// releasing the turn could let an ordinary idle update pass this test.
	eventually(t, 4*time.Second, func() bool {
		select {
		case got := <-doneCh:
			t.Fatalf("whenIdle returned during the turn: %+v, %v", got.res, got.err)
		default:
		}
		return hub.SubscriberCount() > before
	}, "whenIdle didn't wait for the turn to end")
	letBegin()
	eventually(t, 4*time.Second, turnRuns, "timed out waiting for active claude turn")
	if runnerCalls.Load() != 0 {
		t.Fatalf("updater ran while turn was still active!")
	}
	close(releaseTurn)

	got := <-doneCh
	if got.err != nil {
		t.Fatalf("UpdateProviderCLI(whenIdle): %v", got.err)
	}
	if got.res.Busy || got.res.Error != "" || got.res.Status.Installed != "2.1.330" || runnerCalls.Load() != 1 {
		t.Fatalf("expected whenIdle update to succeed after turn settled, got %+v (runnerCalls=%d)", got.res, runnerCalls.Load())
	}
}

func TestServer_CLIUpdatesMultiHostFanoutAndRemoteUpdate(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	homeA := resolvedTempDir(t)
	claudeReal := makeFakeExec(t, filepath.Join(homeA, ".local/share/claude/versions/2.1.323"))
	claudeBin := makeFakeSymlink(t, claudeReal, filepath.Join(homeA, ".local/bin/claude"))
	claudeA := &fakeCLIAdapter{
		id:         "claude",
		binaryPath: claudeBin,
		version:    "2.1.323",
		available:  true,
	}

	homeB := resolvedTempDir(t)
	codexReal := makeFakeExec(t, filepath.Join(homeB, ".codex/packages/standalone/0.170.0/codex"))
	codexBin := makeFakeSymlink(t, codexReal, filepath.Join(homeB, ".local/bin/codex"))
	codexB := &fakeCLIAdapter{
		id:         "codex",
		binaryPath: codexBin,
		version:    "0.170.0",
		available:  true,
	}

	lookupA := &fakeCLILookup{answers: map[string]string{"claude-code": "2.1.330"}}
	lookupB := &fakeCLILookup{answers: map[string]string{"codex": "0.171.0"}}

	var remoteRunnerCalls atomic.Int32

	hubA, err := server.New(server.Config{
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		SkipLock:                true,
		SkipWriteFiles:          true,
		Registry:                provider.NewRegistry(claudeA),
		CLILookup:               lookupA,
		CLIHomeDir:              homeA,
		DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatalf("hubA New: %v", err)
	}
	if err := hubA.Start(ctx); err != nil {
		t.Fatalf("hubA Start: %v", err)
	}
	defer hubA.Shutdown(context.Background())

	peerB, err := server.New(server.Config{
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		SkipLock:                true,
		SkipWriteFiles:          true,
		Registry:                provider.NewRegistry(codexB),
		CLILookup:               lookupB,
		CLIHomeDir:              homeB,
		DisableCLIUpdateChecker: true,
		CLIRunUpdate: func(ctx context.Context, command, env []string) (string, error) {
			remoteRunnerCalls.Add(1)
			codexB.SetVersion("0.171.0")
			return "Remote Codex updated to 0.171.0", nil
		},
	})
	if err != nil {
		t.Fatalf("peerB New: %v", err)
	}
	if err := peerB.Start(ctx); err != nil {
		t.Fatalf("peerB Start: %v", err)
	}
	defer peerB.Shutdown(context.Background())

	hubClient := newConnectedClient(t, hubA, hubA.Tokens().Full, protocol.ScopeFull)
	peerBClient := newConnectedClient(t, peerB, peerB.Tokens().Full, protocol.ScopeFull)

	// Pair and connect Peer B to Hub A.
	pairCode, err := peerBClient.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "CLI Update Peer"})
	if err != nil {
		t.Fatalf("Peer B HostPairCreate: %v", err)
	}
	paired, err := hubClient.HostAdd(ctx, protocol.HostAddParams{
		Name:      "Remote Sandbox B",
		Transport: protocol.HostTransportDirect,
		Address:   peerB.URL(),
		PairCode:  pairCode.Code,
	})
	if err != nil {
		t.Fatalf("Hub A HostAdd: %v", err)
	}
	if _, err := hubClient.HostConnect(ctx, paired.ID); err != nil {
		t.Fatalf("Hub A HostConnect: %v", err)
	}

	// 1. Hub fan-out (HostID == "") aggregates local + remote Peer B updates.
	agg, err := hubClient.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{})
	if err != nil {
		t.Fatalf("CheckCLIUpdates fanout: %v", err)
	}
	if len(agg.Updates) != 2 {
		t.Fatalf("expected 2 aggregated updates (local + remote), got %d: %+v", len(agg.Updates), agg.Updates)
	}
	var sawLocalClaude, sawRemoteCodex bool
	for _, u := range agg.Updates {
		if u.HostID == "local" && u.Provider == "claude" && u.Available && u.Latest == "2.1.330" {
			sawLocalClaude = true
		}
		if u.HostID == peerB.HostID() && u.HostName == "Remote Sandbox B" && u.Provider == "codex" && u.Available && u.Latest == "0.171.0" {
			sawRemoteCodex = true
		}
	}
	if !sawLocalClaude || !sawRemoteCodex {
		t.Fatalf("missing expected local or remote CLI update in fan-out: %+v", agg.Updates)
	}

	// 2. Targeted remote check returns only Peer B.
	onlyB, err := hubClient.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{HostID: peerB.HostID()})
	if err != nil {
		t.Fatalf("CheckCLIUpdates(peerB): %v", err)
	}
	if len(onlyB.Updates) != 1 || onlyB.Updates[0].HostID != peerB.HostID() || onlyB.Updates[0].Provider != "codex" {
		t.Fatalf("unexpected targeted remote check result: %+v", onlyB.Updates)
	}

	// 3. Targeted remote update executes on Peer B and returns updated remote status.
	updB, err := hubClient.UpdateProviderCLI(ctx, protocol.ProviderUpdateCLIParams{
		HostID:   peerB.HostID(),
		Provider: "codex",
	})
	if err != nil {
		t.Fatalf("UpdateProviderCLI(peerB): %v", err)
	}
	if updB.Error != "" || updB.Busy || updB.Status.HostID != peerB.HostID() ||
		updB.Status.HostName != "Remote Sandbox B" || updB.Status.Installed != "0.171.0" || updB.Status.Available {
		t.Fatalf("unexpected remote update result: %+v", updB)
	}
	if remoteRunnerCalls.Load() != 1 {
		t.Fatalf("expected 1 remote runner call on Peer B, got %d", remoteRunnerCalls.Load())
	}
}

func TestServer_BackgroundCLIUpdateCheckerBroadcastsNeverAutoUpdates(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	home := resolvedTempDir(t)
	claudeReal := makeFakeExec(t, filepath.Join(home, ".local/share/claude/versions/2.1.323"))
	claudeBin := makeFakeSymlink(t, claudeReal, filepath.Join(home, ".local/bin/claude"))
	claudeAdapter := &fakeCLIAdapter{
		id:         "claude",
		binaryPath: claudeBin,
		version:    "2.1.323",
		available:  true,
	}

	lookup := &fakeCLILookup{answers: map[string]string{"claude-code": "2.1.330"}}
	var runnerCalls atomic.Int32

	srv, err := server.New(server.Config{
		DataDir:                    t.TempDir(),
		ListenAddr:                 "127.0.0.1:0",
		SkipLock:                   true,
		SkipWriteFiles:             true,
		Registry:                   provider.NewRegistry(claudeAdapter),
		CLILookup:                  lookup,
		CLIHomeDir:                 home,
		CLIUpdateCheckInitialDelay: 120 * time.Millisecond,
		CLIUpdateCheckInterval:     500 * time.Millisecond, // The first check can be over before the test listens.
		CLIRunUpdate: func(ctx context.Context, command, env []string) (string, error) {
			runnerCalls.Add(1)
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer srv.Shutdown(context.Background())

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Verify preference defaults to true and persists false when toggled.
	prefs, err := cli.SettingsGet(ctx)
	if err != nil {
		t.Fatalf("SettingsGet: %v", err)
	}
	if !prefs.CheckCLIUpdatesEnabled() {
		t.Fatal("expected CheckCLIUpdatesEnabled() default to true")
	}

	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer evStream.Cancel()

	evCtx, evCancel := context.WithTimeout(ctx, 4*time.Second)
	defer evCancel()
	var ev protocol.RealtimeEvent
	for {
		ok, err := evStream.NextContext(evCtx, &ev)
		if err != nil || !ok {
			t.Fatalf("timed out waiting for EventCLIUpdatesAvailable delta (ok=%v err=%v)", ok, err)
		}
		if ev.Delta != nil && ev.Delta.Kind == protocol.EventCLIUpdatesAvailable {
			break
		}
	}

	var payload protocol.ProviderCheckUpdatesResult
	if err := json.Unmarshal(ev.Delta.Payload, &payload); err != nil {
		t.Fatalf("unmarshal EventCLIUpdatesAvailable payload: %v", err)
	}
	if len(payload.Updates) != 1 || payload.Updates[0].Provider != "claude" || !payload.Updates[0].Available {
		t.Fatalf("unexpected broadcast payload: %+v", payload)
	}
	if runnerCalls.Load() != 0 {
		t.Fatalf("background checker MUST NEVER auto-update CLIs; got %d runner calls", runnerCalls.Load())
	}

	// Verify CheckCLIUpdates preference can be disabled cleanly.
	patch, _ := json.Marshal(map[string]any{"checkCliUpdates": false})
	updatedPrefs, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: patch})
	if err != nil {
		t.Fatalf("SettingsUpdate(checkCliUpdates=false): %v", err)
	}
	if updatedPrefs.CheckCLIUpdatesEnabled() {
		t.Fatal("expected CheckCLIUpdatesEnabled() == false after disabling")
	}
}
