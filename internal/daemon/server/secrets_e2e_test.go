package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func callStdioMCPTool(
	t *testing.T,
	ctx context.Context,
	cfg mcp.Config,
	toolName string,
	args map[string]any,
) (rawLine string, text string, isError bool) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	cfg.In = inR
	cfg.Out = outW
	srv, err := mcp.NewServer(cfg)
	if err != nil {
		t.Fatalf("mcp.NewServer: %v", err)
	}

	runDone := make(chan error, 1)
	go func() {
		err := srv.Serve(ctx)
		_ = outW.Close()
		runDone <- err
	}()
	t.Cleanup(func() {
		_ = inW.Close()
		select {
		case <-runDone:
		case <-time.After(3 * time.Second):
		}
	})

	rd := bufio.NewReader(outR)
	send := func(msg map[string]any) string {
		b, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal mcp msg: %v", err)
		}
		if _, err := inW.Write(append(b, '\n')); err != nil {
			t.Fatalf("write mcp msg: %v", err)
		}
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("read mcp resp: %v", err)
		}
		return line
	}

	_ = send(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	})
	rawLine = send(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})

	var env struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(rawLine), &env); err != nil {
		t.Fatalf("unmarshal tools/call response: %v\nraw=%s", err, rawLine)
	}
	if env.Error != nil {
		t.Fatalf("unexpected JSON-RPC error for %s: %+v", toolName, env.Error)
	}
	if len(env.Result.Content) > 0 {
		text = env.Result.Content[0].Text
	}
	return rawLine, text, env.Result.IsError
}

func TestSecrets_ZeroExposureEndToEnd(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const (
		secretAPI = "sk-live-nova-zero-exposure-987654321"
		secretDB  = "postgres://user:supersecretpass123@db.local/app"
	)

	// Scripted provider run that tries to echo the secret across assistant text
	// (including split across two chunks), reasoning, tool output, and tool error.
	mockAdapter := provider.NewMockAdapter(provider.MockTurnScript{
		ReasoningChunks: []string{
			"Checking key " + secretAPI + " in reasoning.",
		},
		TextChunks: []string{
			"Here is the leaked key split: " + secretAPI[:14],
			secretAPI[14:] + " and db=" + secretDB,
		},
		Tools: []provider.MockToolScript{
			{
				ItemID:       "item-secret-cmd",
				ToolName:     "bash",
				Kind:         protocol.TurnItemCommand,
				Title:        "env check",
				InputSummary: "echo " + secretAPI,
				OutputChunks: []string{
					"OPENAI_API_KEY=" + secretAPI + "\n",
					"DATABASE_URL=" + secretDB + "\n",
				},
				Error: "failed using " + secretAPI,
			},
		},
	})

	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-secrets-e2e",
		BuildID:    "secrets-e2e",
		Registry:   provider.NewRegistry(mockAdapter),
		SkipLock:   true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = srv.Shutdown(sCtx)
	})

	fullClient := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentClient := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	// Create a git repository with .env.local git-ignored, while .env is NOT ignored.
	repoDir := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, ".gitignore"), []byte(".env.local\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Secrets E2E Project",
		Code:     "SEC",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	parent, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		WorktreeMode: "checkout",
		ProjectID:    proj.ID,
		Title:        "Parent Secrets Thread",
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(parent): %v", err)
	}
	child, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		WorktreeMode:   "checkout",
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Kind:           protocol.ThreadKindSubagent,
		Title:          "Child Worker",
		ProviderID:     provider.MockDriverID,
		ModelID:        "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(child): %v", err)
	}

	// Record EVERY realtime WebSocket event emitted for parent thread during the test.
	threadStream, err := fullClient.SubscribeThread(ctx, protocol.SubscribeThreadParams{ThreadID: parent.ID})
	if err != nil {
		t.Fatalf("SubscribeThread: %v", err)
	}
	defer threadStream.Cancel()
	var (
		wsMu     sync.Mutex
		wsFrames []string
	)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for {
			var ev protocol.RealtimeEvent
			ok, err := threadStream.NextContext(ctx, &ev)
			if err != nil || !ok {
				return
			}
			raw, _ := json.Marshal(ev)
			wsMu.Lock()
			wsFrames = append(wsFrames, string(raw))
			wsMu.Unlock()
		}
	}()

	// 1. Non-gitignored .env must be refused BEFORE marking the request resolved.
	nonIgnoredReq, err := callRequestCreate(ctx, fullClient, protocol.RequestCreateParams{
		ThreadID: parent.ID,
		Kind:     protocol.RequestKindEnvRequest,
		Title:    "Non-ignored env test",
		EnvFile:  ".env",
		EnvFields: []protocol.EnvRequestField{
			{Key: "OPENAI_API_KEY", Secret: true, Required: true},
		},
	})
	if err != nil {
		t.Fatalf("create non-ignored request: %v", err)
	}
	if _, rerr := fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
		ID: nonIgnoredReq.ID,
		Resolution: protocol.RuntimeRequestResolution{
			Decision:  "submit",
			EnvValues: map[string]string{"OPENAI_API_KEY": secretAPI},
		},
	}); rerr == nil || !strings.Contains(strings.ToLower(rerr.Error()), "ignored") {
		t.Fatalf("expected non-gitignored .env rejection, got err=%v", rerr)
	}
	stillPending, err := fullClient.RequestGet(ctx, nonIgnoredReq.ID)
	if err != nil {
		t.Fatalf("RequestGet(nonIgnored): %v", err)
	}
	if stillPending.Status != protocol.RequestStatusPending {
		t.Fatalf("expected rejected request to stay pending, got %q", stillPending.Status)
	}
	if _, statErr := os.Stat(filepath.Join(repoDir, ".env")); !os.IsNotExist(statErr) {
		t.Fatalf("expected non-gitignored .env NOT to be created, statErr=%v", statErr)
	}
	if _, err := fullClient.RequestDismiss(ctx, nonIgnoredReq.ID); err != nil {
		t.Fatalf("dismiss non-ignored request: %v", err)
	}

	// 2. Full request_credentials -> RequestKindEnvRequest -> RequestResolve flow
	//    with git-ignored .env.local.
	resolveErrCh := make(chan error, 1)
	var resolvedReq protocol.RuntimeRequest
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, rerr := fullClient.RequestList(ctx, protocol.RequestListParams{
				ThreadID: parent.ID,
				Status:   protocol.RequestStatusPending,
			})
			if rerr == nil && reqs != nil && len(reqs.Requests) > 0 {
				req := reqs.Requests[0]
				if req.EnvFile != ".env.local" {
					resolveErrCh <- &unexpectedValueError{got: req.EnvFile, want: ".env.local"}
					return
				}
				if len(req.EnvFields) < 1 || req.EnvFields[0].URL != "https://platform.openai.com/api-keys" {
					resolveErrCh <- &unexpectedValueError{got: req.EnvFields[0].URL, want: "https://platform.openai.com/api-keys"}
					return
				}
				res, serr := fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
					ID: req.ID,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "submit",
						EnvScope: protocol.EnvScopeThread,
						EnvValues: map[string]string{
							"OPENAI_API_KEY": secretAPI,
							"DATABASE_URL":   secretDB,
						},
						Note: "entered " + secretAPI,
					},
				})
				if res != nil {
					resolvedReq = res.RuntimeRequest
				}
				resolveErrCh <- serr
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		resolveErrCh <- context.DeadlineExceeded
	}()

	rawMCPLine, mcpText, mcpErr := callStdioMCPTool(t, ctx, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  parent.ID,
		ProjectID: proj.ID,
		Client:    newAgentClient(t, srv, parent.ID),
	}, "request_credentials", map[string]any{
		"reason": "Need OpenAI key and database URL for verification.",
		"fields": []map[string]any{
			{"name": "OPENAI_API_KEY", "label": "OpenAI API key", "url": "https://platform.openai.com/api-keys"},
			{"name": "DATABASE_URL", "label": "Database URL"},
		},
		"env_file":        ".env.local",
		"timeout_seconds": 10,
	})
	if err := <-resolveErrCh; err != nil {
		t.Fatalf("RequestResolve failed: %v", err)
	}
	if mcpErr {
		t.Fatalf("request_credentials returned tool error: %s", mcpText)
	}

	// Verify MCP response & resolved RPC response contain ZERO raw secret values.
	for label, payload := range map[string]string{
		"mcp raw line": rawMCPLine,
		"mcp text":     mcpText,
	} {
		if strings.Contains(payload, secretAPI) || strings.Contains(payload, secretDB) {
			t.Fatalf("SECURITY FAILURE: raw secret leaked in %s: %s", label, payload)
		}
	}
	if resolvedReq.Resolution == nil || len(resolvedReq.Resolution.EnvValues) != 0 {
		t.Fatalf("expected EnvValues stripped from resolved RuntimeRequest, got %+v", resolvedReq.Resolution)
	}
	if strings.Contains(resolvedReq.Resolution.Note, secretAPI) {
		t.Fatalf("expected secret redacted from resolution Note, got %q", resolvedReq.Resolution.Note)
	}

	// Verify Vault 0600 secret files + env + claude.env on disk.
	vault := secrets.New(secrets.Under(dataDir))
	for name, wantVal := range map[string]string{
		"OPENAI_API_KEY": secretAPI,
		"DATABASE_URL":   secretDB,
	} {
		fp := vault.FilePath(parent.ID, name)
		fi, err := os.Stat(fp)
		if err != nil {
			t.Fatalf("stat secret file %s: %v", fp, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("secret file %s perm = %#o, want 0600", fp, fi.Mode().Perm())
		}
		gotVal, err := os.ReadFile(fp)
		if err != nil {
			t.Fatalf("read secret file %s: %v", fp, err)
		}
		if string(gotVal) != wantVal {
			t.Fatalf("secret file %s = %q, want %q", fp, string(gotVal), wantVal)
		}
	}
	for _, scriptPath := range []string{vault.EnvScriptPath(parent.ID), vault.ClaudeEnvPath(parent.ID)} {
		fi, err := os.Stat(scriptPath)
		if err != nil {
			t.Fatalf("stat vault script %s: %v", scriptPath, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("vault script %s perm = %#o, want 0600", scriptPath, fi.Mode().Perm())
		}
	}

	// Verify git-ignored .env.local was written with both keys.
	dotenvBytes, err := os.ReadFile(filepath.Join(repoDir, ".env.local"))
	if err != nil {
		t.Fatalf("read .env.local: %v", err)
	}
	if !strings.Contains(string(dotenvBytes), "OPENAI_API_KEY='"+secretAPI+"'") ||
		!strings.Contains(string(dotenvBytes), "DATABASE_URL='"+secretDB+"'") {
		t.Fatalf("unexpected .env.local contents:\n%s", string(dotenvBytes))
	}

	// Verify SQLite runtime_requests row contains ZERO raw secret values.
	rows, err := srv.Store().ReadQuery(ctx, `SELECT resolution_json FROM runtime_requests WHERE id = ?`, resolvedReq.ID)
	if err != nil || len(rows.Values) != 1 {
		t.Fatalf("query runtime_requests: rows=%v err=%v", rows, err)
	}
	resJSONStr, _ := rows.Values[0][0].(string)
	if strings.Contains(resJSONStr, secretAPI) || strings.Contains(resJSONStr, secretDB) {
		t.Fatalf("SECURITY FAILURE: raw secret stored in SQLite runtime_requests.resolution_json: %s", resJSONStr)
	}

	// Verify SQLite env_vars table contains ZERO raw secret values from env_request.
	envRows, err := srv.Store().ReadQuery(ctx, `SELECT key, value FROM env_vars`)
	if err != nil {
		t.Fatalf("query env_vars: %v", err)
	}
	for _, row := range envRows.Values {
		k, _ := row[0].(string)
		val, _ := row[1].(string)
		if strings.Contains(val, secretAPI) || strings.Contains(val, secretDB) {
			t.Fatalf("SECURITY FAILURE: raw secret persisted in SQLite env_vars key=%q", k)
		}
	}

	// 3. Run a turn on parent thread: verify CLAUDE_ENV_FILE + NOVA_SECRETS_ENV
	//    injection and verify ALL streamed assistant/reasoning/tool/command output
	//    containing raw secrets is redacted to [KEY_NAME]!
	if _, err := fullClient.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: parent.ID,
		Text:     "Run secret check",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		th, err := fullClient.ThreadGet(ctx, parent.ID)
		if err == nil && th.Status == protocol.ThreadStatusIdle && th.ActiveRunID == "" {
			msgs, merr := fullClient.MessageList(ctx, protocol.MessageListParams{ThreadID: parent.ID})
			if merr == nil && len(msgs.Messages) >= 2 && msgs.Messages[len(msgs.Messages)-1].Status == "complete" {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}

	sessions := mockAdapter.Sessions()
	if len(sessions) == 0 {
		t.Fatal("expected mock provider session to start")
	}
	sessEnv := sessions[0].Request().Env
	if sessEnv["CLAUDE_ENV_FILE"] != vault.ClaudeEnvPath(parent.ID) {
		t.Fatalf("CLAUDE_ENV_FILE = %q, want %q", sessEnv["CLAUDE_ENV_FILE"], vault.ClaudeEnvPath(parent.ID))
	}
	if sessEnv["NOVA_SECRETS_ENV"] != vault.EnvScriptPath(parent.ID) {
		t.Fatalf("NOVA_SECRETS_ENV = %q, want %q", sessEnv["NOVA_SECRETS_ENV"], vault.EnvScriptPath(parent.ID))
	}
	for _, forbidden := range []string{"OPENAI_API_KEY", "DATABASE_URL"} {
		if _, leaked := sessEnv[forbidden]; leaked {
			t.Fatalf("SECURITY FAILURE: raw secret %s injected directly into SessionRequest.Env", forbidden)
		}
	}

	// Verify persisted messages and turn items have redacted secrets.
	msgList, err := fullClient.MessageList(ctx, protocol.MessageListParams{ThreadID: parent.ID})
	if err != nil {
		t.Fatalf("MessageList: %v", err)
	}
	if len(msgList.Messages) < 2 {
		t.Fatalf("expected >=2 messages, got %d", len(msgList.Messages))
	}
	assistantMsg := msgList.Messages[len(msgList.Messages)-1]
	if strings.Contains(assistantMsg.Text, secretAPI) || strings.Contains(assistantMsg.Text, secretDB) {
		t.Fatalf("SECURITY FAILURE: raw secret in assistant text: %q", assistantMsg.Text)
	}
	if !strings.Contains(assistantMsg.Text, "[OPENAI_API_KEY]") || !strings.Contains(assistantMsg.Text, "[DATABASE_URL]") {
		t.Fatalf("expected [OPENAI_API_KEY] and [DATABASE_URL] in assistant text, got %q", assistantMsg.Text)
	}
	if strings.Contains(assistantMsg.Reasoning, secretAPI) || !strings.Contains(assistantMsg.Reasoning, "[OPENAI_API_KEY]") {
		t.Fatalf("expected redacted reasoning, got %q", assistantMsg.Reasoning)
	}
	if len(msgList.TurnItems) == 0 {
		t.Fatal("expected turn item to be persisted")
	}
	item := msgList.TurnItems[0]
	for _, field := range []string{item.InputSummary, item.OutputPreview, item.Error} {
		if strings.Contains(field, secretAPI) || strings.Contains(field, secretDB) {
			t.Fatalf("SECURITY FAILURE: raw secret in turn item: %+v", item)
		}
	}
	if !strings.Contains(item.OutputPreview, "[OPENAI_API_KEY]") || !strings.Contains(item.Error, "[OPENAI_API_KEY]") {
		t.Fatalf("expected redacted turn item preview & error, got %+v", item)
	}

	// Verify ZERO WebSocket realtime frames leaked any raw secret value.
	wsMu.Lock()
	framesCopy := append([]string(nil), wsFrames...)
	wsMu.Unlock()
	for _, frame := range framesCopy {
		if strings.Contains(frame, secretAPI) || strings.Contains(frame, secretDB) {
			t.Fatalf("SECURITY FAILURE: raw secret leaked over WebSocket realtime frame: %s", frame)
		}
	}

	// 4. Child thread calling request_credentials must be refused.
	_, childText, childIsErr := callStdioMCPTool(t, ctx, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  child.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	}, "request_credentials", map[string]any{
		"reason": "Child requesting credentials",
		"fields": []map[string]any{{"name": "OPENAI_API_KEY"}},
	})
	if !childIsErr || !strings.Contains(strings.ToLower(childText), "parent") {
		t.Fatalf("expected child thread refusal, got isErr=%v text=%q", childIsErr, childText)
	}

	// 5. Deleting parent thread removes its vault folder cleanly.
	if _, err := fullClient.ThreadDelete(ctx, parent.ID); err != nil {
		t.Fatalf("ThreadDelete(parent): %v", err)
	}
	threadStream.Cancel()
	<-streamDone
	if _, statErr := os.Stat(vault.Dir(parent.ID)); !os.IsNotExist(statErr) {
		t.Fatalf("expected thread vault folder deleted after ThreadDelete, statErr=%v", statErr)
	}
}

func TestSecrets_ProjectScopeSeedsSiblingThreadWithoutSQLite(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	const projSecret = "sk-proj-zero-exposure-secret-424242"

	mockAdapter := provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"echo " + projSecret},
	})

	dataDir := t.TempDir()
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-secrets-proj",
		BuildID:    "secrets-proj",
		Registry:   provider.NewRegistry(mockAdapter),
		SkipLock:   true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		sCtx, sCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer sCancel()
		_ = srv.Shutdown(sCtx)
	})

	fullClient := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	repoDir := initTempGitRepo(t)
	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Project Scope Secrets",
		Code:     "PSC",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	t1, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Thread 1",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(t1): %v", err)
	}
	t2, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Thread 2",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(t2): %v", err)
	}

	req, err := callRequestCreate(ctx, fullClient, protocol.RequestCreateParams{
		ThreadID: t1.ID,
		Kind:     protocol.RequestKindEnvRequest,
		Title:    "Project API key",
		EnvFields: []protocol.EnvRequestField{
			{Key: "PROJ_API_KEY", Secret: true, Required: true},
		},
	})
	if err != nil {
		t.Fatalf("RequestCreate: %v", err)
	}
	if _, err := fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
		ID: req.ID,
		Resolution: protocol.RuntimeRequestResolution{
			Decision:  "submit",
			EnvScope:  protocol.EnvScopeProject,
			EnvValues: map[string]string{"PROJ_API_KEY": projSecret},
		},
	}); err != nil {
		t.Fatalf("RequestResolve: %v", err)
	}

	envRows, err := srv.Store().ReadQuery(ctx, `SELECT key, value FROM env_vars`)
	if err != nil {
		t.Fatalf("query env_vars: %v", err)
	}
	if len(envRows.Values) != 0 {
		t.Fatalf("expected 0 env_vars rows for project-scoped env_request, got %d", len(envRows.Values))
	}

	if _, err := fullClient.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: t2.ID,
		Text:     "Check seeded project secret",
	}); err != nil {
		t.Fatalf("MessageSend(t2): %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		th, err := fullClient.ThreadGet(ctx, t2.ID)
		if err == nil && th.Status == protocol.ThreadStatusIdle && th.ActiveRunID == "" {
			msgs, merr := fullClient.MessageList(ctx, protocol.MessageListParams{ThreadID: t2.ID})
			if merr == nil && len(msgs.Messages) >= 2 && msgs.Messages[len(msgs.Messages)-1].Status == "complete" {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}

	vault := secrets.New(secrets.Under(dataDir))
	if got := vault.Values(t2.ID)["PROJ_API_KEY"]; got != projSecret {
		t.Fatalf("sibling thread vault PROJ_API_KEY = %q, want %q", got, projSecret)
	}
	sessions := mockAdapter.Sessions()
	if len(sessions) == 0 {
		t.Fatal("expected mock session for sibling thread")
	}
	if _, leaked := sessions[0].Request().Env["PROJ_API_KEY"]; leaked {
		t.Fatal("SECURITY FAILURE: PROJ_API_KEY injected directly into sibling SessionRequest.Env")
	}
	msgs, err := fullClient.MessageList(ctx, protocol.MessageListParams{ThreadID: t2.ID})
	if err != nil || len(msgs.Messages) < 2 {
		t.Fatalf("MessageList(t2): %v", err)
	}
	lastText := msgs.Messages[len(msgs.Messages)-1].Text
	if strings.Contains(lastText, projSecret) || !strings.Contains(lastText, "[PROJ_API_KEY]") {
		t.Fatalf("expected sibling thread output redacted to [PROJ_API_KEY], got %q", lastText)
	}
}

type unexpectedValueError struct {
	got  string
	want string
}

func (e *unexpectedValueError) Error() string {
	return "got " + e.got + ", want " + e.want
}

// callRawRequestCreateHelper wraps MethodRequestCreate via the client's Call method.
type rawRequestCreator interface {
	Call(ctx context.Context, method string, params, result any) error
}

func callRequestCreate(ctx context.Context, c rawRequestCreator, p protocol.RequestCreateParams) (protocol.RuntimeRequest, error) {
	var out protocol.RuntimeRequest
	err := c.Call(ctx, protocol.MethodRequestCreate, p, &out)
	return out, err
}
