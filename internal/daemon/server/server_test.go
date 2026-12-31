package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/git"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
	"glitched-nova/internal/testscript"
)

func initTempGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Nova Test",
			"GIT_AUTHOR_EMAIL=test@nova.local",
			"GIT_COMMITTER_NAME=Nova Test",
			"GIT_COMMITTER_EMAIL=test@nova.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Nova Test Repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial commit")
	return dir
}

func startTestServer(t *testing.T, adapters ...provider.ProviderAdapter) *server.Server {
	t.Helper()
	return startTestServerIn(t, nil, adapters...)
}

// startTestSandbox starts the novad of a sandbox that a hub made.
func startTestSandbox(t *testing.T, adapters ...provider.ProviderAdapter) *server.Server {
	t.Helper()
	return startTestServerIn(t, captaintest.InSandbox(t), adapters...)
}

func startTestServerIn(t *testing.T, sandbox *sandboxgithub.Setup, adapters ...provider.ProviderAdapter) *server.Server {
	t.Helper()
	var reg *provider.Registry
	if len(adapters) > 0 {
		reg = provider.NewRegistry(adapters...)
	} else {
		reg = provider.NewRegistry(provider.NewMockAdapter())
	}
	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		BuildID:    "test-build-1",
		Registry:   reg,

		SandboxGitHub: sandbox,
		// These tests can run in a sandbox that uses a hub's account pool itself.
		AccountPool: accountpool.ServiceOptions{Getenv: func(string) string { return "" }},
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv
}

func newConnectedClient(t *testing.T, srv *server.Server, token string, scope protocol.Scope) *client.Client {
	t.Helper()
	return newClientAt(t, srv.URL(), srv.WSURL(), token, scope)
}

func newClientAt(t *testing.T, httpURL, wsURL, token string, scope protocol.Scope) *client.Client {
	t.Helper()
	cfg := protocol.BootstrapConfig{
		HTTPURL:         httpURL,
		WSURL:           wsURL,
		Token:           token,
		Scope:           scope,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	c, err := client.New(client.Options{StaticConfig: &cfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestServer_HealthzAuthOriginTicketsAndScopes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := startTestServer(t)

	// 1. GET /healthz unauthenticated readiness.
	resp, err := http.Get(srv.URL() + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /healthz, got %d", resp.StatusCode)
	}
	var health protocol.HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	if !health.Ready || health.ProtocolVersion != protocol.ProtocolVersion || health.Version != "0.1.0-test" {
		t.Fatalf("unexpected healthz payload: %+v", health)
	}

	// 2. Wrong Bearer token rejected on /ws and /api/ws-ticket.
	_, wsResp, err := websocket.Dial(ctx, srv.WSURL(), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer wrong-token"}},
	})
	if err == nil || wsResp == nil || wsResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong bearer on /ws, got err=%v resp=%v", err, wsResp)
	}

	// 3. Foreign Origin rejected with 403 Forbidden even with valid token.
	_, originResp, err := websocket.Dial(ctx, srv.WSURL(), &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + srv.Tokens().Full},
			"Origin":        []string{"https://evil.example.com"},
		},
	})
	if err == nil || originResp == nil || originResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign origin, got err=%v resp=%v", err, originResp)
	}

	// 4. Single-use WS ticket minting + replay rejection.
	treq, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL()+"/api/ws-ticket", nil)
	treq.Header.Set("Authorization", "Bearer "+srv.Tokens().Full)
	tresp, err := http.DefaultClient.Do(treq)
	if err != nil {
		t.Fatalf("POST /api/ws-ticket: %v", err)
	}
	var ticketPayload struct {
		Ticket string         `json:"ticket"`
		Scope  protocol.Scope `json:"scope"`
	}
	_ = json.NewDecoder(tresp.Body).Decode(&ticketPayload)
	tresp.Body.Close()
	if tresp.StatusCode != http.StatusOK || ticketPayload.Ticket == "" || ticketPayload.Scope != protocol.ScopeFull {
		t.Fatalf("unexpected ticket response: status=%d payload=%+v", tresp.StatusCode, ticketPayload)
	}

	// Connect once using single-use ticket -> succeeds.
	ticketClient, err := client.New(client.Options{
		StaticConfig: &protocol.BootstrapConfig{
			HTTPURL: srv.URL(),
			WSURL:   srv.WSURL(),
			Ticket:  ticketPayload.Ticket,
			Scope:   protocol.ScopeFull,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ticketClient.Connect(ctx); err != nil {
		t.Fatalf("connect with single-use ticket failed: %v", err)
	}
	if info, err := ticketClient.DaemonInfo(ctx); err != nil || info.Version != "0.1.0-test" {
		t.Fatalf("DaemonInfo via ticket failed: info=%+v err=%v", info, err)
	}
	_ = ticketClient.Close()

	// Reusing the same ticket must fail with 401.
	_, replayResp, err := websocket.Dial(ctx, srv.WSURL()+"?ticket="+ticketPayload.Ticket, nil)
	if err == nil || replayResp == nil || replayResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on replayed single-use ticket, got err=%v resp=%v", err, replayResp)
	}

	// 5. Agent scope (ipc-token-agent) allowlist enforcement.
	agentClient := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	if h, err := agentClient.DaemonHealth(ctx); err != nil || !h.Ready {
		t.Fatalf("expected agent scope to allow daemon.health, got h=%+v err=%v", h, err)
	}
	if _, err := agentClient.IssueList(ctx, protocol.IssueListParams{}); err != nil {
		t.Fatalf("expected agent scope to allow issue.list, got %v", err)
	}
	_, err = agentClient.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Blocked", RootPath: t.TempDir()})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
		t.Fatalf("expected ErrCodeForbidden for agent calling project.create, got %v", err)
	}
}

func TestServer_EndToEndAgentTurnStreamingAndShadowCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	exitZero := 0

	mock := provider.NewMockAdapter(provider.MockTurnScript{
		ReasoningChunks: []string{"Thinking about ", "the edit..."},
		Tools: []provider.MockToolScript{
			{
				ItemID:       "cmd-item-1",
				ToolName:     "bash",
				Kind:         protocol.TurnItemCommand,
				Title:        "Run unit check",
				InputSummary: "go test ./...",
				OutputChunks: []string{"line 1: compiling\n", "line 2: PASS\n"},
				TouchedPaths: []string{"hello.txt"},
				ExitCode:     &exitZero,
			},
		},
		Requests: []provider.MockRequestScript{
			{
				ID:          "perm-req-1",
				Kind:        protocol.RequestKindPermission,
				Title:       "Approve command execution",
				Description: "Allow writing hello.txt",
				ToolName:    "bash",
				Command:     "echo hello > hello.txt",
			},
		},
		TextChunks: []string{"All done! ", "Created hello.txt."},
		Usage: &protocol.TokenUsage{
			InputTokens:      1200,
			OutputTokens:     350,
			TotalTokens:      1550,
			EstimatedCostUSD: 0.012,
		},
		Outcome:   "settled",
		StepDelay: 10 * time.Millisecond,
	})

	srv := startTestServer(t, mock)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// 1. Create Project + managed Worktree + Thread.
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Nova Demo",
		Code:     "CAP",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	thread, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "New Thread",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-fast",
		WorktreeMode: "worktree",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if thread.WorktreePath == "" || thread.WorktreePath == repoDir {
		t.Fatalf("expected managed worktree path separate from repoDir, got %q", thread.WorktreePath)
	}

	// Subscribe to thread stream AND CommandOutputHub stream BEFORE sending message.
	threadStream, err := cli.SubscribeThread(ctx, protocol.SubscribeThreadParams{ThreadID: thread.ID})
	if err != nil {
		t.Fatalf("SubscribeThread: %v", err)
	}
	defer threadStream.Cancel()

	cmdStream, err := cli.SubscribeCommandOutput(ctx, protocol.SubscribeCommandOutputParams{
		ThreadID: thread.ID,
		ItemID:   "cmd-item-1",
	})
	if err != nil {
		t.Fatalf("SubscribeCommandOutput: %v", err)
	}
	defer cmdStream.Cancel()

	// Write a real file inside the worktree so the async shadow-git checkpoint
	// captures a non-empty tree diff!
	if err := os.WriteFile(filepath.Join(thread.WorktreePath, "hello.txt"), []byte("hello from agent turn\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Send message to trigger scripted streaming turn.
	sendRes, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: thread.ID,
		Text:     "Please create hello.txt and run unit checks",
	})
	if err != nil || sendRes.Run == nil {
		t.Fatalf("MessageSend: res=%+v err=%v", sendRes, err)
	}

	// Consume thread events until run_end, approving the runtime_request mid-turn!
	var (
		gotReasoning strings.Builder
		gotText      strings.Builder
		gotToolDone  bool
		gotCmdDelta  bool
		gotReqRaised bool
		gotRunEnd    bool
	)
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	for !gotRunEnd {
		var ev protocol.RealtimeEvent
		ok, err := threadStream.NextContext(readCtx, &ev)
		if err != nil {
			t.Fatalf("threadStream.NextContext: %v", err)
		}
		if !ok {
			t.Fatal("threadStream closed before run_end")
		}
		if ev.Type != protocol.RealtimeDelta || ev.Delta == nil {
			continue
		}
		switch ev.Delta.Kind {
		case protocol.DeltaReasoningDelta:
			if ev.Delta.Reasoning != nil {
				gotReasoning.WriteString(ev.Delta.Reasoning.Delta)
			}
		case protocol.DeltaTextDelta:
			if ev.Delta.Text != nil {
				gotText.WriteString(ev.Delta.Text.Delta)
			}
		case protocol.DeltaToolActivity:
			if ev.Delta.ToolActivity != nil && ev.Delta.ToolActivity.Phase == protocol.TurnPhaseDone {
				gotToolDone = true
			}
		case protocol.DeltaCommandOutput:
			if ev.Delta.CommandOutput != nil && strings.Contains(ev.Delta.CommandOutput.Chunk, "compiling") {
				gotCmdDelta = true
			}
		case protocol.DeltaRuntimeRequest:
			if ev.Delta.RuntimeRequest != nil && ev.Delta.RuntimeRequest.Request.Status == protocol.RequestStatusPending {
				gotReqRaised = true
				resolved, rerr := cli.RequestResolve(ctx, protocol.RequestResolveParams{
					ID: ev.Delta.RuntimeRequest.Request.ID,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "allow",
						Note:     "approved in test",
					},
				})
				if rerr != nil || resolved.Status != protocol.RequestStatusResolved {
					t.Fatalf("RequestResolve failed: res=%+v err=%v", resolved, rerr)
				}
			}
		case protocol.DeltaRunEnd:
			if ev.Delta.RunEnd != nil && ev.Delta.RunEnd.Status == protocol.RunStatusCompleted {
				gotRunEnd = true
			}
		}
	}

	if !strings.Contains(gotText.String(), "All done!") {
		t.Fatalf("expected streamed assistant text, got %q", gotText.String())
	}
	if !strings.Contains(gotReasoning.String(), "Thinking") {
		t.Fatalf("expected streamed reasoning text, got %q", gotReasoning.String())
	}
	if !gotToolDone || !gotCmdDelta || !gotReqRaised {
		t.Fatalf("missing stream events: toolDone=%v cmdDelta=%v reqRaised=%v", gotToolDone, gotCmdDelta, gotReqRaised)
	}

	// Verify CommandOutputHub stream received coalesced raw command output.
	var cmdOut strings.Builder
	for {
		var frame protocol.CommandOutputDelta
		ok, err := cmdStream.NextContext(readCtx, &frame)
		if err != nil {
			t.Fatalf("cmdStream.NextContext: %v", err)
		}
		if !ok {
			break
		}
		cmdOut.WriteString(frame.Chunk)
		if frame.Finished {
			break
		}
	}
	if !strings.Contains(cmdOut.String(), "PASS") {
		t.Fatalf("expected CommandOutputHub stream to contain PASS, got %q", cmdOut.String())
	}

	// Verify lazy RunJournal read via thread.readToolOutput.
	jRes, err := cli.ThreadReadToolOutput(ctx, protocol.ThreadReadToolOutputParams{
		ThreadID: thread.ID,
		ItemID:   "cmd-item-1",
	})
	if err != nil || !strings.Contains(jRes.Content, "line 2: PASS") {
		t.Fatalf("ThreadReadToolOutput failed: res=%+v err=%v", jRes, err)
	}

	// The arguments of a call are read of the thread that it is in.
	if _, err := srv.Store().UpsertTurnItem(ctx, protocol.TurnItem{ID: "asked", ThreadID: thread.ID, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone}); err != nil {
		t.Fatal(err)
	}
	if err := srv.Store().KeepToolInput(ctx, "asked", `{"to":"x"}`); err != nil {
		t.Fatal(err)
	}
	var asked protocol.ThreadReadToolInputResult
	if err := cli.Call(ctx, protocol.MethodThreadReadToolInput, protocol.ThreadReadToolInputParams{ThreadID: thread.ID, ItemID: "asked"}, &asked); err != nil || asked.Input != `{"to":"x"}` {
		t.Fatalf("ThreadReadToolInput: %+v, %v", asked, err)
	}
	if err := cli.Call(ctx, protocol.MethodThreadReadToolInput, protocol.ThreadReadToolInputParams{ThreadID: "another", ItemID: "asked"}, &asked); err == nil {
		t.Fatal("the arguments are given for another thread")
	}

	// Verify async decoupled shadow-git checkpoint + turn diff completed cleanly!
	deadline := time.Now().Add(5 * time.Second)
	var cps *protocol.GitCheckpointsResult
	for time.Now().Before(deadline) {
		cps, err = cli.GitCheckpoints(ctx, thread.ID)
		if err == nil && len(cps.Checkpoints) > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(cps.Checkpoints) == 0 {
		t.Fatal("expected async checkpoint.capture to create a checkpoint")
	}
	// The turn's diff is stored after its checkpoint.
	var turns *protocol.GitTurnsResult
	for {
		turns, err = cli.GitTurns(ctx, thread.ID)
		if err != nil || len(turns.Turns) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil || len(turns.Turns) == 0 {
		t.Fatalf("expected turn diffs, got %+v err=%v", turns, err)
	}
	diffRes, err := cli.GitDiff(ctx, protocol.GitDiffParams{
		ThreadID: thread.ID,
		Scope:    protocol.DiffScopeTurn,
	})
	if err != nil || len(diffRes.Files) == 0 || diffRes.Files[0].Path != "hello.txt" {
		t.Fatalf("expected turn diff showing hello.txt, got %+v err=%v", diffRes, err)
	}

	// Verify smart local auto-title updated the thread title.
	updatedThread, err := cli.ThreadGet(ctx, thread.ID)
	if err != nil || updatedThread.Title == "New Thread" {
		t.Fatalf("expected auto-generated title, got %q (err=%v)", updatedThread.Title, err)
	}

	// Verify usage ledger recorded tokens for this thread and summary.
	usageSummary, err := cli.UsageSummary(ctx, protocol.UsageSummaryParams{})
	if err != nil || usageSummary.TotalTokens < 1550 {
		t.Fatalf("expected UsageSummary >= 1550 tokens, got %+v err=%v", usageSummary, err)
	}
	threadUsage, err := cli.UsageThread(ctx, thread.ID)
	if err != nil || threadUsage.Usage.TotalTokens < 1550 {
		t.Fatalf("expected UsageThread >= 1550 tokens, got %+v err=%v", threadUsage, err)
	}
}

func TestServer_PTYTerminalConnEchoAndResize(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	sess, err := cli.TerminalCreate(ctx, protocol.TerminalCreateParams{
		Cwd:   t.TempDir(),
		Shell: "/bin/sh",
		Cols:  80,
		Rows:  24,
		Title: "Test Shell",
	})
	if err != nil {
		t.Fatalf("TerminalCreate: %v", err)
	}

	tconn, err := cli.OpenTerminalConn(ctx, client.TerminalConnOptions{
		TerminalID: sess.ID,
		Cols:       80,
		Rows:       24,
	})
	if err != nil {
		t.Fatalf("OpenTerminalConn: %v", err)
	}

	// Resize viewport cleanly via per-terminal ordered lane.
	if err := tconn.Resize(100, 30); err != nil {
		t.Fatalf("TerminalConn.Resize: %v", err)
	}

	// Send echo command and verify live PTY output arrives through TerminalConn.Read.
	if _, err := tconn.Write([]byte("echo NOVA_PTY_OK\n")); err != nil {
		t.Fatalf("TerminalConn.Write: %v", err)
	}

	outCh := make(chan string, 1)
	go func() {
		var buf strings.Builder
		tmp := make([]byte, 4096)
		for {
			n, rerr := tconn.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
				if strings.Contains(buf.String(), "NOVA_PTY_OK") {
					outCh <- buf.String()
					return
				}
			}
			if rerr != nil {
				outCh <- buf.String()
				return
			}
		}
	}()

	select {
	case out := <-outCh:
		if !strings.Contains(out, "NOVA_PTY_OK") {
			t.Fatalf("expected NOVA_PTY_OK in PTY output, got %q", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for PTY echo")
	}

	// Close TerminalConn (detach != close): PTY session must stay alive!
	_ = tconn.Close()
	list, err := cli.TerminalList(ctx, protocol.TerminalListParams{})
	if err != nil || len(list.Sessions) != 1 || !list.Sessions[0].Running {
		t.Fatalf("expected PTY to stay running after detach, got %+v err=%v", list, err)
	}

	// Explicit TerminalClose terminates the PTY.
	if _, err := cli.TerminalClose(ctx, sess.ID); err != nil {
		t.Fatalf("TerminalClose: %v", err)
	}
}

// Apps read the issues again when a label is deleted. With the label still in
// an issue, the next change of its labels would be refused.
func TestDeletedLabelIsNewsOfIssues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	srv := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{}))
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	var label protocol.IssueLabel
	if err := cli.Call(ctx, protocol.MethodIssueLabelUpsert, protocol.IssueLabel{Name: "bug"}, &label); err != nil {
		t.Fatal(err)
	}
	iss, err := cli.IssueCreate(ctx, protocol.IssueCreateParams{Title: "One", LabelIDs: []string{label.ID}})
	if err != nil {
		t.Fatal(err)
	}
	hints, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableIssues}})
	if err != nil {
		t.Fatal(err)
	}
	defer hints.Cancel()
	if err := cli.Call(ctx, protocol.MethodIssueLabelDelete, protocol.IDParams{ID: label.ID}, nil); err != nil {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var ev protocol.RealtimeEvent
	if ok, err := hints.NextContext(wait, &ev); err != nil || !ok || ev.Hint == nil || ev.Hint.Table != protocol.TableIssues || ev.Hint.Op != protocol.HintUpdate {
		t.Fatalf("got %v %+v, %v", ok, ev, err)
	}
	got, err := cli.IssueList(ctx, protocol.IssueListParams{})
	if err != nil || len(got.Issues) != 1 || len(got.Issues[0].LabelIDs) != 0 || !got.Issues[0].UpdatedAt.After(iss.UpdatedAt) {
		t.Errorf("after it: %+v, %v", got, err)
	}
}

func TestServer_FeaturesDomainsAttachmentsMCPAndCDC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"Automation ran successfully"},
		Outcome:    "settled",
	})
	srv := startTestServer(t, mock)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// 1. SubscribeEvents CDC hints for issues + drive + memory.
	cdcStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		Tables: []string{protocol.TableIssues, protocol.TableMemoryTopics},
	})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer cdcStream.Cancel()

	// 2. Issues Kanban CRUD + Move + Comment.
	states, err := cli.IssueStateList(ctx)
	if err != nil || len(states.States) < 4 {
		t.Fatalf("expected seeded default issue states, got %+v err=%v", states, err)
	}
	iss, err := cli.IssueCreate(ctx, protocol.IssueCreateParams{
		Title:    "Ship local daemon",
		Priority: protocol.IssuePriorityHigh,
		StateID:  states.States[0].ID,
	})
	if err != nil {
		t.Fatalf("IssueCreate: %v", err)
	}
	moved, err := cli.IssueMove(ctx, protocol.IssueMoveParams{
		ID:       iss.ID,
		StateID:  states.States[2].ID,
		Position: 0,
	})
	if err != nil || moved.StateID != states.States[2].ID {
		t.Fatalf("IssueMove failed: %+v err=%v", moved, err)
	}
	if _, err := cli.IssueAddComment(ctx, protocol.IssueAddCommentParams{
		IssueID: iss.ID,
		Author:  "tester",
		Body:    "Looks great",
	}); err != nil {
		t.Fatalf("IssueAddComment: %v", err)
	}

	// Verify CDC HintEvent arrived for TableIssues!
	hintCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var hintEv protocol.RealtimeEvent
	ok, err := cdcStream.NextContext(hintCtx, &hintEv)
	if err != nil || !ok || hintEv.Type != protocol.RealtimeHint || hintEv.Hint.Table != protocol.TableIssues {
		t.Fatalf("expected TableIssues CDC HintEvent, got ok=%v ev=%+v err=%v", ok, hintEv, err)
	}

	// 3. Automations CRUD + manual trigger.
	auto, err := cli.AutomationCreate(ctx, protocol.AutomationCreateParams{
		Name:       "Daily Triage",
		Prompt:     "Review open issues",
		CronExpr:   "0 8 * * *",
		Timezone:   "UTC",
		Enabled:    true,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("AutomationCreate: %v", err)
	}
	autoRun, err := cli.AutomationTrigger(ctx, auto.ID)
	if err != nil || autoRun.ThreadID == "" {
		t.Fatalf("AutomationTrigger: run=%+v err=%v", autoRun, err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		runs, rerr := cli.AutomationRuns(ctx, protocol.AutomationRunsParams{AutomationID: auto.ID})
		if rerr == nil && len(runs.Runs) > 0 && runs.Runs[0].Status == protocol.AutomationRunSucceeded {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	runs, err := cli.AutomationRuns(ctx, protocol.AutomationRunsParams{AutomationID: auto.ID})
	if err != nil || len(runs.Runs) == 0 || runs.Runs[0].Status != protocol.AutomationRunSucceeded {
		t.Fatalf("expected automation run succeeded, got %+v err=%v", runs, err)
	}

	// 4. Drive versioned write v1 -> v2 -> restore v1.
	vol, err := cli.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope: protocol.DriveScopeUser,
		Name:  "Notes",
	})
	if err != nil {
		t.Fatalf("DriveVolumeCreate: %v", err)
	}
	if _, err := cli.DriveWrite(ctx, protocol.DriveWriteParams{
		VolumeID: vol.ID,
		Path:     "plan.md",
		Content:  "version one",
		Message:  "v1",
	}); err != nil {
		t.Fatalf("DriveWrite v1: %v", err)
	}
	if _, err := cli.DriveWrite(ctx, protocol.DriveWriteParams{
		VolumeID: vol.ID,
		Path:     "plan.md",
		Content:  "version two",
		Message:  "v2",
	}); err != nil {
		t.Fatalf("DriveWrite v2: %v", err)
	}
	vers, err := cli.DriveVersions(ctx, vol.ID)
	if err != nil || len(vers.Versions) < 2 {
		t.Fatalf("expected >= 2 drive versions, got %+v err=%v", vers, err)
	}
	if _, err := cli.DriveRestore(ctx, protocol.DriveRestoreParams{VolumeID: vol.ID, Version: 1}); err != nil {
		t.Fatalf("DriveRestore(1): %v", err)
	}
	readBack, err := cli.DriveRead(ctx, protocol.DriveReadParams{VolumeID: vol.ID, Path: "plan.md"})
	if err != nil || readBack.Content != "version one" {
		t.Fatalf("expected restored content %q, got %q (err=%v)", "version one", readBack.Content, err)
	}

	// 5. Memory CRUD (Save, Get, List, Forget, Restore).
	mem, err := cli.MemorySave(ctx, protocol.MemorySaveParams{
		Scope: protocol.MemoryScopeUser,
		File:  "conventions.md",
		Title: "Go Conventions",
		Body:  "Always run go test -race.",
	})
	if err != nil {
		t.Fatalf("MemorySave: %v", err)
	}
	if got, err := cli.MemoryGet(ctx, mem.ID); err != nil || got.Title != "Go Conventions" {
		t.Fatalf("MemoryGet: got=%+v err=%v", got, err)
	}
	if _, err := cli.MemoryForget(ctx, mem.ID); err != nil {
		t.Fatalf("MemoryForget: %v", err)
	}
	activeMems, err := cli.MemoryList(ctx, protocol.MemoryListParams{Scope: protocol.MemoryScopeUser})
	if err != nil || len(activeMems.Topics) != 0 {
		t.Fatalf("expected forgotten memory omitted from default list, got %+v", activeMems)
	}
	if restored, err := cli.MemoryRestore(ctx, mem.ID); err != nil || restored.Forgotten {
		t.Fatalf("MemoryRestore: got=%+v err=%v", restored, err)
	}

	// 6. MCP HTTP server probe + tools + call.
	mcpTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpcReq struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      any             `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&rpcReq)
		w.Header().Set("Content-Type", "application/json")
		switch rpcReq.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpcReq.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"serverInfo":      map[string]any{"name": "mock-mcp", "version": "1.0.0"},
					"capabilities":    map[string]any{"tools": map[string]any{}},
				},
			})
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpcReq.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "echo", "description": "Echo input"},
					},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpcReq.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "pong"}},
					"isError": false,
				},
			})
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer mcpTS.Close()

	mcpSrv, err := cli.MCPUpsert(ctx, protocol.MCPServer{
		Name:      "Mock HTTP MCP",
		Scope:     "global",
		Transport: protocol.MCPTransportHTTP,
		URL:       mcpTS.URL,
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("MCPUpsert: %v", err)
	}
	probed, err := cli.MCPProbe(ctx, mcpSrv.ID)
	if err != nil || probed.Status != "ready" || len(probed.Tools) != 1 || probed.Tools[0].Name != "echo" {
		t.Fatalf("MCPProbe failed: probed=%+v err=%v", probed, err)
	}
	callRes, err := cli.MCPCall(ctx, protocol.MCPCallParams{
		ServerID: mcpSrv.ID,
		ToolName: "echo",
		Args:     json.RawMessage(`{"msg":"ping"}`),
	})
	if err != nil || callRes.IsError || !strings.Contains(string(callRes.Content), "pong") {
		t.Fatalf("MCPCall failed: res=%+v err=%v", callRes, err)
	}

	// 7. Settings patch + Themes.
	prefs, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"themeMode":"dark","codeFontSize":15}`),
	})
	if err != nil || prefs.ThemeMode != "dark" || prefs.CodeFontSize != 15 {
		t.Fatalf("SettingsUpdate failed: prefs=%+v err=%v", prefs, err)
	}

	// 8. HTTP Attachment binary upload + download roundtrip.
	attBytes := []byte("PNG-binary-attachment-payload-0123456789")
	uploaded, err := cli.UploadAttachment(ctx, "", "screenshot.png", "image/png", bytes.NewReader(attBytes))
	if err != nil || uploaded.ID == "" || uploaded.Size != int64(len(attBytes)) {
		t.Fatalf("UploadAttachment failed: att=%+v err=%v", uploaded, err)
	}
	rc, ct, err := cli.DownloadAttachment(ctx, uploaded.ID)
	if err != nil {
		t.Fatalf("DownloadAttachment: %v", err)
	}
	downloaded, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(downloaded, attBytes) || !strings.HasPrefix(ct, "image/png") {
		t.Fatalf("DownloadAttachment mismatch: ct=%q bytes=%q", ct, string(downloaded))
	}
	// A missing blob is a 404; a blob that can't be read is a 500.
	if uploaded.LocalPath == "" {
		t.Fatalf("uploaded attachment has no blob path: %+v", uploaded)
	}
	downloadStatus := func() int {
		t.Helper()
		rc, _, err := cli.DownloadAttachment(ctx, uploaded.ID)
		if err == nil {
			_ = rc.Close()
			return http.StatusOK
		}
		var httpErr *client.HubHTTPError
		if !errors.As(err, &httpErr) {
			t.Fatalf("DownloadAttachment error is not an HTTP error: %v", err)
		}
		return httpErr.StatusCode
	}
	if err := os.Remove(uploaded.LocalPath); err != nil {
		t.Fatal(err)
	}
	if got := downloadStatus(); got != http.StatusNotFound {
		t.Fatalf("missing blob: HTTP %d, want 404", got)
	}
	if err := os.Mkdir(uploaded.LocalPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := downloadStatus(); got != http.StatusInternalServerError {
		t.Fatalf("unreadable blob: HTTP %d, want 500", got)
	}
	if err := os.Remove(uploaded.LocalPath); err != nil {
		t.Fatal(err)
	}

	// 9. Workspace FS + Search + SubscribeFS watch roundtrip.
	wsDir := t.TempDir()
	fsCtx, fsCancel := context.WithTimeout(ctx, time.Minute) // only a hang guard
	defer fsCancel()
	fsStream, err := cli.SubscribeFS(ctx, protocol.SubscribeFSParams{RootPath: wsDir})
	if err != nil {
		t.Fatalf("SubscribeFS: %v", err)
	}
	defer fsStream.Cancel()

	if _, err := cli.FSWrite(ctx, protocol.FSWriteParams{
		RootPath: wsDir,
		RelPath:  "notes.txt",
		Content:  "hello workspace search target",
	}); err != nil {
		t.Fatalf("FSWrite: %v", err)
	}

	var fsEv protocol.RealtimeEvent
	if ok, err := fsStream.NextContext(fsCtx, &fsEv); err != nil || !ok || fsEv.Delta == nil || fsEv.Delta.Kind != protocol.DeltaFSChange {
		t.Fatalf("expected DeltaFSChange from SubscribeFS, got ok=%v ev=%+v err=%v", ok, fsEv, err)
	}

	searchRes, err := cli.SearchContent(ctx, protocol.SearchContentParams{
		RootPath: wsDir,
		Query:    "search target",
	})
	if err != nil || len(searchRes.Matches) == 0 {
		t.Fatalf("SearchContent failed: res=%+v err=%v", searchRes, err)
	}
}

func TestServerKeepAwakeHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("GO_WANT_SERVER_KEEPAWAKE_HELPER") != "1" {
		return
	}
	select {}
}

func TestServer_KeepAwakeSettingsAndRuntimeWiring(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ka := orchestrator.NewKeepAwakeController(orchestrator.KeepAwakeOptions{
		Cooldown: 30 * time.Millisecond,
		CommandFactory: func(pctx context.Context) *exec.Cmd {
			cmd := exec.CommandContext(pctx, os.Args[0], "-test.run=TestServerKeepAwakeHelper")
			cmd.Env = append(os.Environ(), "GO_WANT_SERVER_KEEPAWAKE_HELPER=1")
			cmd.WaitDelay = 300 * time.Millisecond
			cmd.Cancel = func() error {
				if cmd.Process == nil {
					return nil
				}
				return cmd.Process.Signal(syscall.SIGTERM)
			}
			return cmd
		},
	})

	mock := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks:       []string{"working..."},
		WaitUntilStopped: true,
	})

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(mock),
		KeepAwake:  ka,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Enable keepAwake via settings.update RPC.
	prefs, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"keepAwake":true}`),
	})
	if err != nil || !prefs.KeepAwake || !ka.Enabled() {
		t.Fatalf("expected keepAwake enabled via settings.update, prefs=%+v enabled=%v err=%v", prefs, ka.Enabled(), err)
	}

	// Upload attachment + save memory + upsert MCP server before starting thread turn.
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x01, 0x02, 0x03, 0x04}
	att, err := cli.UploadAttachment(ctx, "", "screen.png", "image/png", bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("UploadAttachment: %v", err)
	}
	if _, err := cli.MemorySave(ctx, protocol.MemorySaveParams{
		Scope: protocol.MemoryScopeUser,
		Title: "Server Test Memory",
		Body:  "Always check keep-awake lifecycle.",
	}); err != nil {
		t.Fatalf("MemorySave: %v", err)
	}
	if _, err := cli.MCPUpsert(ctx, protocol.MCPServer{
		Name:      "test-stdio",
		Scope:     "global",
		Transport: protocol.MCPTransportStdio,
		Command:   "/bin/echo",
		Args:      []string{"ok"},
		Enabled:   true,
	}); err != nil {
		t.Fatalf("MCPUpsert: %v", err)
	}

	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:      "KeepAwake Thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Run long check",
		AttachmentIDs: []string{att.ID},
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}

	// Wait until run is active and KeepAwakeController is actively holding!
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !ka.IsHolding() {
		time.Sleep(15 * time.Millisecond)
	}
	if !ka.IsHolding() {
		t.Fatalf("expected KeepAwakeController to hold while run is active (activeRuns=%d)", srv.Engine().ActiveRunCount())
	}

	// Verify memory, MCP config path, and real attachment reached the provider session.
	var (
		sessions []*provider.MockSession
		turns    []provider.TurnInput
	)
	turnDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(turnDeadline) {
		sessions = mock.Sessions()
		if len(sessions) > 0 {
			turns = sessions[0].SentTurns()
			if len(turns) > 0 {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(sessions) == 0 {
		t.Fatal("expected at least 1 provider session")
	}
	req := sessions[0].Request()
	if !strings.Contains(req.SystemPrompt, "Always check keep-awake lifecycle.") {
		t.Fatalf("expected memory injected into SystemPrompt, got %q", req.SystemPrompt)
	}
	if req.MCPConfigPath == "" {
		t.Fatal("expected MCPConfigPath to be set on SessionRequest")
	}
	if len(turns) == 0 || len(turns[0].Attachments) != 1 || turns[0].Attachments[0].Path == "" {
		t.Fatalf("expected resolved attachment delivered to TurnInput, got %+v", turns)
	}

	// Stop the turn -> activeRuns drops to 0 -> KeepAwake releases after cooldown!
	if _, err := cli.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatalf("ThreadStop: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && ka.IsHolding() {
		time.Sleep(15 * time.Millisecond)
	}
	if ka.IsHolding() {
		t.Fatal("expected KeepAwakeController to release after active run stopped")
	}

	// Toggle keepAwake off via settings.update RPC.
	prefs, err = cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"keepAwake":false}`),
	})
	if err != nil || prefs.KeepAwake || ka.Enabled() {
		t.Fatalf("expected keepAwake disabled via settings.update, prefs=%+v enabled=%v err=%v", prefs, ka.Enabled(), err)
	}
}

func TestServer_CreateRecordsOnDiskBranchOverStaleClientBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	wtDir := filepath.Join(t.TempDir(), "attached-wt")
	for _, args := range [][]string{
		{"checkout", "-b", "feat/on-disk"},
		{"worktree", "add", "-b", "feat/in-worktree", wtDir},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repoDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Repo", Code: "REP", RootPath: repoDir})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	cases := []struct {
		mode, path, want string
	}{
		{"checkout", "", "feat/on-disk"},
		{"existing_worktree", wtDir, "feat/in-worktree"},
	}
	for _, tc := range cases {
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
			ProjectID:    proj.ID,
			Title:        "thread " + tc.mode,
			WorktreeMode: tc.mode,
			WorktreePath: tc.path,
			BaseBranch:   "stale-client-branch",
		})
		if err != nil {
			t.Fatalf("ThreadCreate(%s): %v", tc.mode, err)
		}
		if th.Branch != tc.want {
			t.Fatalf("thread.create %s recorded branch %q, want on-disk %q", tc.mode, th.Branch, tc.want)
		}

		cp, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
			ProjectID:    proj.ID,
			Title:        "captain " + tc.mode,
			WorktreeMode: tc.mode,
			WorktreePath: tc.path,
			Branch:       "stale-client-branch",
		})
		if err != nil {
			t.Fatalf("CaptainCreate(%s): %v", tc.mode, err)
		}
		if cp.Branch != tc.want {
			t.Fatalf("captain.create %s recorded branch %q, want on-disk %q", tc.mode, cp.Branch, tc.want)
		}
	}
}

func TestServer_ThreadCreateWorktreePersistenceErrorsAndExisting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	nonGitDir := t.TempDir()

	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	gitProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Git Repo",
		Code:     "GIT",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate git: %v", err)
	}
	nonGitProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Plain Folder",
		Code:     "PLN",
		RootPath: nonGitDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate non-git: %v", err)
	}

	// Subscribe to TableWorktrees hints before creating a worktree thread.
	wtStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		Tables: []string{protocol.TableWorktrees},
	})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer wtStream.Cancel()

	// 1. thread.create with worktree mode on a real git project creates a real git worktree,
	// persists it in worktrees table, and emits TableWorktrees.
	wtThread, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    gitProj.ID,
		Title:        "Feature Worktree",
		WorktreeMode: "worktree",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(worktree): %v", err)
	}
	if wtThread.WorktreePath == "" || wtThread.WorktreePath == repoDir {
		t.Fatalf("expected managed worktree path separate from repoDir, got %q", wtThread.WorktreePath)
	}
	if wtThread.Branch == "" {
		t.Fatalf("expected created worktree branch to be populated, got empty")
	}
	if _, statErr := os.Stat(filepath.Join(wtThread.WorktreePath, ".git")); statErr != nil {
		t.Fatalf("expected real git worktree at %q (.git missing: %v)", wtThread.WorktreePath, statErr)
	}

	wtList, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{ProjectID: gitProj.ID})
	if err != nil || len(wtList.Worktrees) != 1 || wtList.Worktrees[0].Path != wtThread.WorktreePath || wtList.Worktrees[0].ThreadID != wtThread.ID {
		t.Fatalf("expected persisted worktree in worktree.list, got %+v err=%v", wtList, err)
	}

	hintCtx, hintCancel := context.WithTimeout(ctx, 3*time.Second)
	defer hintCancel()
	var hintEv protocol.RealtimeEvent
	ok, err := wtStream.NextContext(hintCtx, &hintEv)
	if err != nil || !ok || hintEv.Type != protocol.RealtimeHint || hintEv.Hint == nil || hintEv.Hint.Table != protocol.TableWorktrees || hintEv.Hint.Op != protocol.HintInsert {
		t.Fatalf("expected TableWorktrees HintInsert, got ok=%v ev=%+v err=%v", ok, hintEv, err)
	}

	// 2. thread.create with worktree mode on a non-git project returns an RPC error
	// instead of silently succeeding with empty WorktreePath.
	_, err = cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    nonGitProj.ID,
		Title:        "Should Fail Worktree",
		WorktreeMode: "worktree",
	})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeGitError {
		t.Fatalf("expected ErrCodeGitError for worktree on non-git project, got %v", err)
	}
	nonGitThreads, err := cli.ThreadList(ctx, protocol.ThreadListParams{ProjectID: nonGitProj.ID})
	if err != nil || len(nonGitThreads.Threads) != 0 {
		t.Fatalf("expected no thread persisted after failed worktree creation, got %+v err=%v", nonGitThreads, err)
	}

	// 3. thread.create with existing_worktree validates path existence and detects branch.
	_, err = cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    gitProj.ID,
		Title:        "Missing Existing WT",
		WorktreeMode: "existing_worktree",
		WorktreePath: filepath.Join(t.TempDir(), "does-not-exist"),
	})
	rpcErr = nil
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeInvalidRequest {
		t.Fatalf("expected ErrCodeInvalidRequest for missing existing_worktree path, got %v", err)
	}

	existingAttached, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    gitProj.ID,
		Title:        "Attach Existing WT",
		WorktreeMode: "existing_worktree",
		WorktreePath: wtThread.WorktreePath,
	})
	if err != nil {
		t.Fatalf("ThreadCreate(existing_worktree): %v", err)
	}
	if existingAttached.WorktreePath != wtThread.WorktreePath || existingAttached.Branch != wtThread.Branch {
		t.Fatalf("expected existing_worktree to attach path=%q branch=%q, got path=%q branch=%q",
			wtThread.WorktreePath, wtThread.Branch, existingAttached.WorktreePath, existingAttached.Branch)
	}

	// 4. thread.create with empty ProjectID and empty WorktreeMode defaults to scratch with a real dir.
	scratchThread, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title: "Scratch Default",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(default scratch): %v", err)
	}
	if scratchThread.WorktreeMode != "scratch" || scratchThread.WorktreePath == "" {
		t.Fatalf("expected WorktreeMode=scratch and non-empty WorktreePath, got %+v", scratchThread)
	}
	if info, statErr := os.Stat(scratchThread.WorktreePath); statErr != nil || !info.IsDir() {
		t.Fatalf("expected scratch dir to exist on disk at %q: %v", scratchThread.WorktreePath, statErr)
	}
}

func TestServer_WorktreeDeleteReportsFilesystemFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Delete Failure Repo",
		Code:     "DEL",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "Delete Failure Worktree",
		WorktreeMode: "worktree",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	wtList, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{ProjectID: proj.ID})
	if err != nil || len(wtList.Worktrees) != 1 {
		t.Fatalf("expected one worktree record, got %+v err=%v", wtList, err)
	}
	wt := wtList.Worktrees[0]

	if err := os.WriteFile(filepath.Join(th.WorktreePath, "user-work.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := cli.WorktreeDelete(ctx, protocol.WorktreeDeleteParams{ID: wt.ID}); err == nil {
		t.Fatal("expected non-forced delete of dirty worktree to fail")
	}
	afterFailure, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{ProjectID: proj.ID})
	if err != nil || len(afterFailure.Worktrees) != 1 {
		t.Fatalf("failed delete must retain worktree record, got %+v err=%v", afterFailure, err)
	}
	if _, err := os.Stat(th.WorktreePath); err != nil {
		t.Fatalf("failed delete must retain worktree files: %v", err)
	}

	if _, err := cli.WorktreeDelete(ctx, protocol.WorktreeDeleteParams{ID: wt.ID, Force: true}); err != nil {
		t.Fatalf("forced delete: %v", err)
	}
	afterForce, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{ProjectID: proj.ID})
	if err != nil || len(afterForce.Worktrees) != 0 {
		t.Fatalf("forced delete must remove worktree record, got %+v err=%v", afterForce, err)
	}
	if _, err := os.Stat(th.WorktreePath); !os.IsNotExist(err) {
		t.Fatalf("forced delete must remove worktree files: %v", err)
	}
}

func TestServer_ThreadUpdateMoveProjectWorktreeAndEvictSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repoDir := initTempGitRepo(t)
	nonGitDir := t.TempDir()

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"turn 1 in scratch"}, Outcome: "settled"},
		provider.MockTurnScript{TextChunks: []string{"turn 2 in worktree"}, Outcome: "settled"},
	)
	srv := startTestServer(t, mock)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	gitProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Move Target Repo",
		Code:     "MOV",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate git: %v", err)
	}
	nonGitProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Non-Git Target",
		Code:     "NGT",
		RootPath: nonGitDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate non-git: %v", err)
	}

	// Start with a scratch thread and run one turn so a live idle provider session exists in scratch cwd.
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:      "Moveable Scratch Thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("ThreadCreate scratch: %v", err)
	}
	scratchPath := th.WorktreePath
	if th.WorktreeMode != "scratch" || scratchPath == "" {
		t.Fatalf("expected initial scratch workspace, got mode=%q path=%q", th.WorktreeMode, scratchPath)
	}

	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "first turn in scratch",
	}); err != nil {
		t.Fatalf("MessageSend #1: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, gerr := cli.ThreadGet(ctx, th.ID)
		if gerr == nil && cur.Status == protocol.ThreadStatusIdle && len(mock.Sessions()) >= 1 {
			msgs, _ := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
			if msgs != nil && len(msgs.Messages) >= 2 && msgs.Messages[len(msgs.Messages)-1].Status == "complete" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(mock.Sessions()) != 1 || mock.Sessions()[0].Request().Cwd != scratchPath {
		t.Fatalf("expected 1 mock session in scratch cwd %q, got count=%d", scratchPath, len(mock.Sessions()))
	}

	// Subscribe to TableWorktrees hints before moving thread into git project worktree.
	wtStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{
		Tables: []string{protocol.TableWorktrees},
	})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer wtStream.Cancel()

	// Moving scratch thread to a non-git project with worktree mode must fail with RPC error.
	nonGitID := nonGitProj.ID
	wtMode := "worktree"
	_, err = cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:           th.ID,
		ProjectID:    &nonGitID,
		WorktreeMode: &wtMode,
	})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeGitError {
		t.Fatalf("expected ErrCodeGitError moving to non-git worktree, got %v", err)
	}

	// Move scratch thread into the real git project with WorktreeMode="worktree".
	gitProjID := gitProj.ID
	moved, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:           th.ID,
		ProjectID:    &gitProjID,
		WorktreeMode: &wtMode,
	})
	if err != nil {
		t.Fatalf("ThreadUpdate move to worktree: %v", err)
	}
	if moved.ProjectID != gitProj.ID || moved.WorktreeMode != "worktree" || moved.WorktreePath == "" || moved.WorktreePath == scratchPath || moved.WorktreePath == repoDir {
		t.Fatalf("unexpected moved thread workspace: %+v", moved)
	}
	if moved.Branch == "" {
		t.Fatalf("expected non-empty Branch after moving to worktree, got %+v", moved)
	}
	if _, statErr := os.Stat(filepath.Join(moved.WorktreePath, ".git")); statErr != nil {
		t.Fatalf("expected real git worktree on disk at %q: %v", moved.WorktreePath, statErr)
	}

	// Verify persistence in SQLite via ThreadGet and WorktreeList.
	reloaded, err := cli.ThreadGet(ctx, th.ID)
	if err != nil {
		t.Fatalf("ThreadGet: %v", err)
	}
	if reloaded.ProjectID != gitProj.ID || reloaded.WorktreePath != moved.WorktreePath || reloaded.WorktreeMode != "worktree" || reloaded.Branch != moved.Branch {
		t.Fatalf("SQLite thread state mismatch: got %+v want project=%q path=%q branch=%q", reloaded, gitProj.ID, moved.WorktreePath, moved.Branch)
	}
	wtList, err := cli.WorktreeList(ctx, protocol.WorktreeListParams{ProjectID: gitProj.ID})
	if err != nil || len(wtList.Worktrees) != 1 || wtList.Worktrees[0].Path != moved.WorktreePath {
		t.Fatalf("expected moved worktree persisted in worktree.list, got %+v err=%v", wtList, err)
	}

	// Verify TableWorktrees CDC hint was emitted.
	hintCtx, hintCancel := context.WithTimeout(ctx, 3*time.Second)
	defer hintCancel()
	var hintEv protocol.RealtimeEvent
	ok, err := wtStream.NextContext(hintCtx, &hintEv)
	if err != nil || !ok || hintEv.Type != protocol.RealtimeHint || hintEv.Hint == nil || hintEv.Hint.Table != protocol.TableWorktrees {
		t.Fatalf("expected TableWorktrees hint on ThreadUpdate, got ok=%v ev=%+v err=%v", ok, hintEv, err)
	}

	// Run a second turn and verify a brand-new provider session starts in the NEW worktree cwd!
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "second turn in moved worktree",
	}); err != nil {
		t.Fatalf("MessageSend #2: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(mock.Sessions()) >= 2 {
			cur, gerr := cli.ThreadGet(ctx, th.ID)
			if gerr == nil && cur.Status == protocol.ThreadStatusIdle {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	sessions := mock.Sessions()
	if len(sessions) < 2 {
		t.Fatalf("expected stale idle session to be evicted and new session created, got %d session(s)", len(sessions))
	}
	if gotCwd := sessions[len(sessions)-1].Request().Cwd; gotCwd != moved.WorktreePath {
		t.Fatalf("expected second turn session cwd=%q, got %q", moved.WorktreePath, gotCwd)
	}

	// Switch thread to checkout mode -> WorktreePath=repoDir and resolved branch="main".
	checkoutMode := "checkout"
	inCheckout, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:           th.ID,
		WorktreeMode: &checkoutMode,
	})
	if err != nil {
		t.Fatalf("ThreadUpdate checkout: %v", err)
	}
	if inCheckout.WorktreePath != repoDir || inCheckout.Branch != "main" {
		t.Fatalf("expected checkout mode path=%q branch=main, got path=%q branch=%q", repoDir, inCheckout.WorktreePath, inCheckout.Branch)
	}

	// Clear ProjectID to "" -> returns thread to scratch with a real scratch dir.
	emptyProj := ""
	backScratch, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:        th.ID,
		ProjectID: &emptyProj,
	})
	if err != nil {
		t.Fatalf("ThreadUpdate clear project: %v", err)
	}
	if backScratch.ProjectID != "" || backScratch.WorktreeMode != "scratch" || backScratch.WorktreePath == "" || backScratch.WorktreePath == repoDir {
		t.Fatalf("expected cleared thread to return to scratch, got %+v", backScratch)
	}
	if info, statErr := os.Stat(backScratch.WorktreePath); statErr != nil || !info.IsDir() {
		t.Fatalf("expected scratch dir on disk at %q: %v", backScratch.WorktreePath, statErr)
	}
}

func TestServerStart_FallbackToEphemeralLoopbackOnAddrInUse(t *testing.T) {
	t.Parallel()
	// Occupy a loopback TCP port to deterministically trigger syscall.EADDRINUSE.
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blocker: %v", err)
	}
	defer blocker.Close()

	occupiedAddr := blocker.Addr().String()
	occupiedPort := blocker.Addr().(*net.TCPAddr).Port

	// 1. With AllowEphemeralFallback enabled, Start must cleanly fall back to
	// 127.0.0.1:0 and persist the actual bound ephemeral port to daemon.json.
	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:                dataDir,
		ListenAddr:             occupiedAddr,
		Version:                "0.1.0-test",
		BuildID:                "fallback-test",
		Registry:               provider.NewRegistry(provider.NewMockAdapter()),
		AllowEphemeralFallback: true,
	})
	if err != nil {
		t.Fatalf("server.New (fallback): %v", err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("server.Start (fallback) failed on EADDRINUSE: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	if srv.Addr() == occupiedAddr {
		t.Fatalf("expected fallback to an ephemeral port, still bound to %s", occupiedAddr)
	}

	info, err := lifecycle.ReadDaemonInfo(dataDir)
	if err != nil {
		t.Fatalf("ReadDaemonInfo after fallback: %v", err)
	}
	if info.Port == 0 || info.Port == occupiedPort {
		t.Fatalf("expected daemon.json port to be ephemeral (not 0 or %d), got %d", occupiedPort, info.Port)
	}
	if info.HTTPURL != srv.URL() {
		t.Fatalf("daemon.json HTTPURL=%q does not match srv.URL()=%q", info.HTTPURL, srv.URL())
	}

	// Verify /healthz on the fallback URL is healthy and matches local HostID.
	resp, err := http.Get(info.HTTPURL + "/healthz")
	if err != nil {
		t.Fatalf("GET %s/healthz: %v", info.HTTPURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 from fallback /healthz, got %d", resp.StatusCode)
	}
	var health protocol.HealthStatus
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode fallback /healthz: %v", err)
	}
	if !health.Ready || health.HostID != srv.HostID() {
		t.Fatalf("unexpected fallback healthz: %+v (want hostID=%q)", health, srv.HostID())
	}

	// 2. With StrictListenAddr enabled (e.g. explicit --listen or custom --port),
	// Start must NOT fall back and must return syscall.EADDRINUSE.
	strictSrv, err := server.New(server.Config{
		DataDir:          t.TempDir(),
		ListenAddr:       occupiedAddr,
		Version:          "0.1.0-test",
		BuildID:          "strict-test",
		Registry:         provider.NewRegistry(provider.NewMockAdapter()),
		StrictListenAddr: true,
	})
	if err != nil {
		t.Fatalf("server.New (strict): %v", err)
	}
	err = strictSrv.Start(context.Background())
	if err == nil {
		_ = strictSrv.Shutdown(context.Background())
		t.Fatalf("expected strict server.Start on occupied %s to fail with EADDRINUSE", occupiedAddr)
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Fatalf("expected syscall.EADDRINUSE for strict listen collision, got: %v", err)
	}
}

func TestServer_CaptainCreateFullFieldsAndAutoStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	repoDir := initTempGitRepo(t)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:          "Alpha Core",
		Code:          "ALP",
		RootPath:      repoDir,
		DefaultBranch: "main",
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	// 1. Create Captain with empty Title, full execution settings, and AutoStart: true.
	capTh, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		ProjectID:      proj.ID,
		WorktreeMode:   "worktree",
		Branch:         "main",
		ProviderID:     provider.MockDriverID,
		ModelID:        "mock-fast",
		Effort:         protocol.EffortHigh,
		Speed:          protocol.ModelSpeedFast,
		PermissionMode: protocol.PermissionAutoEdit,
		AutoStart:      true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}
	if capTh.Kind != protocol.ThreadKindCaptain {
		t.Fatalf("expected ThreadKindCaptain, got %q", capTh.Kind)
	}
	if capTh.Title != "Alpha Core Captain" {
		t.Fatalf("expected derived title 'Alpha Core Captain', got %q", capTh.Title)
	}
	if capTh.ProjectID != proj.ID || capTh.WorktreeMode != "worktree" || capTh.WorktreePath == "" {
		t.Fatalf("expected worktree resolved on project, got proj=%q mode=%q path=%q", capTh.ProjectID, capTh.WorktreeMode, capTh.WorktreePath)
	}
	if capTh.ProviderID != provider.MockDriverID || capTh.ModelID != "mock-fast" ||
		capTh.Effort != protocol.EffortHigh || capTh.Speed != protocol.ModelSpeedFast ||
		capTh.PermissionMode != protocol.PermissionAutoEdit {
		t.Fatalf("expected execution fields persisted, got %+v", capTh)
	}

	// Built-in Captain orchestration prompt is attached automatically.
	preview, err := cli.ThreadContextPreview(ctx, capTh.ID)
	if err != nil {
		t.Fatalf("ThreadContextPreview: %v", err)
	}
	if !strings.Contains(preview.SystemPrompt, "Captain Orchestration Role") {
		t.Fatalf("expected built-in Captain Orchestration Role in system prompt:\n%s", preview.SystemPrompt)
	}

	// AutoStart triggers the onboarding turn asynchronously using the built-in bootstrap prompt.
	deadline := time.Now().Add(5 * time.Second)
	var msgs protocol.MessageListResult
	for time.Now().Before(deadline) {
		res, merr := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: capTh.ID})
		if merr == nil && res != nil && len(res.Messages) > 0 {
			msgs = *res
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(msgs.Messages) == 0 {
		t.Fatalf("expected AutoStart onboarding message persisted for captain %s", capTh.ID)
	}
	if !strings.Contains(msgs.Messages[0].Text, "Nova Captain") {
		t.Fatalf("expected built-in Captain bootstrap prompt, got %q", msgs.Messages[0].Text)
	}

	// 2. AutoStart with an unregistered provider must still succeed immediately without failing captain.create.
	unregCap, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		ProjectID:  proj.ID,
		ProviderID: "nonexistent-provider",
		ModelID:    "nonexistent-model",
		AutoStart:  true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate with unregistered provider should not fail: %v", err)
	}
	if unregCap.Title != "Alpha Core Captain" || unregCap.ProjectID != proj.ID || unregCap.WorktreeMode != "worktree" || unregCap.WorktreePath == repoDir {
		t.Fatalf("unexpected default project captain: %+v", unregCap)
	}
}

func TestServer_CaptainRequiresProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	projA, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Project A",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate A: %v", err)
	}
	projB, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Project B",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate B: %v", err)
	}

	assertInvalidReq := func(label string, err error, wantSubstr string) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: expected error, got nil", label)
		}
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) {
			t.Fatalf("%s: expected *protocol.RPCError, got %T (%v)", label, err, err)
		}
		if rpcErr.Code != protocol.ErrCodeInvalidRequest {
			t.Fatalf("%s: expected code=%q, got %q (%s)", label, protocol.ErrCodeInvalidRequest, rpcErr.Code, rpcErr.Message)
		}
		if wantSubstr != "" && !strings.Contains(rpcErr.Message, wantSubstr) {
			t.Fatalf("%s: expected message %q to contain %q", label, rpcErr.Message, wantSubstr)
		}
	}

	// 1. captain.create without ProjectID fails with INVALID_REQUEST.
	_, err = cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title: "Scratch Captain",
	})
	assertInvalidReq("CaptainCreate empty ProjectID", err, "project is required")

	// 2. captain.create with WorktreeMode="scratch" fails with INVALID_REQUEST.
	_, err = cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:        "Scratch Mode Captain",
		ProjectID:    projA.ID,
		WorktreeMode: "scratch",
	})
	assertInvalidReq("CaptainCreate scratch mode", err, "scratch")

	// 3. captain.promoteThread on a scratch thread fails with INVALID_REQUEST.
	scratchTh, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:        "Unattached Scratch Thread",
		WorktreeMode: "scratch",
	})
	if err != nil {
		t.Fatalf("ThreadCreate scratch: %v", err)
	}
	_, err = cli.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{
		ThreadID: scratchTh.ID,
	})
	assertInvalidReq("CaptainPromoteThread scratch thread", err, "project is required")

	// 4. thread.update cannot detach a Captain from its project or switch it to scratch,
	//    but can move it to another project.
	capTh, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:     "Attached Captain",
		ProjectID: projA.ID,
	})
	if err != nil {
		t.Fatalf("CaptainCreate attached: %v", err)
	}
	emptyProj := ""
	_, err = cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:        capTh.ID,
		ProjectID: &emptyProj,
	})
	assertInvalidReq("ThreadUpdate clear Captain ProjectID", err, "Captains must remain attached to a project")

	scratchMode := "scratch"
	_, err = cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:           capTh.ID,
		WorktreeMode: &scratchMode,
	})
	assertInvalidReq("ThreadUpdate Captain scratch mode", err, "Captains must remain attached to a project")

	moved, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:        capTh.ID,
		ProjectID: &projB.ID,
	})
	if err != nil {
		t.Fatalf("ThreadUpdate move Captain to Project B: %v", err)
	}
	if moved.ProjectID != projB.ID {
		t.Fatalf("expected Captain moved to %s, got %q", projB.ID, moved.ProjectID)
	}
}

type probeCountingAdapter struct {
	id     string
	probes atomic.Int32
	models []protocol.ModelInfo
}

func (a *probeCountingAdapter) DriverID() string { return a.id }

func (a *probeCountingAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true}
}

func (a *probeCountingAdapter) Probe(_ context.Context) (protocol.ProviderInfo, error) {
	a.probes.Add(1)
	now := time.Now().UTC()
	return protocol.ProviderInfo{
		ID:            a.id,
		Name:          "Test " + a.id,
		Available:     true,
		Authenticated: true,
		DefaultModel:  "cached-model-1",
		Capabilities:  a.Capabilities(),
		Models:        a.models,
		CheckedAt:     &now,
	}, nil
}

func (a *probeCountingAdapter) Models(_ context.Context) ([]protocol.ModelInfo, error) {
	return a.models, nil
}

func (a *probeCountingAdapter) StartSession(_ context.Context, _ provider.SessionRequest, _ *provider.TurnControl) (provider.Session, error) {
	return nil, provider.ErrUnsupported
}

func TestServerLoadsProviderModelsCacheOnRestartWithoutProbing(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	dataDir := t.TempDir()
	models := []protocol.ModelInfo{
		{ID: "cached-model-1", ProviderID: "claude", Name: "Cached Model 1", Enabled: true},
	}

	// Boot #1: probe writes provider-models-cache.json to dataDir.
	ad1 := &probeCountingAdapter{id: "claude", models: models}
	srv1, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Registry:   provider.NewRegistry(ad1),
		SkipLock:   true,
	})
	if err != nil {
		t.Fatalf("srv1 New: %v", err)
	}
	if err := srv1.Start(ctx); err != nil {
		t.Fatalf("srv1 Start: %v", err)
	}
	cli1, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL:         srv1.URL(),
		WSURL:           srv1.WSURL(),
		Token:           srv1.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatalf("cli1 New: %v", err)
	}
	if err := cli1.Connect(ctx); err != nil {
		t.Fatalf("cli1 Connect: %v", err)
	}
	res1, err := cli1.ProviderList(ctx)
	if err != nil {
		t.Fatalf("cli1 ProviderList: %v", err)
	}
	if len(res1.Providers) != 1 || len(res1.Providers[0].Models) != 1 {
		t.Fatalf("unexpected boot 1 providers: %+v", res1.Providers)
	}
	_ = cli1.Close()
	_ = srv1.Shutdown(ctx)

	cachePath := filepath.Join(dataDir, "provider-models-cache.json")
	if _, err := os.Stat(cachePath); err != nil {
		t.Fatalf("expected daemon cache file %s to exist: %v", cachePath, err)
	}

	// Boot #2 on the same dataDir: loads provider-models-cache.json immediately and
	// serves provider.list with ZERO calls to adapter.Probe().
	ad2 := &probeCountingAdapter{id: "claude", models: models}
	srv2, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Registry:   provider.NewRegistry(ad2),
		SkipLock:   true,
	})
	if err != nil {
		t.Fatalf("srv2 New: %v", err)
	}
	if err := srv2.Start(ctx); err != nil {
		t.Fatalf("srv2 Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = srv2.Shutdown(shutCtx)
	})

	cli2, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL:         srv2.URL(),
		WSURL:           srv2.WSURL(),
		Token:           srv2.Tokens().Full,
		Scope:           protocol.ScopeFull,
		ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatalf("cli2 New: %v", err)
	}
	if err := cli2.Connect(ctx); err != nil {
		t.Fatalf("cli2 Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli2.Close() })

	res2, err := cli2.ProviderList(ctx)
	if err != nil {
		t.Fatalf("cli2 ProviderList: %v", err)
	}
	if ad2.probes.Load() != 0 {
		t.Fatalf("expected 0 live Probe() calls on cached boot, got %d", ad2.probes.Load())
	}
	if len(res2.Providers) != 1 || len(res2.Providers[0].Models) != 1 || res2.Providers[0].Models[0].ID != "cached-model-1" {
		t.Fatalf("unexpected cached boot 2 providers: %+v", res2.Providers)
	}
}

func TestServer_NewbornCaptainAutoStartFailureAutoCleansUp(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = evStream.Cancel() }()

	subDeadline := time.Now().Add(2 * time.Second)
	for srv.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Newborn Proj",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	capTh, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:      "Broken Newborn",
		ProjectID:  proj.ID,
		ProviderID: "nonexistent-provider",
		ModelID:    "nonexistent-model",
		AutoStart:  true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}

	var (
		gotNotifDelta   *protocol.NotificationItem
		gotNotifHint    bool
		gotThreadDel    bool
		collectErr      error
		eventsCollected = make(chan struct{})
	)
	go func() {
		defer close(eventsCollected)
		for !(gotNotifDelta != nil && gotNotifHint && gotThreadDel) {
			var ev protocol.RealtimeEvent
			ok, rerr := evStream.NextContext(ctx, &ev)
			if !ok {
				collectErr = rerr
				return
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaNotification && ev.Delta.Notification != nil {
				n := ev.Delta.Notification.Notification
				if n.ThreadID == capTh.ID && n.Kind == "error" {
					gotNotifDelta = &n
				}
			}
			if ev.Hint != nil {
				if ev.Hint.Table == protocol.TableNotifications && ev.Hint.Op == protocol.HintInsert && ev.Hint.Scopes.ThreadID == capTh.ID {
					gotNotifHint = true
				}
				if ev.Hint.Table == protocol.TableThreads && ev.Hint.Op == protocol.HintDelete && ev.Hint.EntityID == capTh.ID {
					gotThreadDel = true
				}
			}
		}
	}()

	select {
	case <-eventsCollected:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for auto-cleanup events: delta=%v notifHint=%v threadDel=%v", gotNotifDelta != nil, gotNotifHint, gotThreadDel)
	}
	if collectErr != nil {
		t.Fatalf("event stream error: %v", collectErr)
	}
	if gotNotifDelta == nil {
		t.Fatal("expected DeltaNotification for failed newborn captain")
	}
	if gotNotifDelta.Title != `Captain "Broken Newborn" failed to start` {
		t.Fatalf("unexpected notification title: %q", gotNotifDelta.Title)
	}
	if !strings.Contains(gotNotifDelta.Body, "nonexistent-provider") {
		t.Fatalf("expected notification body to explain provider failure, got %q", gotNotifDelta.Body)
	}

	// Dead newborn Captain must be deleted from store and CaptainList.
	if _, err := cli.ThreadGet(ctx, capTh.ID); err == nil {
		t.Fatalf("expected dead newborn captain %s to be deleted", capTh.ID)
	}
	capList, err := cli.CaptainList(ctx)
	if err != nil {
		t.Fatalf("CaptainList: %v", err)
	}
	for _, c := range capList.Captains {
		if c.ID == capTh.ID {
			t.Fatalf("expected dead newborn captain %s absent from CaptainList, got %+v", capTh.ID, capList.Captains)
		}
	}

	// Error notification must be persisted in daemon inbox.
	notifs, err := cli.SettingsNotificationList(ctx, protocol.SettingsNotifListParams{})
	if err != nil {
		t.Fatalf("SettingsNotificationList: %v", err)
	}
	foundNotif := false
	for _, n := range notifs.Notifications {
		if n.ID == gotNotifDelta.ID && n.Kind == "error" && strings.Contains(n.Body, "nonexistent-provider") {
			foundNotif = true
			break
		}
	}
	if !foundNotif {
		t.Fatalf("expected persisted error notification in inbox, got %+v", notifs.Notifications)
	}
}

func TestServer_EstablishedCaptainFailurePreservedWithLastError(t *testing.T) {
	// Not parallel: it relies on short fixed delays, which a busy machine stretches.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Established Proj",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	// 1. Established Captain (completes its AutoStart run) later hits a provider error -> MUST stay with Status=error and LastError populated.
	estCap, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:      "Established Captain",
		ProjectID:  proj.ID,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		AutoStart:  true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate established: %v", err)
	}

	// Wait for run 1 to complete cleanly.
	deadline := time.Now().Add(5 * time.Second)
	run1Done := false
	for time.Now().Before(deadline) {
		runs, rerr := srv.Store().ListRuns(ctx, estCap.ID)
		if rerr == nil && len(runs) >= 1 && runs[0].Status == protocol.RunStatusCompleted {
			run1Done = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !run1Done {
		t.Fatalf("timed out waiting for established captain %s run 1 to complete", estCap.ID)
	}

	// Trigger a second turn with a missing provider so run 2 fails.
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:   estCap.ID,
		Text:       "Run with missing provider",
		ProviderID: "missing-provider-later",
		ModelID:    "missing-model",
	}); err != nil {
		t.Fatalf("MessageSend run 2: %v", err)
	}

	deadline = time.Now().Add(5 * time.Second)
	var errCap protocol.Thread
	for time.Now().Before(deadline) {
		got, gerr := cli.ThreadGet(ctx, estCap.ID)
		if gerr == nil && got != nil && got.Status == protocol.ThreadStatusError {
			errCap = *got
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if errCap.Status != protocol.ThreadStatusError {
		t.Fatalf("expected established captain %s to reach ThreadStatusError", estCap.ID)
	}
	if !strings.Contains(errCap.LastError, "missing-provider-later") {
		t.Fatalf("expected established captain LastError to include failure reason, got %q", errCap.LastError)
	}

	// Ensure it is NOT auto-deleted even after giving background goroutines time to run.
	time.Sleep(150 * time.Millisecond)
	capList, err := cli.CaptainList(ctx)
	if err != nil {
		t.Fatalf("CaptainList: %v", err)
	}
	foundEst := false
	for _, c := range capList.Captains {
		if c.ID == estCap.ID {
			foundEst = true
			if c.Status != protocol.ThreadStatusError || !strings.Contains(c.LastError, "missing-provider-later") {
				t.Fatalf("unexpected established captain in CaptainList: %+v", c)
			}
		}
	}
	if !foundEst {
		t.Fatalf("established captain %s must NOT be auto-deleted on later error", estCap.ID)
	}

	// 2. Manual Captain (AutoStart: false) that fails on its first turn MUST also be preserved with LastError.
	manualCap, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:      "Manual Captain",
		ProjectID:  proj.ID,
		ProviderID: "manual-missing-provider",
		ModelID:    "manual-missing-model",
		AutoStart:  false,
	})
	if err != nil {
		t.Fatalf("CaptainCreate manual: %v", err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: manualCap.ID,
		Text:     "Start manually",
	}); err != nil {
		t.Fatalf("MessageSend manual: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	var manualErr protocol.Thread
	for time.Now().Before(deadline) {
		got, gerr := cli.ThreadGet(ctx, manualCap.ID)
		if gerr == nil && got != nil && got.Status == protocol.ThreadStatusError {
			manualErr = *got
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if manualErr.Status != protocol.ThreadStatusError || !strings.Contains(manualErr.LastError, "manual-missing-provider") {
		t.Fatalf("expected manual captain preserved with LastError, got %+v", manualErr)
	}
}

func TestServer_SetupProgressEventsForThreadCaptainAndClone(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv := startTestSandbox(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	repoDir := initTempGitRepo(t)
	proj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:          "ProgressProj",
		RootPath:      repoDir,
		DefaultBranch: "main",
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	evStream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = evStream.Cancel() }()

	subDeadline := time.Now().Add(2 * time.Second)
	for srv.Engine().Hub().SubscriberCount() == 0 && time.Now().Before(subDeadline) {
		time.Sleep(10 * time.Millisecond)
	}

	var (
		mu       sync.Mutex
		byLaunch = map[string][]protocol.SetupProgressDelta{}
	)
	streamCtx, streamCancel := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for {
			var ev protocol.RealtimeEvent
			ok, _ := evStream.NextContext(streamCtx, &ev)
			if !ok {
				return
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaSetupProgress && ev.Delta.SetupProgress != nil {
				sp := *ev.Delta.SetupProgress
				mu.Lock()
				byLaunch[sp.LaunchID] = append(byLaunch[sp.LaunchID], sp)
				mu.Unlock()
			}
		}
	}()

	waitForCount := func(launchID string, want int) []protocol.SetupProgressDelta {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			got := append([]protocol.SetupProgressDelta(nil), byLaunch[launchID]...)
			mu.Unlock()
			if len(got) >= want {
				return got
			}
			time.Sleep(15 * time.Millisecond)
		}
		mu.Lock()
		got := append([]protocol.SetupProgressDelta(nil), byLaunch[launchID]...)
		mu.Unlock()
		t.Fatalf("timed out waiting for %d setup progress events for %q, got %d: %+v", want, launchID, len(got), got)
		return nil
	}

	// 1. ThreadCreate with worktree emits create_worktree (running -> done) then create_thread (running -> done).
	const threadLaunch = "pending-thread-wt-1"
	if _, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:    proj.ID,
		Title:        "Worktree Progress Thread",
		WorktreeMode: "worktree",
		BaseBranch:   "main",
		LaunchID:     threadLaunch,
	}); err != nil {
		t.Fatalf("ThreadCreate worktree: %v", err)
	}
	thEvents := waitForCount(threadLaunch, 4)
	wantThread := [][2]string{
		{"create_worktree", "running"},
		{"create_worktree", "done"},
		{"create_thread", "running"},
		{"create_thread", "done"},
	}
	for i, w := range wantThread {
		if thEvents[i].Step != w[0] || thEvents[i].Phase != w[1] || thEvents[i].LaunchID != threadLaunch {
			t.Fatalf("thread progress[%d] = %+v, want step=%q phase=%q launchId=%q", i, thEvents[i], w[0], w[1], threadLaunch)
		}
	}

	// 2. CaptainCreate with worktree emits create_worktree (running -> done) then create_thread ("Starting Captain", running -> done).
	const captainLaunch = "pending-captain-wt-1"
	if _, err := cli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		ProjectID:    proj.ID,
		Title:        "Worktree Progress Captain",
		WorktreeMode: "worktree",
		Branch:       "main",
		AutoStart:    false,
		LaunchID:     captainLaunch,
	}); err != nil {
		t.Fatalf("CaptainCreate worktree: %v", err)
	}
	capEvents := waitForCount(captainLaunch, 4)
	for i, w := range wantThread {
		if capEvents[i].Step != w[0] || capEvents[i].Phase != w[1] || capEvents[i].LaunchID != captainLaunch {
			t.Fatalf("captain progress[%d] = %+v, want step=%q phase=%q launchId=%q", i, capEvents[i], w[0], w[1], captainLaunch)
		}
	}
	if capEvents[2].Label != "Starting Captain" || capEvents[3].Label != "Starting Captain" {
		t.Fatalf("expected Starting Captain label, got %+v", capEvents[2:4])
	}

	// 3. ProjectClone emits clone_repo (running -> done).
	const cloneLaunch = "pending-clone-1"
	cloneTarget := filepath.Join(t.TempDir(), "cloned-repo")
	if _, err := cli.ProjectClone(ctx, protocol.ProjectCloneParams{
		RemoteURL: repoDir,
		TargetDir: cloneTarget,
		LaunchID:  cloneLaunch,
	}); err != nil {
		t.Fatalf("ProjectClone: %v", err)
	}
	cloneEvents := waitForCount(cloneLaunch, 2)
	if cloneEvents[0].Step != "clone_repo" || cloneEvents[0].Phase != "running" ||
		cloneEvents[1].Step != "clone_repo" || cloneEvents[1].Phase != "done" {
		t.Fatalf("unexpected clone progress events: %+v", cloneEvents)
	}

	streamCancel()
	<-streamDone
}

func TestServer_NeedsYouWorkflowAndThreadNotify(t *testing.T) {
	// Not parallel: it relies on short fixed delays, which a busy machine stretches.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv := startTestServer(t)
	fullCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	proj, err := fullCli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "NeedsYouProj",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	captain := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:      "Release Captain",
		ProjectID:  proj.ID,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})

	agentCli := newAgentClient(t, srv, captain.ID)

	// 1. RequestCreate sets NeedsAttention + AttentionReason on ThreadGet and CaptainList.
	req1, err := agentCli.RequestCreate(ctx, protocol.RequestCreateParams{
		ThreadID:    captain.ID,
		Kind:        protocol.RequestKindClarify,
		Title:       "Pick deployment strategy",
		Description: "Canary rollout is recommended.",
		Questions: []protocol.ClarifyQuestion{{
			ID:         "q-1",
			Prompt:     "Pick deployment strategy",
			AllowOther: true,
			Options: []protocol.ClarifyOption{
				{ID: "canary", Label: "Canary 10% -> 100%", Recommended: true},
				{ID: "all", Label: "Roll out 100% immediately"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("RequestCreate: %v", err)
	}

	gotCap, err := fullCli.ThreadGet(ctx, captain.ID)
	if err != nil {
		t.Fatalf("ThreadGet: %v", err)
	}
	if !gotCap.NeedsAttention || gotCap.AttentionReason != "Pick deployment strategy" {
		t.Fatalf("expected NeedsAttention=true and AttentionReason='Pick deployment strategy', got %+v", gotCap)
	}
	capList, err := fullCli.CaptainList(ctx)
	if err != nil {
		t.Fatalf("CaptainList: %v", err)
	}
	foundReason := false
	for _, c := range capList.Captains {
		if c.ID == captain.ID && c.NeedsAttention && c.AttentionReason == "Pick deployment strategy" {
			foundReason = true
		}
	}
	if !foundReason {
		t.Fatalf("expected CaptainList to hydrate AttentionReason, got %+v", capList.Captains)
	}

	// 2. RequestResolve with Dismiss clears attention WITHOUT waking the thread.
	dismissed, err := fullCli.RequestResolve(ctx, protocol.RequestResolveParams{
		ID:         req1.ID,
		Resolution: protocol.RuntimeRequestResolution{Decision: "dismiss"},
	})
	if err != nil {
		t.Fatalf("RequestResolve(dismiss): %v", err)
	}
	if dismissed.Status != protocol.RequestStatusDismissed {
		t.Fatalf("expected dismissed status, got %s", dismissed.Status)
	}
	gotAfterDismiss, err := fullCli.ThreadGet(ctx, captain.ID)
	if err != nil {
		t.Fatalf("ThreadGet after dismiss: %v", err)
	}
	if gotAfterDismiss.NeedsAttention || gotAfterDismiss.AttentionReason != "" {
		t.Fatalf("expected cleared attention after dismiss, got NeedsAttention=%v AttentionReason=%q", gotAfterDismiss.NeedsAttention, gotAfterDismiss.AttentionReason)
	}
	time.Sleep(150 * time.Millisecond)
	runsAfterDismiss, err := srv.Store().ListRuns(ctx, captain.ID)
	if err != nil {
		t.Fatalf("ListRuns: %v", err)
	}
	if len(runsAfterDismiss) != 0 {
		t.Fatalf("expected dismiss NOT to wake thread, but found %d run(s)", len(runsAfterDismiss))
	}

	// 3. RequestResolve with Confirm clears attention and auto-wakes the idle thread with the structured decision.
	req2, err := agentCli.RequestCreate(ctx, protocol.RequestCreateParams{
		ThreadID:    captain.ID,
		Kind:        protocol.RequestKindClarify,
		Title:       "Choose cache backend",
		Description: "Pick between Redis and in-memory LRU.",
		Questions: []protocol.ClarifyQuestion{{
			ID:         "q-1",
			Prompt:     "Choose cache backend",
			AllowOther: true,
			Options: []protocol.ClarifyOption{
				{ID: "redis", Label: "Redis cluster", Recommended: true},
				{ID: "lru", Label: "In-memory LRU"},
			},
		}},
	})
	if err != nil {
		t.Fatalf("RequestCreate req2: %v", err)
	}
	resolved, err := fullCli.RequestResolve(ctx, protocol.RequestResolveParams{
		ID: req2.ID,
		Resolution: protocol.RuntimeRequestResolution{
			Decision: "submit",
			Answers:  map[string][]string{"q-1": {"redis"}},
			Note:     "Enable TLS",
		},
	})
	if err != nil {
		t.Fatalf("RequestResolve(submit): %v", err)
	}
	if resolved.Status != protocol.RequestStatusResolved {
		t.Fatalf("expected resolved status, got %s", resolved.Status)
	}

	// Wait for the async auto-wake message & completed run on the Captain thread.
	deadline := time.Now().Add(5 * time.Second)
	var wakeMsg string
	runDone := false
	for time.Now().Before(deadline) {
		msgs, merr := fullCli.MessageList(ctx, protocol.MessageListParams{ThreadID: captain.ID, Limit: 20})
		if merr == nil && msgs != nil {
			for _, m := range msgs.Messages {
				if m.Role == protocol.RoleUser && strings.Contains(m.Text, `Decision for "Choose cache backend":`) {
					wakeMsg = m.Text
				}
			}
		}
		runs, rerr := srv.Store().ListRuns(ctx, captain.ID)
		if rerr == nil && len(runs) >= 1 && runs[0].Status == protocol.RunStatusCompleted {
			runDone = true
		}
		if wakeMsg != "" && runDone {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if wakeMsg == "" {
		t.Fatalf("expected auto-wake user decision message on Captain thread")
	}
	if !strings.Contains(wakeMsg, "- Redis cluster") || !strings.Contains(wakeMsg, "- Note: Enable TLS") {
		t.Fatalf("unexpected formatted decision message:\n%s", wakeMsg)
	}
	if !runDone {
		t.Fatalf("expected auto-wake run to complete on Captain thread")
	}
	gotAfterConfirm, err := fullCli.ThreadGet(ctx, captain.ID)
	if err != nil {
		t.Fatalf("ThreadGet after confirm: %v", err)
	}
	if gotAfterConfirm.NeedsAttention || gotAfterConfirm.AttentionReason != "" {
		t.Fatalf("expected attention cleared after confirm, got NeedsAttention=%v AttentionReason=%q", gotAfterConfirm.NeedsAttention, gotAfterConfirm.AttentionReason)
	}

	// 4. MethodThreadNotify (via agent-scoped client) creates a TurnItemKindNotification item.
	crew, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:          "Backend Worker",
		ProjectID:      proj.ID,
		ParentThreadID: captain.ID,
		CaptainID:      captain.ID,
		Kind:           protocol.ThreadKindSubagent,
	})
	if err != nil {
		t.Fatalf("ThreadCreate crew: %v", err)
	}
	notifyRes, err := newAgentClient(t, srv, crew.ID).ThreadNotify(ctx, protocol.ThreadNotifyParams{
		ThreadID:     captain.ID,
		FromThreadID: crew.ID,
		FromTitle:    crew.Title,
		State:        "final",
		Status:       "completed",
		Summary:      "API endpoints implemented and passing race tests.",
		Delivery:     "auto",
	})
	if err != nil {
		t.Fatalf("ThreadNotify: %v", err)
	}
	if notifyRes.Item.Kind != protocol.TurnItemKindNotification {
		t.Fatalf("expected TurnItemKindNotification, got %q", notifyRes.Item.Kind)
	}
	if notifyRes.Item.SubThreadID != crew.ID || !strings.Contains(notifyRes.Item.OutputPreview, "API endpoints implemented") {
		t.Fatalf("unexpected notification TurnItem: %+v", notifyRes.Item)
	}
	msgs, err := fullCli.MessageList(ctx, protocol.MessageListParams{ThreadID: captain.ID, Limit: 50})
	if err != nil {
		t.Fatalf("MessageList after ThreadNotify: %v", err)
	}
	foundItem := false
	for _, it := range msgs.TurnItems {
		if it.ID == notifyRes.Item.ID && it.Kind == protocol.TurnItemKindNotification {
			foundItem = true
		}
	}
	if !foundItem {
		t.Fatalf("expected notification item %q in MessageList.TurnItems, got %+v", notifyRes.Item.ID, msgs.TurnItems)
	}
}

func TestServer_AddProjectRPCs(t *testing.T) {
	ctx := context.Background()

	// Isolate HOME so ~/Projects, quickRoots, and default findCheckouts roots are deterministic.
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	projectsRoot := filepath.Join(fakeHome, "Projects")
	if err := os.MkdirAll(projectsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	cloneRoot := filepath.Join(fakeHome, "CustomClones")
	if err := os.MkdirAll(cloneRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// Create a real git repo inside ~/Projects/alpha-repo with origin remote + Go/Docker stack.
	alphaDir := filepath.Join(projectsRoot, "alpha-repo")
	if err := os.MkdirAll(alphaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Nova Test",
			"GIT_AUTHOR_EMAIL=test@nova.local",
			"GIT_COMMITTER_NAME=Nova Test",
			"GIT_COMMITTER_EMAIL=test@nova.local",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
		}
	}
	runGit(alphaDir, "init", "-b", "main")
	runGit(alphaDir, "remote", "add", "origin", "git@github.com:acme/alpha-repo.git")
	if err := os.WriteFile(filepath.Join(alphaDir, "go.mod"), []byte("module alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alphaDir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(alphaDir, "add", ".")
	runGit(alphaDir, "commit", "-m", "initial")

	// Non-git folder + hidden folder + plain file under ~/Projects.
	betaDir := filepath.Join(projectsRoot, "Beta-App")
	if err := os.MkdirAll(betaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(betaDir, "package.json"), []byte(`{"name":"beta"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(betaDir, "pyproject.toml"), []byte("[project]\nname='beta'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hiddenDir := filepath.Join(projectsRoot, ".secret-dir")
	if err := os.MkdirAll(hiddenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectsRoot, "notes.txt"), []byte("not a dir\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Fake `gh` CLI for project.searchGitHub.
	fakeGH := filepath.Join(t.TempDir(), "gh-fake")
	ghScript := `#!/bin/sh
if [ "$1" = "api" ] && [ "$2" = "user" ]; then
  echo "acme-dev"
  exit 0
fi
if [ "$1" = "api" ]; then
  echo '[{"full_name":"acme/alpha-repo","name":"alpha-repo","owner":{"login":"acme"},"description":"Alpha","html_url":"https://github.com/acme/alpha-repo","clone_url":"https://github.com/acme/alpha-repo.git","ssh_url":"git@github.com:acme/alpha-repo.git","default_branch":"main","language":"Go","private":true,"stargazers_count":12,"pushed_at":"2026-12-02T00:00:00Z"}]'
  exit 0
fi
if [ "$1" = "repo" ] && [ "$2" = "view" ] && [ "$3" = "acme/demo" ]; then
  echo '{"nameWithOwner":"acme/demo","name":"demo","owner":{"login":"acme"},"description":"Demo repo","url":"https://github.com/acme/demo","sshUrl":"git@github.com:acme/demo.git","defaultBranchRef":{"name":"main"},"primaryLanguage":{"name":"Go"},"stargazerCount":5,"pushedAt":"2026-12-02T00:00:00Z"}'
  exit 0
fi
if [ "$1" = "search" ] && [ "$2" = "repos" ]; then
  echo '[{"fullName":"acme/demo","name":"demo","owner":{"login":"acme"},"description":"Demo search","url":"https://github.com/acme/demo","defaultBranch":"main","language":"Go","stargazersCount":5,"updatedAt":"2026-12-01T00:00:00Z"}]'
  exit 0
fi
echo "unexpected gh args: $*" >&2
exit 2
`
	testscript.Write(t, fakeGH, ghScript)

	// Wrapper `git` binary that intercepts `clone -- https://github.com/acme/demo.git <dst>`
	// and redirects it to our local alphaDir repo while delegating all other git calls directly.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("LookPath git: %v", err)
	}
	cloneArgLog := filepath.Join(t.TempDir(), "clone-url.log")
	wrapperGit := filepath.Join(t.TempDir(), "git-wrap")
	gitScript := `#!/bin/sh
if [ "$1" = "clone" ]; then
  for a in "$@"; do
    if [ "$a" = "https://github.com/acme/demo.git" ]; then
      printf '%s\n' "$a" > "` + cloneArgLog + `"
      shift
      # Replace the normalized GitHub URL with our local repo path.
      newargs=""
      exec "` + realGit + `" clone "` + alphaDir + `" "$3"
    fi
  done
fi
exec "` + realGit + `" "$@"
`
	testscript.Write(t, wrapperGit, gitScript)

	gitRunner := git.NewRunner(git.WithGitBinary(wrapperGit))
	pullsClient := git.NewPullsClient(gitRunner, git.WithGHBinary(fakeGH))
	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
		Git:        gitRunner,
		Pulls:      pullsClient,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Configure prefs.CloneFolder so quickRoots includes it.
	if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"cloneFolder":"~/CustomClones"}`)}); err != nil {
		t.Fatalf("SettingsUpdate cloneFolder: %v", err)
	}

	// 1. project.searchGitHub (empty query + shorthand query).
	recentRes, err := cli.ProjectSearchGitHub(ctx, protocol.ProjectSearchGitHubParams{})
	if err != nil {
		t.Fatalf("ProjectSearchGitHub empty: %v", err)
	}
	if !recentRes.GHAvailable || !recentRes.GHAuthenticated || recentRes.Account != "acme-dev" || len(recentRes.Repos) != 1 || recentRes.Repos[0].FullName != "acme/alpha-repo" {
		t.Fatalf("unexpected recent search result: %+v", recentRes)
	}
	queryRes, err := cli.ProjectSearchGitHub(ctx, protocol.ProjectSearchGitHubParams{Query: "acme/demo", Limit: 10})
	if err != nil {
		t.Fatalf("ProjectSearchGitHub query: %v", err)
	}
	if len(queryRes.Repos) != 1 || queryRes.Account != "acme-dev" || queryRes.Repos[0].FullName != "acme/demo" || queryRes.Repos[0].Description != "Demo repo" {
		t.Fatalf("unexpected query search result: %+v", queryRes)
	}

	// 2. project.browseDirs (hidden off vs on, dirs only, git flag, quickRoots, parentPath).
	browseRes, err := cli.ProjectBrowseDirs(ctx, protocol.ProjectBrowseDirsParams{Path: "~/Projects"})
	if err != nil {
		t.Fatalf("ProjectBrowseDirs: %v", err)
	}
	if browseRes.Path != projectsRoot || browseRes.ParentPath != fakeHome || browseRes.HomePath != fakeHome {
		t.Fatalf("unexpected browse paths: %+v", browseRes)
	}
	if len(browseRes.Entries) != 2 {
		t.Fatalf("expected 2 non-hidden dirs (alpha-repo, Beta-App), got %+v", browseRes.Entries)
	}
	if browseRes.Entries[0].Name != "alpha-repo" || !browseRes.Entries[0].IsGitRepo {
		t.Fatalf("expected alpha-repo first with IsGitRepo=true, got %+v", browseRes.Entries[0])
	}
	if browseRes.Entries[1].Name != "Beta-App" || browseRes.Entries[1].IsGitRepo {
		t.Fatalf("expected Beta-App second with IsGitRepo=false, got %+v", browseRes.Entries[1])
	}
	hasCloneQuickRoot, hasProjectsQuickRoot := false, false
	for _, qr := range browseRes.QuickRoots {
		if qr == cloneRoot {
			hasCloneQuickRoot = true
		}
		if qr == projectsRoot {
			hasProjectsQuickRoot = true
		}
	}
	if !hasCloneQuickRoot || !hasProjectsQuickRoot {
		t.Fatalf("expected quickRoots to include %s and %s, got %+v", cloneRoot, projectsRoot, browseRes.QuickRoots)
	}
	browseHiddenRes, err := cli.ProjectBrowseDirs(ctx, protocol.ProjectBrowseDirsParams{Path: "~/Projects", ShowHidden: true})
	if err != nil {
		t.Fatalf("ProjectBrowseDirs showHidden: %v", err)
	}
	if len(browseHiddenRes.Entries) != 3 || browseHiddenRes.Entries[0].Name != ".secret-dir" {
		t.Fatalf("expected .secret-dir included when showHidden=true, got %+v", browseHiddenRes.Entries)
	}

	// 3. project.inspectDir (git repo, non-git dir with stack, non-existent path).
	inspectGit, err := cli.ProjectInspectDir(ctx, protocol.ProjectInspectDirParams{Path: "~/Projects/alpha-repo"})
	if err != nil {
		t.Fatalf("ProjectInspectDir git: %v", err)
	}
	if !inspectGit.Exists || !inspectGit.IsDir || !inspectGit.IsGitRepo ||
		inspectGit.SuggestedName != "alpha-repo" || inspectGit.RepoFullName != "acme/alpha-repo" ||
		inspectGit.Branch != "main" || inspectGit.DefaultBranch != "main" {
		t.Fatalf("unexpected inspectGit: %+v", inspectGit)
	}
	if strings.Join(inspectGit.DetectedStack, ",") != "Go,Docker" {
		t.Fatalf("expected DetectedStack [Go Docker], got %+v", inspectGit.DetectedStack)
	}

	inspectNonGit, err := cli.ProjectInspectDir(ctx, protocol.ProjectInspectDirParams{Path: betaDir})
	if err != nil {
		t.Fatalf("ProjectInspectDir non-git: %v", err)
	}
	if !inspectNonGit.Exists || !inspectNonGit.IsDir || inspectNonGit.IsGitRepo || inspectNonGit.SuggestedName != "Beta-App" {
		t.Fatalf("unexpected inspectNonGit: %+v", inspectNonGit)
	}
	if strings.Join(inspectNonGit.DetectedStack, ",") != "Node.js,Python" {
		t.Fatalf("expected DetectedStack [Node.js Python], got %+v", inspectNonGit.DetectedStack)
	}

	inspectMissing, err := cli.ProjectInspectDir(ctx, protocol.ProjectInspectDirParams{Path: filepath.Join(projectsRoot, "does-not-exist")})
	if err != nil {
		t.Fatalf("ProjectInspectDir missing: %v", err)
	}
	if inspectMissing.Exists || inspectMissing.IsDir || inspectMissing.IsGitRepo || inspectMissing.SuggestedName != "does-not-exist" {
		t.Fatalf("unexpected inspectMissing: %+v", inspectMissing)
	}

	// 4. project.findCheckouts with empty SearchRoots discovers repos in default roots (~/Projects).
	foundRes, err := cli.ProjectFindCheckouts(ctx, protocol.ProjectFindCheckoutsParams{})
	if err != nil {
		t.Fatalf("ProjectFindCheckouts default roots: %v", err)
	}
	foundAlpha := false
	for _, co := range foundRes.Checkouts {
		if co.RepoFullName == "acme/alpha-repo" {
			foundAlpha = true
		}
	}
	if !foundAlpha {
		t.Fatalf("expected default findCheckouts to discover acme/alpha-repo, got %+v", foundRes.Checkouts)
	}

	// 5. project.create with InitGit: true and ~ path creates dir + initializes git repo.
	createdProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Fresh App",
		RootPath: "~/Projects/fresh-app",
		InitGit:  true,
	})
	if err != nil {
		t.Fatalf("ProjectCreate with InitGit: %v", err)
	}
	expectedFreshPath := filepath.Join(projectsRoot, "fresh-app")
	if createdProj.RootPath != expectedFreshPath || createdProj.DefaultBranch != "main" {
		t.Fatalf("unexpected created project: %+v", createdProj)
	}
	if _, err := os.Stat(filepath.Join(expectedFreshPath, ".git")); err != nil {
		t.Fatalf("expected .git directory to be created in %s: %v", expectedFreshPath, err)
	}

	// 6. project.clone with BaseDir + owner/repo shorthand + non-empty collision error.
	cloneBase := filepath.Join(t.TempDir(), "my-clones")
	cloneRes, err := cli.ProjectClone(ctx, protocol.ProjectCloneParams{
		RemoteURL: "acme/demo",
		BaseDir:   cloneBase,
	})
	if err != nil {
		t.Fatalf("ProjectClone shorthand with BaseDir: %v", err)
	}
	expectedClonePath := filepath.Join(cloneBase, "demo")
	if cloneRes.Path != expectedClonePath {
		t.Fatalf("clone path = %q, want %q", cloneRes.Path, expectedClonePath)
	}
	loggedURL, err := os.ReadFile(cloneArgLog)
	if err != nil || strings.TrimSpace(string(loggedURL)) != "https://github.com/acme/demo.git" {
		t.Fatalf("expected normalized clone URL https://github.com/acme/demo.git, got %q (err=%v)", string(loggedURL), err)
	}

	// Re-cloning into the same non-empty destination returns a clear collision RPC error.
	_, err = cli.ProjectClone(ctx, protocol.ProjectCloneParams{
		RemoteURL: "acme/demo",
		BaseDir:   cloneBase,
	})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || !strings.Contains(rpcErr.Message, "already exists — choose another folder or link it directly") {
		t.Fatalf("expected clear collision RPCError, got %v", err)
	}

	// 7. Regression (BUG-1): creating a project from a committed local git repo with an origin
	// remote preserves RepoIdentity ("root:<sha>") AND persists Repos[0] with RemoteURL + RepoFullName.
	alphaProj, err := cli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "alpha-repo",
		RootPath: alphaDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate committed local git repo: %v", err)
	}
	if !strings.HasPrefix(alphaProj.RepoIdentity, "root:") {
		t.Fatalf("expected RepoIdentity root:<sha>, got %q", alphaProj.RepoIdentity)
	}
	if len(alphaProj.Repos) != 1 {
		t.Fatalf("expected 1 persisted ProjectRepo on create, got %+v", alphaProj.Repos)
	}
	if alphaProj.Repos[0].RemoteURL != "git@github.com:acme/alpha-repo.git" || alphaProj.Repos[0].RepoFullName != "acme/alpha-repo" {
		t.Fatalf("unexpected ProjectRepo metadata: %+v", alphaProj.Repos[0])
	}
	fetchedAlpha, err := cli.ProjectGet(ctx, alphaProj.ID)
	if err != nil {
		t.Fatalf("ProjectGet committed local git repo: %v", err)
	}
	if len(fetchedAlpha.Repos) != 1 || fetchedAlpha.Repos[0].RemoteURL != "git@github.com:acme/alpha-repo.git" || fetchedAlpha.Repos[0].RepoFullName != "acme/alpha-repo" {
		t.Fatalf("expected persisted ProjectRepo on ProjectGet, got %+v", fetchedAlpha.Repos)
	}
}

func TestServer_ProjectInspectDirSetupAutoDetection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	writeFiles := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
				t.Fatalf("write %s: %v", name, err)
			}
		}
		return dir
	}

	cases := []struct {
		name        string
		files       map[string]string
		wantInstall string
		wantRun     string
		wantNote    string
	}{
		{
			name: "pnpm with dev script",
			files: map[string]string{
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
				"package.json":   `{"name":"web","scripts":{"dev":"vite","start":"vite preview","test":"vitest"}}`,
			},
			wantInstall: "pnpm install --frozen-lockfile || pnpm install",
			wantRun:     "pnpm run dev",
			wantNote:    "Detected pnpm",
		},
		{
			name: "npm with start script and env example tip",
			files: map[string]string{
				"package-lock.json": `{"lockfileVersion":3}`,
				"package.json":      `{"name":"api","scripts":{"start":"node server.js","test":"jest"}}`,
				".env.example":      "PORT=3000\n",
			},
			wantInstall: "npm ci || npm install",
			wantRun:     "npm run start",
			wantNote:    "Detected npm · Tip: .env.example found",
		},
		{
			name: "npm with env already present omits tip",
			files: map[string]string{
				"package-lock.json": `{"lockfileVersion":3}`,
				"package.json":      `{"name":"api","scripts":{"test":"jest"}}`,
				".env.example":      "PORT=3000\n",
				".env":              "PORT=3000\n",
			},
			wantInstall: "npm ci || npm install",
			wantRun:     "npm test",
			wantNote:    "Detected npm",
		},
		{
			name: "yarn with test script",
			files: map[string]string{
				"yarn.lock":    "# yarn lockfile v1\n",
				"package.json": `{"name":"ui","scripts":{"test":"vitest"}}`,
			},
			wantInstall: "yarn install",
			wantRun:     "yarn test",
			wantNote:    "Detected Yarn",
		},
		{
			name: "bun lockfile",
			files: map[string]string{
				"bun.lock":     "{}\n",
				"package.json": `{"name":"bun-app","scripts":{"dev":"bun run index.ts"}}`,
			},
			wantInstall: "bun install",
			wantRun:     "bun run dev",
			wantNote:    "Detected Bun",
		},
		{
			name: "node package.json without lockfile",
			files: map[string]string{
				"package.json": `{"name":"plain-node"}`,
			},
			wantInstall: "npm install",
			wantRun:     "",
			wantNote:    "Detected Node.js",
		},
		{
			name: "go module",
			files: map[string]string{
				"go.mod": "module example.com/app\n\ngo 1.24\n",
			},
			wantInstall: "go mod download",
			wantRun:     "go test ./...",
			wantNote:    "Detected Go module",
		},
		{
			name: "rust cargo",
			files: map[string]string{
				"Cargo.toml": "[package]\nname = \"demo\"\nversion = \"0.1.0\"\n",
			},
			wantInstall: "cargo fetch",
			wantRun:     "cargo test",
			wantNote:    "Detected Cargo / Rust",
		},
		{
			name: "python uv lock",
			files: map[string]string{
				"uv.lock":        "version = 1\n",
				"pyproject.toml": "[project]\nname = \"pyapp\"\n",
			},
			wantInstall: "uv sync",
			wantRun:     "",
			wantNote:    "Detected uv / Python",
		},
		{
			name: "python pyproject",
			files: map[string]string{
				"pyproject.toml": "[project]\nname = \"pyapp\"\n",
			},
			wantInstall: "pip install -e .",
			wantRun:     "",
			wantNote:    "Detected Python project",
		},
		{
			name: "python requirements",
			files: map[string]string{
				"requirements.txt": "fastapi==0.115.0\n",
			},
			wantInstall: "pip install -r requirements.txt",
			wantRun:     "",
			wantNote:    "Detected Python requirements",
		},
		{
			name: "ruby bundler",
			files: map[string]string{
				"Gemfile": "source 'https://rubygems.org'\n",
			},
			wantInstall: "bundle install",
			wantRun:     "",
			wantNote:    "Detected Ruby Bundler",
		},
		{
			name: "multi-stack pnpm plus go",
			files: map[string]string{
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
				"package.json":   `{"name":"fullstack","scripts":{"dev":"next dev"}}`,
				"go.mod":         "module example.com/fullstack\n",
			},
			wantInstall: "(pnpm install --frozen-lockfile || pnpm install) && go mod download",
			wantRun:     "pnpm run dev",
			wantNote:    "Detected pnpm + Go",
		},
		{
			name: "oversized package.json bounded read",
			files: map[string]string{
				"package.json": `{"name":"big","scripts":{"dev":"vite"},"pad":"` + strings.Repeat("x", 40*1024) + `"}`,
			},
			wantInstall: "npm install",
			wantRun:     "",
			wantNote:    "Detected Node.js",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeFiles(t, tc.files)
			res, err := cli.ProjectInspectDir(ctx, protocol.ProjectInspectDirParams{Path: dir})
			if err != nil {
				t.Fatalf("ProjectInspectDir(%s): %v", tc.name, err)
			}
			if res.SuggestedInstallScript != tc.wantInstall {
				t.Errorf("SuggestedInstallScript = %q, want %q", res.SuggestedInstallScript, tc.wantInstall)
			}
			if res.SuggestedRunScript != tc.wantRun {
				t.Errorf("SuggestedRunScript = %q, want %q", res.SuggestedRunScript, tc.wantRun)
			}
			if res.SuggestedSetupNote != tc.wantNote {
				t.Errorf("SuggestedSetupNote = %q, want %q", res.SuggestedSetupNote, tc.wantNote)
			}
		})
	}
}

func TestServer_PromptSuggestionRPCAndSettingsToggle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mock := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks:       []string{"Implemented endpoint."},
			PromptSuggestion: "Run go test ./internal/daemon/server/...",
		},
		provider.MockTurnScript{
			TextChunks:       []string{"Added edge case."},
			PromptSuggestion: "Open a PR for review",
		},
	)

	srv, err := server.New(server.Config{
		DataDir:    t.TempDir(),
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		Registry:   provider.NewRegistry(mock),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})

	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer func() { _ = stream.Cancel() }()

	var (
		evMu   sync.Mutex
		deltas []protocol.PromptSuggestionDelta
	)
	streamCtx, streamCancel := context.WithCancel(ctx)
	streamDone := make(chan struct{})
	t.Cleanup(func() {
		streamCancel()
		<-streamDone
	})
	go func() {
		defer close(streamDone)
		for {
			var ev protocol.RealtimeEvent
			ok, _ := stream.NextContext(streamCtx, &ev)
			if !ok {
				return
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaPromptSuggestion && ev.Delta.PromptSuggestion != nil {
				evMu.Lock()
				deltas = append(deltas, *ev.Delta.PromptSuggestion)
				evMu.Unlock()
			}
		}
	}()

	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:      "Prompt Suggestion RPC Test",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	// Initially empty.
	emptyRes, err := cli.ThreadPromptSuggestion(ctx, th.ID)
	if err != nil {
		t.Fatalf("ThreadPromptSuggestion initial: %v", err)
	}
	if emptyRes.Suggestion != nil {
		t.Fatalf("expected nil initial suggestion, got %+v", emptyRes.Suggestion)
	}

	// Turn 1 produces a suggestion via DeltaPromptSuggestion and thread.promptSuggestion RPC.
	sendRes, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Build the endpoint",
	})
	if err != nil {
		t.Fatalf("MessageSend 1: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	var gotRes *protocol.ThreadPromptSuggestionResult
	for time.Now().Before(deadline) {
		r, rerr := cli.ThreadPromptSuggestion(ctx, th.ID)
		if rerr == nil && r.Suggestion != nil && r.Suggestion.Text == "Run go test ./internal/daemon/server/..." {
			gotRes = r
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if gotRes == nil || gotRes.Suggestion == nil {
		t.Fatalf("timed out waiting for thread.promptSuggestion RPC result")
	}
	if gotRes.Suggestion.ThreadID != th.ID || gotRes.Suggestion.RunID != sendRes.Run.ID {
		t.Fatalf("unexpected suggestion metadata: %+v (want thread=%s run=%s)", gotRes.Suggestion, th.ID, sendRes.Run.ID)
	}

	// Live settings toggle off clears cache, emits empty delta, and pauses live session.
	prefsOff, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"promptSuggestions":false}`),
	})
	if err != nil {
		t.Fatalf("SettingsUpdate off: %v", err)
	}
	if prefsOff.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestionsEnabled() == false after settings.update")
	}
	afterOff, err := cli.ThreadPromptSuggestion(ctx, th.ID)
	if err != nil {
		t.Fatalf("ThreadPromptSuggestion after off: %v", err)
	}
	if afterOff.Suggestion != nil {
		t.Fatalf("expected nil suggestion after disabling promptSuggestions, got %+v", afterOff.Suggestion)
	}
	for _, s := range mock.Sessions() {
		if s.Request().ThreadID == th.ID && s.PromptSuggestionsEnabled() {
			t.Fatalf("expected live mock session paused after settings.update(false)")
		}
	}

	// Re-enable live and verify Turn 2 produces a new suggestion.
	prefsOn, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{
		Patch: json.RawMessage(`{"promptSuggestions":true}`),
	})
	if err != nil {
		t.Fatalf("SettingsUpdate on: %v", err)
	}
	if !prefsOn.PromptSuggestionsEnabled() {
		t.Fatalf("expected PromptSuggestionsEnabled() == true after re-enable")
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Handle edge case",
	}); err != nil {
		t.Fatalf("MessageSend 2: %v", err)
	}
	deadline = time.Now().Add(4 * time.Second)
	gotTurn2 := false
	for time.Now().Before(deadline) {
		r, rerr := cli.ThreadPromptSuggestion(ctx, th.ID)
		if rerr == nil && r.Suggestion != nil && r.Suggestion.Text == "Open a PR for review" {
			gotTurn2 = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !gotTurn2 {
		t.Fatalf("expected Turn 2 prompt suggestion after re-enabling setting")
	}

	evMu.Lock()
	seenClear := false
	for _, d := range deltas {
		if d.ThreadID == th.ID && d.Text == "" {
			seenClear = true
			break
		}
	}
	evMu.Unlock()
	if !seenClear {
		t.Fatalf("expected at least one clearing DeltaPromptSuggestion event, got %+v", deltas)
	}
}

func TestServer_CaptainCreateAndPromoteAutoCreateDriveVolume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	srv := startTestSandbox(t)
	fullCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentCli := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	proj, err := fullCli.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Drive Proj",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	// 1. Creating a Captain automatically creates a DriveScopeCaptain volume and references it in the bootstrap prompt.
	capTh, err := fullCli.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:      "Release Captain",
		ProjectID:  proj.ID,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		AutoStart:  true,
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}

	volsRes, err := fullCli.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
		Scope:   protocol.DriveScopeCaptain,
		ScopeID: capTh.ID,
	})
	if err != nil {
		t.Fatalf("DriveVolumeList: %v", err)
	}
	if len(volsRes.Volumes) != 1 {
		t.Fatalf("expected 1 auto-created Captain Drive volume, got %+v", volsRes.Volumes)
	}
	capVol := volsRes.Volumes[0]
	if capVol.Scope != protocol.DriveScopeCaptain || capVol.ScopeID != capTh.ID || capVol.Name != "Release Captain Drive" {
		t.Fatalf("unexpected auto-created Captain Drive volume: %+v", capVol)
	}

	// Verify AutoStart bootstrap prompt retains the Nova Captain prefix and includes the exact Drive volume ID.
	deadline := time.Now().Add(5 * time.Second)
	var msgs protocol.MessageListResult
	for time.Now().Before(deadline) {
		res, merr := fullCli.MessageList(ctx, protocol.MessageListParams{ThreadID: capTh.ID})
		if merr == nil && res != nil && len(res.Messages) > 0 {
			msgs = *res
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(msgs.Messages) == 0 {
		t.Fatalf("expected AutoStart onboarding message for captain %s", capTh.ID)
	}
	if !strings.HasPrefix(msgs.Messages[0].Text, "You have been launched as a Nova Captain") {
		t.Fatalf("expected bootstrap prompt prefix, got %q", msgs.Messages[0].Text)
	}
	if !strings.Contains(msgs.Messages[0].Text, capVol.ID) {
		t.Fatalf("expected bootstrap prompt to include Drive volume ID %q, got %q", capVol.ID, msgs.Messages[0].Text)
	}

	// 2. Promoting an existing thread to Captain also ensures a DriveScopeCaptain volume exists.
	normalTh, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:     "Infra Lead",
		ProjectID: proj.ID,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	promoted, err := fullCli.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{
		ThreadID: normalTh.ID,
	})
	if err != nil {
		t.Fatalf("CaptainPromoteThread: %v", err)
	}
	promotedVols, err := fullCli.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
		Scope:   protocol.DriveScopeCaptain,
		ScopeID: promoted.ID,
	})
	if err != nil {
		t.Fatalf("DriveVolumeList promoted: %v", err)
	}
	if len(promotedVols.Volumes) != 1 {
		t.Fatalf("expected 1 auto-created Drive volume for promoted captain, got %+v", promotedVols.Volumes)
	}
	if promotedVols.Volumes[0].Name != "Infra Lead Drive" {
		t.Fatalf("unexpected promoted Captain Drive name: %q", promotedVols.Volumes[0].Name)
	}

	// 3. Agent-scoped token is allowed to invoke drive.volumeCreate.
	agentVol, err := agentCli.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeThread,
		ScopeID: normalTh.ID,
		Name:    "Agent Created Drive",
	})
	if err != nil {
		t.Fatalf("agent DriveVolumeCreate should be allowed: %v", err)
	}
	if agentVol.ID == "" || agentVol.Name != "Agent Created Drive" {
		t.Fatalf("unexpected agent-created Drive volume: %+v", agentVol)
	}
}

func TestAttachmentDownloadSecurityHeaders(t *testing.T) {
	t.Parallel()
	srv := startTestServer(t)
	token := srv.Tokens().Full

	upload := func(filename, contentType string, content []byte) protocol.Attachment {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+filename+`"`)
		hdr.Set("Content-Type", contentType)
		part, err := mw.CreatePart(hdr)
		if err != nil {
			t.Fatalf("CreatePart(%s): %v", filename, err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatalf("Write(%s): %v", filename, err)
		}
		if err := mw.Close(); err != nil {
			t.Fatalf("Close multipart(%s): %v", filename, err)
		}

		req, err := http.NewRequest(http.MethodPost, srv.URL()+"/api/attachments", &buf)
		if err != nil {
			t.Fatalf("NewRequest upload(%s): %v", filename, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", mw.FormDataContentType())

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /api/attachments(%s): %v", filename, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("POST /api/attachments(%s) status = %d, body = %s", filename, resp.StatusCode, string(body))
		}
		var att protocol.Attachment
		if err := json.NewDecoder(resp.Body).Decode(&att); err != nil {
			t.Fatalf("decode attachment(%s): %v", filename, err)
		}
		return att
	}

	cases := []struct {
		filename       string
		contentType    string
		content        []byte
		wantDispPrefix string
	}{
		{
			filename:       "pixel.png",
			contentType:    "image/png",
			content:        []byte("\x89PNG\r\n\x1a\n"),
			wantDispPrefix: "inline",
		},
		{
			filename:       "evil.html",
			contentType:    "text/html; charset=utf-8",
			content:        []byte("<html><script>alert(1)</script></html>"),
			wantDispPrefix: "attachment",
		},
		{
			filename:       "vector.svg",
			contentType:    "image/svg+xml",
			content:        []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`),
			wantDispPrefix: "attachment",
		},
	}

	for _, tc := range cases {
		att := upload(tc.filename, tc.contentType, tc.content)
		req, err := http.NewRequest(http.MethodGet, srv.URL()+att.URL, nil)
		if err != nil {
			t.Fatalf("NewRequest download(%s): %v", tc.filename, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", att.URL, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s download status = %d, want 200", tc.filename, resp.StatusCode)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s X-Content-Type-Options = %q, want nosniff", tc.filename, got)
		}
		if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'none'; sandbox" {
			t.Fatalf("%s Content-Security-Policy = %q, want \"default-src 'none'; sandbox\"", tc.filename, got)
		}
		if got := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(got, tc.wantDispPrefix) {
			t.Fatalf("%s Content-Disposition = %q, want prefix %q", tc.filename, got, tc.wantDispPrefix)
		}
	}
}

func TestScopeAgentSearchCannotReadDataDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	parentDir := t.TempDir()
	dataDir := filepath.Join(parentDir, "nova-data")
	siblingDir := filepath.Join(parentDir, "project")
	if err := os.MkdirAll(siblingDir, 0o755); err != nil {
		t.Fatal(err)
	}

	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		BuildID:    "test-build-1",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	})

	const (
		dataDirSentinel = "NOVA_TEST_DATADIR_SENTINEL_ONLY"
		sharedSentinel  = "NOVA_TEST_PARENT_SEARCH_SHARED"
	)
	if err := os.WriteFile(filepath.Join(dataDir, "dummy-sentinel.txt"), []byte(dataDirSentinel+"\n"+sharedSentinel+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siblingDir, "app.txt"), []byte(sharedSentinel+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// The agent's workspace is the folder around the data directory.
	fullCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := fullCli.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Around", RootPath: parentDir})
	if err != nil {
		t.Fatal(err)
	}
	own, err := fullCli.ThreadCreate(ctx, protocol.ThreadCreateParams{ProjectID: proj.ID, Title: "Around", WorktreeMode: "checkout"})
	if err != nil {
		t.Fatal(err)
	}
	agentCli := newAgentClient(t, srv, own.ID)

	assertForbidden := func(op string, err error) {
		t.Helper()
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
			t.Fatalf("%s: expected ErrCodeForbidden, got %v", op, err)
		}
	}

	_, err = agentCli.SearchFiles(ctx, protocol.SearchFilesParams{
		RootPath: dataDir,
		Query:    "dummy-sentinel",
	})
	assertForbidden("SearchFiles(dataDir)", err)

	_, err = agentCli.SearchContent(ctx, protocol.SearchContentParams{
		RootPath: dataDir,
		Query:    dataDirSentinel,
	})
	assertForbidden("SearchContent(dataDir)", err)

	parentFiles, err := agentCli.SearchFiles(ctx, protocol.SearchFilesParams{
		RootPath: parentDir,
		Query:    "dummy-sentinel",
	})
	if err != nil {
		t.Fatalf("SearchFiles(parentDir): %v", err)
	}
	if len(parentFiles.Files) != 0 {
		t.Fatalf("SearchFiles(parentDir) leaked dataDir files: %+v", parentFiles.Files)
	}

	parentContent, err := agentCli.SearchContent(ctx, protocol.SearchContentParams{
		RootPath: parentDir,
		Query:    dataDirSentinel,
		Globs:    []string{"**/*", "nova-data/**"},
	})
	if err != nil {
		t.Fatalf("SearchContent(parentDir, dataDirSentinel): %v", err)
	}
	if len(parentContent.Matches) != 0 {
		t.Fatalf("SearchContent(parentDir) leaked dataDir content: %+v", parentContent.Matches)
	}

	siblingContent, err := agentCli.SearchContent(ctx, protocol.SearchContentParams{
		RootPath: parentDir,
		Query:    sharedSentinel,
	})
	if err != nil {
		t.Fatalf("SearchContent(parentDir, sharedSentinel): %v", err)
	}
	if len(siblingContent.Matches) != 1 || siblingContent.Matches[0].Path != "project/app.txt" {
		t.Fatalf("expected only project/app.txt match, got %+v", siblingContent.Matches)
	}
}

func TestScopeAgentCannotEscalatePermissionModeOrEscapeWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		BuildID:    "test-build-1",
		Registry:   provider.NewRegistry(provider.NewMockAdapter()),
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	})

	assertForbidden := func(label string, err error) {
		t.Helper()
		var rpcErr *protocol.RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeForbidden {
			t.Fatalf("%s: expected ErrCodeForbidden, got %v", label, err)
		}
	}

	fullClient := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentClient := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	projRoot := initTempGitRepo(t)
	outsideDir := t.TempDir()
	escapeLink := filepath.Join(projRoot, "escape-link")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Ceiling Project",
		RootPath: projRoot,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	parent, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		Title:          "Supervised Parent",
		PermissionMode: protocol.PermissionSupervised,
		WorktreeMode:   "checkout",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(parent): %v", err)
	}

	captain := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		ProjectID:      proj.ID,
		Title:          "Full Access Captain",
		PermissionMode: protocol.PermissionFullAccess,
		WorktreeMode:   "checkout",
	})

	_, err = agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Title:          "Escalated Child",
		PermissionMode: protocol.PermissionFullAccess,
	})
	assertForbidden("ThreadCreate(full_access under supervised parent)", err)

	_, err = agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		Title:          "Escalated Unparented",
		PermissionMode: protocol.PermissionFullAccess,
	})
	assertForbidden("ThreadCreate(full_access unparented)", err)

	_, err = agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: "thr_nonexistent",
		Title:          "Missing Parent",
		PermissionMode: protocol.PermissionSupervised,
	})
	assertForbidden("ThreadCreate(missing parent)", err)

	child, err := agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Title:          "Supervised Child",
		PermissionMode: protocol.PermissionSupervised,
		WorktreePath:   projRoot,
	})
	if err != nil {
		t.Fatalf("ThreadCreate(supervised under supervised parent): %v", err)
	}
	if child.PermissionMode != protocol.PermissionSupervised {
		t.Fatalf("child permissionMode = %q, want %q", child.PermissionMode, protocol.PermissionSupervised)
	}

	unparented, err := agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID: proj.ID,
		Title:     "Default Supervised Unparented",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(default unparented): %v", err)
	}
	if unparented.PermissionMode != protocol.PermissionSupervised {
		t.Fatalf("unparented default permissionMode = %q, want %q", unparented.PermissionMode, protocol.PermissionSupervised)
	}

	crew, err := newAgentClient(t, srv, captain.ID).ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		CaptainID:      captain.ID,
		Title:          "Captain Full Access Crew",
		PermissionMode: protocol.PermissionFullAccess,
	})
	if err != nil {
		t.Fatalf("ThreadCreate(full_access under full_access captain): %v", err)
	}
	if crew.PermissionMode != protocol.PermissionFullAccess {
		t.Fatalf("crew permissionMode = %q, want %q", crew.PermissionMode, protocol.PermissionFullAccess)
	}

	fullMode := protocol.PermissionFullAccess
	_, err = agentClient.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:             child.ID,
		PermissionMode: &fullMode,
	})
	assertForbidden("ThreadUpdate(escalate to full_access)", err)

	_, err = agentClient.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:           child.ID,
		WorktreePath: &dataDir,
	})
	assertForbidden("ThreadUpdate(worktreePath=dataDir)", err)

	_, err = agentClient.ThreadUpdate(ctx, protocol.ThreadUpdateParams{
		ID:           child.ID,
		WorktreePath: &outsideDir,
	})
	assertForbidden("ThreadUpdate(worktreePath=outsideDir)", err)

	_, err = agentClient.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID:       child.ID,
		Text:           "attempt escalation",
		PermissionMode: protocol.PermissionFullAccess,
	})
	assertForbidden("MessageSend(full_access on supervised thread)", err)

	_, err = agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Title:          "DataDir Escape",
		WorktreePath:   dataDir,
	})
	assertForbidden("ThreadCreate(worktreePath=dataDir)", err)

	_, err = agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Title:          "Unregistered Dir Escape",
		WorktreePath:   outsideDir,
	})
	assertForbidden("ThreadCreate(worktreePath=outsideDir)", err)

	_, err = agentClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Title:          "Symlink Escape",
		WorktreePath:   escapeLink,
	})
	assertForbidden("ThreadCreate(worktreePath=symlink escape)", err)

	_, err = agentClient.CaptainCreate(ctx, protocol.CaptainCreateParams{
		ProjectID:      proj.ID,
		Title:          "Agent Escalated Captain",
		PermissionMode: protocol.PermissionFullAccess,
	})
	assertForbidden("CaptainCreate(full_access by agent)", err)

	_, err = agentClient.CaptainCreate(ctx, protocol.CaptainCreateParams{
		ProjectID:    proj.ID,
		Title:        "Agent Escaped Captain",
		WorktreePath: outsideDir,
	})
	assertForbidden("CaptainCreate(worktreePath=outsideDir by agent)", err)
}

func TestServerShutdownConcurrentWithRequestResolveAndCaptainCreate(t *testing.T) {
	t.Parallel()
	for iter := 0; iter < 12; iter++ {
		ctx := context.Background()
		srv, err := server.New(server.Config{
			SandboxGitHub: captaintest.InSandbox(t),
			DataDir:       t.TempDir(),
			ListenAddr:    "127.0.0.1:0",
			Version:       "0.1.0-test",
			BuildID:       "test-build-race",
			Registry:      provider.NewRegistry(provider.NewMockAdapter()),
		})
		if err != nil {
			t.Fatalf("iter %d: server.New: %v", iter, err)
		}
		if err := srv.Start(ctx); err != nil {
			t.Fatalf("iter %d: server.Start: %v", iter, err)
		}

		setupCli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
		agentCli := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

		proj, err := setupCli.ProjectCreate(ctx, protocol.ProjectCreateParams{
			Name:     "ShutdownRaceProj",
			RootPath: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("iter %d: ProjectCreate: %v", iter, err)
		}

		var reqIDs []string
		for r := 0; r < 6; r++ {
			captain, err := setupCli.CaptainCreate(ctx, protocol.CaptainCreateParams{
				Title:      "Base Captain",
				ProjectID:  proj.ID,
				ProviderID: provider.MockDriverID,
				ModelID:    "mock-fast",
			})
			if err != nil {
				t.Fatalf("iter %d: CaptainCreate %d: %v", iter, r, err)
			}
			req, err := newAgentClient(t, srv, captain.ID).RequestCreate(ctx, protocol.RequestCreateParams{
				ThreadID: captain.ID,
				Kind:     protocol.RequestKindClarify,
				Title:    "Pick option",
				Questions: []protocol.ClarifyQuestion{{
					ID:     "q-1",
					Prompt: "Pick option",
					Options: []protocol.ClarifyOption{
						{ID: "a", Label: "Option A", Recommended: true},
					},
				}},
			})
			if err != nil {
				t.Fatalf("iter %d: RequestCreate %d: %v", iter, r, err)
			}
			reqIDs = append(reqIDs, req.ID)
		}

		const workerClients = 4
		clients := make([]*client.Client, workerClients)
		for i := range clients {
			clients[i] = newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
		}

		startCh := make(chan struct{})
		firstReturned := make(chan struct{}, 1)
		var rpcWG sync.WaitGroup

		for idx, reqID := range reqIDs {
			rpcWG.Add(1)
			cli := clients[idx%len(clients)]
			go func(id string, c *client.Client) {
				defer rpcWG.Done()
				<-startCh
				callCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_, _ = c.RequestResolve(callCtx, protocol.RequestResolveParams{
					ID: id,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "submit",
						Answers:  map[string][]string{"q-1": {"a"}},
					},
				})
				select {
				case firstReturned <- struct{}{}:
				default:
				}
			}(reqID, cli)
		}

		for idx := 0; idx < 8; idx++ {
			rpcWG.Add(1)
			cli := clients[idx%len(clients)]
			go func(c *client.Client) {
				defer rpcWG.Done()
				<-startCh
				callCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_, _ = c.CaptainCreate(callCtx, protocol.CaptainCreateParams{
					Title:      "AutoStart Race Captain",
					ProjectID:  proj.ID,
					ProviderID: provider.MockDriverID,
					ModelID:    "mock-fast",
					AutoStart:  true,
				})
				select {
				case firstReturned <- struct{}{}:
				default:
				}
			}(cli)
		}

		shutdownDone := make(chan error, 1)
		go func() {
			<-startCh
			select {
			case <-firstReturned:
			case <-time.After(15 * time.Millisecond):
			}
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			shutdownDone <- srv.Shutdown(shutCtx)
		}()

		close(startCh)

		select {
		case err := <-shutdownDone:
			if err != nil {
				t.Fatalf("iter %d: Shutdown: %v", iter, err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("iter %d: Shutdown timed out", iter)
		}

		rpcWG.Wait()
		for _, c := range clients {
			_ = c.Close()
		}
		_ = setupCli.Close()
		_ = agentCli.Close()
	}
}

// Clients come back at once when their connection closes, also to a daemon that
// is closing. None of them may be left with a connection that nobody serves.
func TestShutdownLeavesNoConnectionOpen(t *testing.T) {
	srv := startTestServer(t)
	for range 30 {
		newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, func() bool { return srv.OpenConns() == 0 }, "the closed daemon still has connections")
}
