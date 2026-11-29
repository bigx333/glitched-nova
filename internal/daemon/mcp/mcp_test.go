package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"capy/internal/client"
	"capy/internal/daemon/mcp"
	"capy/internal/daemon/provider"
	"capy/internal/daemon/server"
	"capy/internal/protocol"
)

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type mcpHarness struct {
	t       *testing.T
	inW     *io.PipeWriter
	outR    *io.PipeReader
	reader  *bufio.Reader
	cancel  context.CancelFunc
	doneCh  chan struct{}
	doneErr error
	nextID  int
}

func newServerHarness(t *testing.T, cfg mcp.Config) *mcpHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	cfg.In = inR
	cfg.Out = outW

	srv, err := mcp.NewServer(cfg)
	if err != nil {
		t.Fatalf("mcp.NewServer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &mcpHarness{
		t:      t,
		inW:    inW,
		outR:   outR,
		reader: bufio.NewReader(outR),
		cancel: cancel,
		doneCh: make(chan struct{}),
	}
	go func() {
		h.doneErr = srv.Serve(ctx)
		_ = outW.Close()
		close(h.doneCh)
	}()

	t.Cleanup(func() {
		_ = inW.Close()
		cancel()
		select {
		case <-h.doneCh:
		case <-time.After(3 * time.Second):
		}
		_ = outR.Close()
	})
	return h
}

func newRunStdioHarness(t *testing.T, dataDir, threadID, projectID string) *mcpHarness {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	h := &mcpHarness{
		t:      t,
		inW:    inW,
		outR:   outR,
		reader: bufio.NewReader(outR),
		cancel: cancel,
		doneCh: make(chan struct{}),
	}
	go func() {
		h.doneErr = mcp.RunStdioWithIO(ctx, dataDir, threadID, projectID, inR, outW)
		_ = outW.Close()
		close(h.doneCh)
	}()

	t.Cleanup(func() {
		_ = inW.Close()
		cancel()
		select {
		case <-h.doneCh:
		case <-time.After(3 * time.Second):
		}
		_ = outR.Close()
	})
	return h
}

func (h *mcpHarness) sendRaw(line string) {
	h.t.Helper()
	if !strings.HasSuffix(line, "\n") {
		line += "\n"
	}
	if _, err := io.WriteString(h.inW, line); err != nil {
		h.t.Fatalf("write stdin: %v", err)
	}
}

func (h *mcpHarness) readResp() rpcResp {
	h.t.Helper()
	line, err := h.reader.ReadBytes('\n')
	if err != nil {
		h.t.Fatalf("read stdout: %v", err)
	}
	var resp rpcResp
	if err := json.Unmarshal(line, &resp); err != nil {
		h.t.Fatalf("decode response %q: %v", string(line), err)
	}
	return resp
}

func (h *mcpHarness) call(method string, params any) rpcResp {
	h.t.Helper()
	h.nextID++
	req := map[string]any{
		"jsonrpc": "2.0",
		"id":      h.nextID,
		"method":  method,
	}
	if params != nil {
		req["params"] = params
	}
	raw, err := json.Marshal(req)
	if err != nil {
		h.t.Fatalf("marshal request: %v", err)
	}
	h.sendRaw(string(raw))
	return h.readResp()
}

func (h *mcpHarness) callTool(name string, args map[string]any) (mcp.CallToolResult, rpcResp) {
	h.t.Helper()
	resp := h.call("tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if resp.Error != nil {
		return mcp.CallToolResult{}, resp
	}
	var res mcp.CallToolResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		h.t.Fatalf("decode CallToolResult for %s: %v", name, err)
	}
	return res, resp
}

func decodeToolJSON[T any](t *testing.T, res mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		msg := ""
		if len(res.Content) > 0 {
			msg = res.Content[0].Text
		}
		t.Fatalf("expected successful tool call, got isError=true: %s", msg)
	}
	if len(res.Content) == 0 || res.Content[0].Type != "text" {
		t.Fatalf("expected text content block, got %+v", res.Content)
	}
	var dst T
	if err := json.Unmarshal([]byte(res.Content[0].Text), &dst); err != nil {
		t.Fatalf("decode tool text JSON %q: %v", res.Content[0].Text, err)
	}
	return dst
}

func startTestDaemon(t *testing.T) (*server.Server, string) {
	t.Helper()
	dataDir := t.TempDir()
	reg := provider.NewRegistry(provider.NewMockAdapter())
	srv, err := server.New(server.Config{
		DataDir:    dataDir,
		ListenAddr: "127.0.0.1:0",
		Version:    "0.1.0-test",
		BuildID:    "mcp-test",
		Registry:   reg,
		SkipLock:   true,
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
	return srv, dataDir
}

func connectDaemonClient(t *testing.T, srv *server.Server, token string, scope protocol.Scope) *client.Client {
	t.Helper()
	cfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL(),
		WSURL:           srv.WSURL(),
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

func TestMCP_ProtocolHandshakePingToolsListAndErrors(t *testing.T) {
	h := newServerHarness(t, mcp.Config{
		ThreadID:  "thr_unit",
		ProjectID: "proj_unit",
	})

	// Blank lines are ignored without producing output.
	h.sendRaw("   ")

	// 1. initialize
	initResp := h.call("initialize", map[string]any{
		"protocolVersion": "2025-03-26",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "test-client", "version": "1.0.0"},
	})
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}
	var initResult struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools *struct {
				ListChanged bool `json:"listChanged"`
			} `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
	}
	if err := json.Unmarshal(initResp.Result, &initResult); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if initResult.ProtocolVersion != mcp.ProtocolVersion {
		t.Fatalf("protocolVersion = %q, want %q", initResult.ProtocolVersion, mcp.ProtocolVersion)
	}
	if initResult.ServerInfo.Name != mcp.ServerName {
		t.Fatalf("serverInfo.name = %q, want %q", initResult.ServerInfo.Name, mcp.ServerName)
	}
	if initResult.Capabilities.Tools == nil {
		t.Fatalf("expected tools capability in initialize result")
	}

	// 2. notifications/initialized produces NO response; ping with string ID gets the next response.
	h.sendRaw(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	h.sendRaw(`{"jsonrpc":"2.0","id":"ping-str","method":"ping"}`)
	pingResp := h.readResp()
	if pingResp.Error != nil {
		t.Fatalf("ping error: %+v", pingResp.Error)
	}
	if string(pingResp.ID) != `"ping-str"` {
		t.Fatalf("ping id = %s, want %q", string(pingResp.ID), `"ping-str"`)
	}
	if strings.TrimSpace(string(pingResp.Result)) != "{}" {
		t.Fatalf("ping result = %s, want {}", string(pingResp.Result))
	}

	// 3. tools/list returns all 18 built-in tools with valid JSON Schema.
	listResp := h.call("tools/list", nil)
	if listResp.Error != nil {
		t.Fatalf("tools/list error: %+v", listResp.Error)
	}
	var listResult struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(listResp.Result, &listResult); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}

	expectedTools := []string{
		"capy_memory_list",
		"capy_memory_get",
		"capy_memory_save",
		"capy_memory_forget",
		"capy_issue_list",
		"capy_issue_create",
		"capy_issue_update",
		"capy_issue_comment",
		"capy_drive_volumes",
		"capy_drive_tree",
		"capy_drive_read",
		"capy_drive_write",
		"capy_todos_get",
		"capy_todos_set",
		"capy_crew_list",
		"capy_crew_spawn",
		"capy_crew_message",
		"capy_crew_read",
		"capy_crew_wait",
		"capy_crew_stop",
		"capy_ports_list",
		"capy_skills_list",
		"capy_clarify_questions",
		"capy_message_agent",
		"capy_captain_create",
		"capy_captain_list",
		"capy_captain_status",
		"capy_crew_remove",
		"capy_subagent_list",
		"capy_subagent_create",
		"capy_subagent_stop",
		"capy_thread_list",
		"capy_thread_get",
		"capy_thread_rename",
		"capy_thread_archive",
		"capy_wait",
		"capy_pr_list",
		"capy_pr_overview",
		"capy_pr_checks",
		"capy_pr_comments",
		"capy_pr_comment",
		"capy_automation_list",
		"capy_automation_create",
		"capy_automation_trigger",
		"capy_memory_supersede",
	}
	gotNames := make([]string, 0, len(listResult.Tools))
	for _, tool := range listResult.Tools {
		gotNames = append(gotNames, tool.Name)
		if strings.TrimSpace(tool.Description) == "" {
			t.Fatalf("tool %s missing description", tool.Name)
		}
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("tool %s invalid inputSchema JSON: %v", tool.Name, err)
		}
		if schema["type"] != "object" {
			t.Fatalf("tool %s schema type = %v, want object", tool.Name, schema["type"])
		}
	}
	if !reflect.DeepEqual(gotNames, expectedTools) {
		t.Fatalf("tools/list names = %v, want %v", gotNames, expectedTools)
	}

	// 4. Error handling: parse error, invalid request, unknown method, unknown tool, invalid args.
	h.sendRaw(`{not valid json`)
	parseResp := h.readResp()
	if parseResp.Error == nil || parseResp.Error.Code != mcp.JSONRPCParseError {
		t.Fatalf("expected parse error %d, got %+v", mcp.JSONRPCParseError, parseResp.Error)
	}

	h.sendRaw(`{"jsonrpc":"1.0","id":99,"method":"ping"}`)
	badVerResp := h.readResp()
	if badVerResp.Error == nil || badVerResp.Error.Code != mcp.JSONRPCInvalidRequest {
		t.Fatalf("expected invalid request %d, got %+v", mcp.JSONRPCInvalidRequest, badVerResp.Error)
	}

	unknownMethodResp := h.call("resources/list", nil)
	if unknownMethodResp.Error == nil || unknownMethodResp.Error.Code != mcp.JSONRPCMethodNotFound {
		t.Fatalf("expected method not found %d, got %+v", mcp.JSONRPCMethodNotFound, unknownMethodResp.Error)
	}

	_, unknownToolResp := h.callTool("capy_does_not_exist", map[string]any{})
	if unknownToolResp.Error == nil || unknownToolResp.Error.Code != mcp.JSONRPCInvalidParams {
		t.Fatalf("expected invalid params %d for unknown tool, got %+v", mcp.JSONRPCInvalidParams, unknownToolResp.Error)
	}

	nonObjArgsResp := h.call("tools/call", map[string]any{
		"name":      "capy_memory_list",
		"arguments": []string{"not", "an", "object"},
	})
	if nonObjArgsResp.Error == nil || nonObjArgsResp.Error.Code != mcp.JSONRPCInvalidParams {
		t.Fatalf("expected invalid params %d for array arguments, got %+v", mcp.JSONRPCInvalidParams, nonObjArgsResp.Error)
	}

	invalidCases := []struct {
		name string
		args map[string]any
	}{
		{"capy_memory_get", map[string]any{}},
		{"capy_memory_save", map[string]any{"title": "only title"}},
		{"capy_memory_list", map[string]any{"scope": "bogus"}},
		{"capy_issue_create", map[string]any{"description": "no title"}},
		{"capy_issue_create", map[string]any{"title": "bad prio", "priority": 9}},
		{"capy_issue_comment", map[string]any{"issueId": "iss_1"}},
		{"capy_drive_write", map[string]any{"volumeId": "vol_1", "path": "a.txt"}},
		{"capy_todos_set", map[string]any{}},
		{"capy_todos_set", map[string]any{"todos": []map[string]any{{"title": "x", "status": "bogus"}}}},
		{"capy_crew_spawn", map[string]any{}},
		{"capy_crew_spawn", map[string]any{"title": "x", "kind": "captain"}},
		{"capy_crew_message", map[string]any{}},
		{"capy_crew_message", map[string]any{"thread_id": "thr_1"}},
		{"capy_crew_message", map[string]any{"thread_id": "thr_1", "text": "hi", "delivery": "invalid"}},
		{"capy_crew_read", map[string]any{}},
		{"capy_crew_read", map[string]any{"thread_id": "thr_1", "limit": 999}},
		{"capy_crew_wait", map[string]any{"timeout_seconds": 9999}},
		{"capy_crew_stop", map[string]any{}},
		{"capy_clarify_questions", map[string]any{"questions": []any{}}},
		{"capy_message_agent", map[string]any{"state": "invalid", "message": "hi"}},
		{"capy_captain_create", map[string]any{}},
		{"capy_crew_remove", map[string]any{}},
		{"capy_subagent_stop", map[string]any{}},
		{"capy_thread_rename", map[string]any{}},
		{"capy_wait", map[string]any{}},
		{"capy_pr_overview", map[string]any{"number": 0}},
		{"capy_automation_create", map[string]any{"name": "only name"}},
		{"capy_memory_supersede", map[string]any{"id": "mem_1"}},
	}
	for _, tc := range invalidCases {
		_, resp := h.callTool(tc.name, tc.args)
		if resp.Error == nil || resp.Error.Code != mcp.JSONRPCInvalidParams {
			t.Fatalf("%s(%v): expected JSON-RPC invalid params %d, got %+v", tc.name, tc.args, mcp.JSONRPCInvalidParams, resp.Error)
		}
	}

	// Clean EOF shutdown.
	if err := h.inW.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	select {
	case <-h.doneCh:
		if h.doneErr != nil {
			t.Fatalf("expected nil on EOF, got %v", h.doneErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not exit on EOF")
	}
}

func TestMCP_ServeStopsOnContextCancel(t *testing.T) {
	h := newServerHarness(t, mcp.Config{})
	h.cancel()
	select {
	case <-h.doneCh:
		if h.doneErr != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", h.doneErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop on context cancellation")
	}
}

func TestCodexMCPConfigArgs_And_ClaudeMCPConfigJSON(t *testing.T) {
	servers := map[string]mcp.MCPServerSpec{
		"capy": mcp.BuiltinCapyServerSpec(
			`/Applications/Capy "Local"\bin/capy`,
			`/tmp/capy data`,
			"thr_123",
			"proj_456",
		),
		"my server.v2": {
			Transport: protocol.MCPTransportStdio,
			Command:   "/usr/local/bin/node",
			Args:      []string{"server.js", "--note", "line1\nline2\t\"quoted\"\\end\x01"},
			Cwd:       `/Users/dev/my "proj"`,
			Env: map[string]string{
				"API_KEY":    "sec\"ret\\val",
				"PLAIN":      "ok",
				"DOT.KEY":    "a\rb",
			},
		},
		"remote-docs": {
			Transport: protocol.MCPTransportHTTP,
			URL:       "https://mcp.example.com/v1?a=1&b=2",
			Headers: map[string]string{
				"Authorization":   "Bearer tok\"en",
				"X.Custom Header": "val\nue",
			},
		},
		"sse-feed": {
			Transport: protocol.MCPTransportSSE,
			URL:       "https://events.example.com/sse",
		},
		"invalid-empty": {
			Transport: protocol.MCPTransportStdio,
		},
	}

	// Verify SpecFromProtocol roundtrip as well.
	fromProto, ok := mcp.SpecFromProtocol(protocol.MCPServer{
		Name:      "remote-docs",
		Transport: protocol.MCPTransportHTTP,
		URL:       "https://mcp.example.com/v1?a=1&b=2",
		Headers:   map[string]string{"Authorization": "Bearer tok\"en"},
	})
	if !ok || fromProto.URL != "https://mcp.example.com/v1?a=1&b=2" {
		t.Fatalf("SpecFromProtocol failed: ok=%v spec=%+v", ok, fromProto)
	}
	if _, ok := mcp.SpecFromProtocol(protocol.MCPServer{Transport: protocol.MCPTransportStdio}); ok {
		t.Fatal("expected invalid stdio MCPServer without command to return ok=false")
	}

	// 1. Codex CLI -c args: deterministic order, TOML escaping, bare-key sanitization.
	args := mcp.CodexMCPConfigArgs(servers)
	wantArgs := []string{
		"-c", `mcp_servers.capy.command="/Applications/Capy \"Local\"\\bin/capy"`,
		"-c", `mcp_servers.capy.args=["mcp", "--data-dir", "/tmp/capy data", "--thread", "thr_123", "--project", "proj_456"]`,
		"-c", `mcp_servers.my_server_v2.command="/usr/local/bin/node"`,
		"-c", `mcp_servers.my_server_v2.args=["server.js", "--note", "line1\nline2\t\"quoted\"\\end\u0001"]`,
		"-c", `mcp_servers.my_server_v2.cwd="/Users/dev/my \"proj\""`,
		"-c", `mcp_servers.my_server_v2.env={API_KEY = "sec\"ret\\val", "DOT.KEY" = "a\rb", PLAIN = "ok"}`,
		"-c", `mcp_servers.remote-docs.url="https://mcp.example.com/v1?a=1&b=2"`,
		"-c", `mcp_servers.remote-docs.http_headers={Authorization = "Bearer tok\"en", "X.Custom Header" = "val\nue"}`,
		"-c", `mcp_servers.sse-feed.url="https://events.example.com/sse"`,
	}
	if !reflect.DeepEqual(args, wantArgs) {
		t.Fatalf("CodexMCPConfigArgs mismatch:\ngot:\n  %s\nwant:\n  %s",
			strings.Join(args, "\n  "),
			strings.Join(wantArgs, "\n  "))
	}

	// Verify collision disambiguation when two distinct names sanitize to the same key.
	colliding := mcp.CodexMCPConfigArgs(map[string]mcp.MCPServerSpec{
		"a b": {Transport: protocol.MCPTransportStdio, Command: "cmd1"},
		"a_b": {Transport: protocol.MCPTransportStdio, Command: "cmd2"},
	})
	wantColliding := []string{
		"-c", `mcp_servers.a_b.command="cmd1"`,
		"-c", `mcp_servers.a_b_2.command="cmd2"`,
	}
	if !reflect.DeepEqual(colliding, wantColliding) {
		t.Fatalf("collision disambiguation mismatch:\ngot:  %v\nwant: %v", colliding, wantColliding)
	}

	// 2. Claude Code --mcp-config JSON formatting.
	claudeJSON, err := mcp.ClaudeMCPConfigJSON(servers)
	if err != nil {
		t.Fatalf("ClaudeMCPConfigJSON: %v", err)
	}
	var parsed struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(claudeJSON, &parsed); err != nil {
		t.Fatalf("unmarshal ClaudeMCPConfigJSON: %v\n%s", err, string(claudeJSON))
	}
	if len(parsed.MCPServers) != 4 {
		t.Fatalf("expected 4 valid servers in Claude JSON, got %d: %+v", len(parsed.MCPServers), parsed.MCPServers)
	}
	if parsed.MCPServers["capy"]["command"] != `/Applications/Capy "Local"\bin/capy` {
		t.Fatalf("unexpected capy command in Claude JSON: %v", parsed.MCPServers["capy"]["command"])
	}
	if parsed.MCPServers["my server.v2"]["cwd"] != `/Users/dev/my "proj"` {
		t.Fatalf("unexpected cwd in Claude JSON: %v", parsed.MCPServers["my server.v2"]["cwd"])
	}
	if parsed.MCPServers["remote-docs"]["type"] != "http" || parsed.MCPServers["remote-docs"]["url"] != "https://mcp.example.com/v1?a=1&b=2" {
		t.Fatalf("unexpected remote-docs entry: %+v", parsed.MCPServers["remote-docs"])
	}
	if parsed.MCPServers["sse-feed"]["type"] != "sse" {
		t.Fatalf("unexpected sse-feed entry: %+v", parsed.MCPServers["sse-feed"])
	}

	// Empty map produces valid empty mcpServers JSON.
	emptyJSON, err := mcp.ClaudeMCPConfigJSON(nil)
	if err != nil {
		t.Fatalf("ClaudeMCPConfigJSON(nil): %v", err)
	}
	if !json.Valid(emptyJSON) || !strings.Contains(string(emptyJSON), `"mcpServers"`) {
		t.Fatalf("unexpected empty Claude JSON: %s", string(emptyJSON))
	}
}

func TestMCP_EndToEnd_RealServerOverPipes(t *testing.T) {
	ctx := context.Background()
	srv, _ := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Seed a Project, Captain thread, Drive volume, and Skill on the real capyd server.
	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "MCP E2E Project",
		Code:     "MCPE",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	captain, err := fullClient.CaptainCreate(ctx, protocol.CaptainCreateParams{
		Title:      "Fleet Captain",
		ProjectID:  proj.ID,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		Meta:       protocol.CaptainMeta{Alias: "fleet"},
	})
	if err != nil {
		t.Fatalf("CaptainCreate: %v", err)
	}
	vol, err := fullClient.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeProject,
		ScopeID: proj.ID,
		Name:    "project-docs",
	})
	if err != nil {
		t.Fatalf("DriveVolumeCreate: %v", err)
	}
	if _, err := fullClient.SkillSave(ctx, protocol.SkillSaveParams{
		Name:        "e2e-skill",
		Description: "Verifies skill listing over MCP",
		Scope:       "project",
		ProjectID:   proj.ID,
		Content:     "# E2E Skill\n",
	}); err != nil {
		t.Fatalf("SkillSave: %v", err)
	}

	// Spin up mcp.Server over io.Pipe backed by the real daemon client pinned to captain + proj.
	h := newServerHarness(t, mcp.Config{
		ThreadID:  captain.ID,
		ProjectID: proj.ID,
		Client:    fullClient,
	})

	// Handshake first.
	if resp := h.call("initialize", map[string]any{"protocolVersion": mcp.ProtocolVersion}); resp.Error != nil {
		t.Fatalf("initialize: %+v", resp.Error)
	}
	h.sendRaw(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// 1. Memory roundtrip: save -> list -> get -> forget -> list.
	saveRes, _ := h.callTool("capy_memory_save", map[string]any{
		"title":       "MCP Architecture",
		"description": "Stdio MCP server notes",
		"body":        "Line-delimited JSON-RPC 2.0 over stdio.",
	})
	savedMem := decodeToolJSON[protocol.MemoryTopic](t, saveRes)
	if savedMem.ID == "" || savedMem.ProjectID != proj.ID || savedMem.SourceThreadID != captain.ID {
		t.Fatalf("unexpected saved memory: %+v", savedMem)
	}

	listMemRes, _ := h.callTool("capy_memory_list", map[string]any{"query": "Architecture"})
	memList := decodeToolJSON[protocol.MemoryListResult](t, listMemRes)
	if len(memList.Topics) != 1 || memList.Topics[0].ID != savedMem.ID {
		t.Fatalf("unexpected memory list: %+v", memList.Topics)
	}

	getMemRes, _ := h.callTool("capy_memory_get", map[string]any{"id": savedMem.ID})
	gotMem := decodeToolJSON[protocol.MemoryTopic](t, getMemRes)
	if gotMem.Body != "Line-delimited JSON-RPC 2.0 over stdio." {
		t.Fatalf("unexpected memory body: %q", gotMem.Body)
	}

	forgetRes, _ := h.callTool("capy_memory_forget", map[string]any{"id": savedMem.ID})
	forgottenMem := decodeToolJSON[protocol.MemoryTopic](t, forgetRes)
	if !forgottenMem.Forgotten {
		t.Fatalf("expected forgotten=true, got %+v", forgottenMem)
	}

	afterForgetRes, _ := h.callTool("capy_memory_list", map[string]any{"query": "Architecture"})
	afterForget := decodeToolJSON[protocol.MemoryListResult](t, afterForgetRes)
	if len(afterForget.Topics) != 0 {
		t.Fatalf("expected forgotten topic hidden by default, got %+v", afterForget.Topics)
	}

	// Nonexistent memory ID surfaces as MCP tool execution error (isError=true), not JSON-RPC protocol error.
	missingMemRes, missingRPC := h.callTool("capy_memory_get", map[string]any{"id": "mem_missing"})
	if missingRPC.Error != nil {
		t.Fatalf("expected MCP tool execution error, got JSON-RPC error %+v", missingRPC.Error)
	}
	if !missingMemRes.IsError {
		t.Fatalf("expected isError=true for missing memory, got %+v", missingMemRes)
	}

	// 2. Issues roundtrip: create -> list -> update -> comment.
	createIssRes, _ := h.callTool("capy_issue_create", map[string]any{
		"title":       "Wire capy mcp into CLI",
		"description": "Expose Capy tools over stdio.",
		"priority":    2,
	})
	createdIss := decodeToolJSON[protocol.Issue](t, createIssRes)
	if createdIss.ID == "" || createdIss.ProjectID != proj.ID || createdIss.Priority != protocol.IssuePriorityHigh {
		t.Fatalf("unexpected created issue: %+v", createdIss)
	}

	listIssRes, _ := h.callTool("capy_issue_list", map[string]any{"query": "capy mcp"})
	issList := decodeToolJSON[protocol.IssueListResult](t, listIssRes)
	if len(issList.Issues) != 1 || issList.Issues[0].ID != createdIss.ID {
		t.Fatalf("unexpected issue list: %+v", issList.Issues)
	}

	updIssRes, _ := h.callTool("capy_issue_update", map[string]any{
		"id":       createdIss.ID,
		"title":    "Wire capy mcp into CLI & Codex",
		"priority": 1,
	})
	updatedIss := decodeToolJSON[protocol.Issue](t, updIssRes)
	if updatedIss.Title != "Wire capy mcp into CLI & Codex" || updatedIss.Priority != protocol.IssuePriorityUrgent {
		t.Fatalf("unexpected updated issue: %+v", updatedIss)
	}

	commentRes, _ := h.callTool("capy_issue_comment", map[string]any{
		"issueId": createdIss.ID,
		"body":    "Verified over MCP roundtrip.",
	})
	comment := decodeToolJSON[protocol.IssueComment](t, commentRes)
	if comment.IssueID != createdIss.ID || comment.Author != "agent" || comment.Body != "Verified over MCP roundtrip." {
		t.Fatalf("unexpected comment: %+v", comment)
	}

	// 3. Drive roundtrip: volumes -> write -> tree -> read.
	volsRes, _ := h.callTool("capy_drive_volumes", map[string]any{"scope": "project", "scopeId": proj.ID})
	volsList := decodeToolJSON[protocol.DriveVolumeListResult](t, volsRes)
	if len(volsList.Volumes) != 1 || volsList.Volumes[0].ID != vol.ID {
		t.Fatalf("unexpected drive volumes: %+v", volsList.Volumes)
	}

	writeRes, _ := h.callTool("capy_drive_write", map[string]any{
		"volumeId": vol.ID,
		"path":     "notes/spec.md",
		"content":  "# Capy MCP Spec\nReady.\n",
		"message":  "initial spec",
	})
	entry := decodeToolJSON[protocol.DriveEntry](t, writeRes)
	if entry.Path != "notes/spec.md" {
		t.Fatalf("unexpected drive entry: %+v", entry)
	}

	treeRes, _ := h.callTool("capy_drive_tree", map[string]any{"volumeId": vol.ID, "prefix": "notes/"})
	tree := decodeToolJSON[protocol.DriveTreeResult](t, treeRes)
	if len(tree.Entries) != 1 || tree.Entries[0].Path != "notes/spec.md" {
		t.Fatalf("unexpected drive tree: %+v", tree.Entries)
	}

	readRes, _ := h.callTool("capy_drive_read", map[string]any{"volumeId": vol.ID, "path": "notes/spec.md"})
	fileContent := decodeToolJSON[protocol.FileContent](t, readRes)
	if fileContent.Content != "# Capy MCP Spec\nReady.\n" {
		t.Fatalf("unexpected drive read content: %q", fileContent.Content)
	}

	// 4. Todos roundtrip: get (empty) -> set -> get.
	todosEmptyRes, _ := h.callTool("capy_todos_get", map[string]any{})
	todosEmpty := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosEmptyRes)
	if todosEmpty.ThreadID != captain.ID || len(todosEmpty.Todos) != 0 {
		t.Fatalf("expected empty todos for captain, got %+v", todosEmpty)
	}

	todosSetRes, _ := h.callTool("capy_todos_set", map[string]any{
		"todos": []map[string]any{
			{"title": "Implement server", "status": "completed"},
			{"id": "t-tests", "title": "Run race tests", "status": "in_progress"},
		},
	})
	todosAfterSet := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosSetRes)
	if len(todosAfterSet.Todos) != 2 || todosAfterSet.Todos[0].ID != "todo-1" || todosAfterSet.Todos[1].ID != "t-tests" {
		t.Fatalf("unexpected todos after set: %+v", todosAfterSet.Todos)
	}

	todosGetRes, _ := h.callTool("capy_todos_get", map[string]any{})
	todosReloaded := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosGetRes)
	if !reflect.DeepEqual(todosReloaded.Todos, todosAfterSet.Todos) {
		t.Fatalf("todos mismatch after reload: got %+v want %+v", todosReloaded.Todos, todosAfterSet.Todos)
	}

	// 5. Full Crew orchestration roundtrip: spawn (+prompt) -> wait -> read -> message -> wait -> list -> stop + ownership guard.
	spawnRes, _ := h.callTool("capy_crew_spawn", map[string]any{
		"title":  "Subagent Worker",
		"kind":   "subagent",
		"prompt": "Say hello from crew worker",
	})
	spawned := decodeToolJSON[struct {
		Thread struct {
			ID             string                `json:"id"`
			Title          string                `json:"title"`
			Status         protocol.ThreadStatus `json:"status"`
			ProjectID      string                `json:"projectId"`
			ParentThreadID string                `json:"parentThreadId"`
			CaptainID      string                `json:"captainId"`
			ProviderID     string                `json:"providerId"`
			ModelID        string                `json:"modelId"`
		} `json:"thread"`
		Started bool   `json:"started"`
		RunID   string `json:"runId"`
	}](t, spawnRes)
	if spawned.Thread.ID == "" || spawned.Thread.ParentThreadID != captain.ID || spawned.Thread.CaptainID != captain.ID || spawned.Thread.ProjectID != proj.ID {
		t.Fatalf("unexpected spawned crew thread: %+v", spawned)
	}
	if !spawned.Started {
		t.Fatalf("expected spawned crew thread with prompt to be started immediately: %+v", spawned)
	}

	waitRes, _ := h.callTool("capy_crew_wait", map[string]any{
		"thread_ids":      []string{spawned.Thread.ID},
		"timeout_seconds": 15,
	})
	waited := decodeToolJSON[struct {
		TimedOut bool `json:"timedOut"`
		Threads  []struct {
			Thread struct {
				ID     string                `json:"id"`
				Status protocol.ThreadStatus `json:"status"`
			} `json:"thread"`
			Settled                bool   `json:"settled"`
			NeedsAttention         bool   `json:"needsAttention"`
			LatestAssistantMessage string `json:"latestAssistantMessage"`
		} `json:"threads"`
	}](t, waitRes)
	if waited.TimedOut || len(waited.Threads) != 1 || !waited.Threads[0].Settled || waited.Threads[0].LatestAssistantMessage == "" {
		t.Fatalf("unexpected capy_crew_wait result: %+v", waited)
	}

	readCrewRes, _ := h.callTool("capy_crew_read", map[string]any{
		"thread_id": spawned.Thread.ID,
		"limit":     10,
	})
	crewRead := decodeToolJSON[struct {
		Thread struct {
			ID     string                `json:"id"`
			Status protocol.ThreadStatus `json:"status"`
		} `json:"thread"`
		Messages []protocol.Message `json:"messages"`
	}](t, readCrewRes)
	if crewRead.Thread.ID != spawned.Thread.ID || len(crewRead.Messages) < 2 {
		t.Fatalf("unexpected capy_crew_read result: %+v", crewRead)
	}

	msgCrewRes, _ := h.callTool("capy_crew_message", map[string]any{
		"thread_id": spawned.Thread.ID,
		"text":      "Follow-up crew instruction",
		"delivery":  "auto",
	})
	_ = decodeToolJSON[protocol.MessageSendResult](t, msgCrewRes)

	waitRes2, _ := h.callTool("capy_crew_wait", map[string]any{
		"thread_id":       spawned.Thread.ID,
		"timeout_seconds": 15,
	})
	waited2 := decodeToolJSON[struct {
		TimedOut bool `json:"timedOut"`
		Threads  []struct {
			Settled                bool   `json:"settled"`
			LatestAssistantMessage string `json:"latestAssistantMessage"`
		} `json:"threads"`
	}](t, waitRes2)
	if waited2.TimedOut || len(waited2.Threads) != 1 || !waited2.Threads[0].Settled {
		t.Fatalf("unexpected second capy_crew_wait result: %+v", waited2)
	}

	crewRes, _ := h.callTool("capy_crew_list", map[string]any{})
	crewList := decodeToolJSON[struct {
		ThreadID  string `json:"threadId"`
		CaptainID string `json:"captainId"`
		Crew      []struct {
			ID         string                `json:"id"`
			Title      string                `json:"title"`
			Status     protocol.ThreadStatus `json:"status"`
			ProviderID string                `json:"providerId"`
			ModelID    string                `json:"modelId"`
		} `json:"crew"`
	}](t, crewRes)
	if crewList.CaptainID != captain.ID || len(crewList.Crew) != 1 || crewList.Crew[0].ID != spawned.Thread.ID {
		t.Fatalf("unexpected crew list: %+v", crewList)
	}

	stopCrewRes, _ := h.callTool("capy_crew_stop", map[string]any{
		"thread_id": spawned.Thread.ID,
		"teardown":  true,
	})
	stopped := decodeToolJSON[struct {
		OK     bool `json:"ok"`
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}](t, stopCrewRes)
	if !stopped.OK || stopped.Thread.ID != spawned.Thread.ID {
		t.Fatalf("unexpected capy_crew_stop result: %+v", stopped)
	}

	// Ownership guard: unrelated thread cannot be messaged, read, or stopped.
	unrelated, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID: proj.ID,
		Title:     "Unrelated Thread",
	})
	if err != nil {
		t.Fatalf("create unrelated thread: %v", err)
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"capy_crew_read", map[string]any{"thread_id": unrelated.ID}},
		{"capy_crew_message", map[string]any{"thread_id": unrelated.ID, "text": "nope"}},
		{"capy_crew_stop", map[string]any{"thread_id": unrelated.ID}},
	} {
		res, rpcRes := h.callTool(tc.tool, tc.args)
		if rpcRes.Error != nil {
			t.Fatalf("%s on unrelated thread returned RPC error %+v, want tool isError", tc.tool, rpcRes.Error)
		}
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "not a crew or child thread") {
			t.Fatalf("%s on unrelated thread expected ownership error, got %+v", tc.tool, res)
		}
	}

	// 6. Extended Capy orchestration tools: captain_*, subagent_*, thread_*, wait, automation_*, memory_supersede, clarify_questions, message_agent.
	capCreateRes, _ := h.callTool("capy_captain_create", map[string]any{
		"name":        "Reliability Captain",
		"alias":       "rel",
		"description": "Owns reliability",
	})
	newCap := decodeToolJSON[protocol.Thread](t, capCreateRes)
	if newCap.ID == "" || newCap.Kind != protocol.ThreadKindCaptain {
		t.Fatalf("unexpected capy_captain_create result: %+v", newCap)
	}

	capListRes, _ := h.callTool("capy_captain_list", map[string]any{"search": "Reliability"})
	capList := decodeToolJSON[protocol.CaptainListResult](t, capListRes)
	if len(capList.Captains) != 1 || capList.Captains[0].ID != newCap.ID {
		t.Fatalf("unexpected capy_captain_list result: %+v", capList)
	}

	capStatusRes, _ := h.callTool("capy_captain_status", map[string]any{"captain": "this"})
	capStatus := decodeToolJSON[struct {
		Captain struct {
			ID string `json:"id"`
		} `json:"captain"`
		Crew struct {
			Total int `json:"total"`
		} `json:"crew"`
	}](t, capStatusRes)
	if capStatus.Captain.ID != captain.ID || capStatus.Crew.Total != 1 {
		t.Fatalf("unexpected capy_captain_status result: %+v", capStatus)
	}

	subCreateRes, _ := h.callTool("capy_subagent_create", map[string]any{
		"title": "Research Subagent",
	})
	subCreated := decodeToolJSON[struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}](t, subCreateRes)
	if subCreated.Thread.ID == "" {
		t.Fatalf("expected subagent thread ID, got %+v", subCreated)
	}

	subListRes, _ := h.callTool("capy_subagent_list", map[string]any{})
	subList := decodeToolJSON[struct {
		Subagents []struct {
			ID string `json:"id"`
		} `json:"subagents"`
	}](t, subListRes)
	if len(subList.Subagents) < 2 {
		t.Fatalf("expected at least 2 subagents, got %+v", subList.Subagents)
	}

	subStopRes, _ := h.callTool("capy_subagent_stop", map[string]any{"thread_id": subCreated.Thread.ID})
	subStopped := decodeToolJSON[struct {
		Count int `json:"count"`
	}](t, subStopRes)
	if subStopped.Count != 1 {
		t.Fatalf("unexpected capy_subagent_stop result: %+v", subStopped)
	}

	crewRemRes, _ := h.callTool("capy_crew_remove", map[string]any{
		"thread_id": subCreated.Thread.ID,
		"reason":    "completed research",
	})
	crewRemoved := decodeToolJSON[struct {
		Removed []string `json:"removed"`
	}](t, crewRemRes)
	if len(crewRemoved.Removed) != 1 || crewRemoved.Removed[0] != subCreated.Thread.ID {
		t.Fatalf("unexpected capy_crew_remove result: %+v", crewRemoved)
	}

	// Thread list, get, rename, archive, and capy_wait.
	thListRes, _ := h.callTool("capy_thread_list", map[string]any{"project_id": proj.ID, "include_subagents": true})
	thList := decodeToolJSON[protocol.ThreadListResult](t, thListRes)
	if len(thList.Threads) == 0 {
		t.Fatalf("expected threads in capy_thread_list")
	}

	thRenRes, _ := h.callTool("capy_thread_rename", map[string]any{
		"thread_id": subCreated.Thread.ID,
		"title":     "Renamed Subagent",
	})
	renamedTh := decodeToolJSON[protocol.Thread](t, thRenRes)
	if renamedTh.Title != "Renamed Subagent" || !renamedTh.TitleCustom {
		t.Fatalf("unexpected capy_thread_rename result: %+v", renamedTh)
	}

	thGetRes, _ := h.callTool("capy_thread_get", map[string]any{"thread_id": subCreated.Thread.ID})
	gotTh := decodeToolJSON[struct {
		Thread protocol.Thread `json:"thread"`
	}](t, thGetRes)
	if gotTh.Thread.Title != "Renamed Subagent" {
		t.Fatalf("unexpected capy_thread_get result: %+v", gotTh)
	}

	thArchRes, _ := h.callTool("capy_thread_archive", map[string]any{"thread_id": subCreated.Thread.ID, "archived": true})
	archTh := decodeToolJSON[protocol.Thread](t, thArchRes)
	if !archTh.Archived {
		t.Fatalf("expected archived=true, got %+v", archTh)
	}

	genWaitRes, _ := h.callTool("capy_wait", map[string]any{
		"thread_ids":       []string{spawned.Thread.ID},
		"duration_seconds": 5,
		"return_when":      "any",
	})
	genWait := decodeToolJSON[struct {
		Waited   bool `json:"waited"`
		TimedOut bool `json:"timedOut"`
		Threads  []struct {
			Settled bool `json:"settled"`
		} `json:"threads"`
	}](t, genWaitRes)
	if !genWait.Waited || genWait.TimedOut || len(genWait.Threads) != 1 || !genWait.Threads[0].Settled {
		t.Fatalf("unexpected capy_wait result: %+v", genWait)
	}

	// Automations: create defaults enabled=false, list, trigger.
	autoCreateRes, _ := h.callTool("capy_automation_create", map[string]any{
		"name":      "Nightly Health Check",
		"prompt":    "Summarize test health",
		"cron_expr": "0 9 * * *",
	})
	createdAuto := decodeToolJSON[protocol.Automation](t, autoCreateRes)
	if createdAuto.ID == "" || createdAuto.Enabled {
		t.Fatalf("expected automation created with enabled=false by default, got %+v", createdAuto)
	}
	autoListRes, _ := h.callTool("capy_automation_list", map[string]any{})
	autoList := decodeToolJSON[protocol.AutomationListResult](t, autoListRes)
	if len(autoList.Automations) != 1 || autoList.Automations[0].ID != createdAuto.ID {
		t.Fatalf("unexpected capy_automation_list result: %+v", autoList)
	}
	autoTrigRes, _ := h.callTool("capy_automation_trigger", map[string]any{"id": createdAuto.ID})
	autoRun := decodeToolJSON[protocol.AutomationRun](t, autoTrigRes)
	if autoRun.AutomationID != createdAuto.ID {
		t.Fatalf("unexpected capy_automation_trigger result: %+v", autoRun)
	}

	// Memory supersede.
	mem2Res, _ := h.callTool("capy_memory_save", map[string]any{
		"title": "Temp Auth Rule",
		"body":  "Always check bearer tokens.",
	})
	mem2 := decodeToolJSON[protocol.MemoryTopic](t, mem2Res)
	supRes, _ := h.callTool("capy_memory_supersede", map[string]any{
		"id":            mem2.ID,
		"superseded_by": ".capy/rules/auth.md",
	})
	sup := decodeToolJSON[struct {
		Topic        protocol.MemoryTopic `json:"topic"`
		SupersededBy string               `json:"supersededBy"`
		Retired      bool                 `json:"retired"`
	}](t, supRes)
	if !sup.Retired || !sup.Topic.Forgotten || sup.SupersededBy != ".capy/rules/auth.md" || !strings.Contains(sup.Topic.Body, "superseded-by: .capy/rules/auth.md") {
		t.Fatalf("unexpected capy_memory_supersede result: %+v", sup)
	}

	// Clarify questions: creates live RuntimeRequest and unblocks when user resolves it via daemon RPC.
	resolveDone := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, rerr := fullClient.RequestList(ctx, protocol.RequestListParams{
				ThreadID: captain.ID,
				Status:   protocol.RequestStatusPending,
			})
			if rerr == nil && reqs != nil && len(reqs.Requests) > 0 {
				_, rerr = fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
					ID: reqs.Requests[0].ID,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "submit",
						Answers:  map[string][]string{"q-1": {"opt-2"}},
						Note:     "Use Postgres",
					},
				})
				resolveDone <- rerr
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		resolveDone <- context.DeadlineExceeded
	}()

	clarifyRes, _ := h.callTool("capy_clarify_questions", map[string]any{
		"title": "Database Choice",
		"questions": []map[string]any{
			{
				"question": "Which database should we target?",
				"options":  []string{"SQLite", "Postgres"},
			},
		},
		"timeout_seconds": 10,
	})
	if err := <-resolveDone; err != nil {
		t.Fatalf("background RequestResolve failed: %v", err)
	}
	clarified := decodeToolJSON[struct {
		Status   protocol.RuntimeRequestStatus `json:"status"`
		Decision string                        `json:"decision"`
		Answers  map[string][]string           `json:"answers"`
		Note     string                        `json:"note"`
	}](t, clarifyRes)
	if clarified.Status != protocol.RequestStatusResolved || clarified.Decision != "submit" || len(clarified.Answers["q-1"]) != 1 || clarified.Answers["q-1"][0] != "opt-2" {
		t.Fatalf("unexpected capy_clarify_questions result: %+v", clarified)
	}

	// Upward capy_message_agent from crew thread -> parent Captain (omitted 'to').
	crewHarness := newServerHarness(t, mcp.Config{
		ThreadID:  spawned.Thread.ID,
		ProjectID: proj.ID,
		Client:    fullClient,
	})
	upwardRes, _ := crewHarness.callTool("capy_message_agent", map[string]any{
		"message": "Finished task and verified all tests.",
		"state":   "final",
	})
	upward := decodeToolJSON[struct {
		FromThreadID string `json:"fromThreadId"`
		ToThreadID   string `json:"toThreadId"`
		Upward       bool   `json:"upward"`
		State        string `json:"state"`
	}](t, upwardRes)
	if !upward.Upward || upward.FromThreadID != spawned.Thread.ID || upward.ToThreadID != captain.ID || upward.State != "final" {
		t.Fatalf("unexpected upward capy_message_agent result: %+v", upward)
	}

	// 7. Workspace tools: skills_list & ports_list.
	skillsRes, _ := h.callTool("capy_skills_list", map[string]any{"scope": "project"})
	skills := decodeToolJSON[protocol.SkillListResult](t, skillsRes)
	foundSkill := false
	for _, sk := range skills.Skills {
		if sk.Name == "e2e-skill" {
			foundSkill = true
			break
		}
	}
	if !foundSkill {
		t.Fatalf("expected e2e-skill in capy_skills_list, got %+v", skills.Skills)
	}

	portsRes, _ := h.callTool("capy_ports_list", map[string]any{})
	_ = decodeToolJSON[protocol.PortsListResult](t, portsRes)
}

func TestMCP_RunStdioWithIO_AgentScopedToken(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)

	// Seed a project, thread, and drive volume with full scope before launching RunStdioWithIO
	// (which connects using ipc-token-agent from dataDir).
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Agent Scope Project",
		Code:     "AGNT",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID: proj.ID,
		Title:     "Agent Thread",
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	vol, err := fullClient.DriveVolumeCreate(ctx, protocol.DriveVolumeCreateParams{
		Scope:   protocol.DriveScopeProject,
		ScopeID: proj.ID,
		Name:    "agent-vol",
	})
	if err != nil {
		t.Fatalf("DriveVolumeCreate: %v", err)
	}

	h := newRunStdioHarness(t, dataDir, th.ID, proj.ID)

	if resp := h.call("initialize", map[string]any{"protocolVersion": mcp.ProtocolVersion}); resp.Error != nil {
		t.Fatalf("initialize via RunStdioWithIO: %+v", resp.Error)
	}

	// Verify agent-scoped tools work end-to-end via daemon.json + ipc-token-agent.
	memSaveRes, _ := h.callTool("capy_memory_save", map[string]any{
		"title": "Agent Scoped Fact",
		"body":  "Saved using ipc-token-agent.",
	})
	saved := decodeToolJSON[protocol.MemoryTopic](t, memSaveRes)
	if saved.SourceThreadID != th.ID || saved.ProjectID != proj.ID {
		t.Fatalf("unexpected agent-saved memory: %+v", saved)
	}

	issRes, _ := h.callTool("capy_issue_create", map[string]any{
		"title": "Agent Issue",
	})
	iss := decodeToolJSON[protocol.Issue](t, issRes)
	if iss.ProjectID != proj.ID {
		t.Fatalf("unexpected agent-created issue: %+v", iss)
	}

	dwRes, _ := h.callTool("capy_drive_write", map[string]any{
		"volumeId": vol.ID,
		"path":     "hello.txt",
		"content":  "agent-write",
	})
	_ = decodeToolJSON[protocol.DriveEntry](t, dwRes)

	drRes, _ := h.callTool("capy_drive_read", map[string]any{
		"volumeId": vol.ID,
		"path":     "hello.txt",
	})
	fc := decodeToolJSON[protocol.FileContent](t, drRes)
	if fc.Content != "agent-write" {
		t.Fatalf("unexpected drive content: %q", fc.Content)
	}

	todosRes, _ := h.callTool("capy_todos_get", map[string]any{})
	todosOut := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosRes)
	if todosOut.ThreadID != th.ID {
		t.Fatalf("unexpected threadId: %q", todosOut.ThreadID)
	}

	// Verify newly added ScopeAgent RPCs also succeed via ipc-token-agent!
	todosSetRes, _ := h.callTool("capy_todos_set", map[string]any{
		"todos": []map[string]any{{"title": "Verify agent scope", "status": "completed"}},
	})
	_ = decodeToolJSON[map[string]any](t, todosSetRes)

	volsRes, _ := h.callTool("capy_drive_volumes", map[string]any{"scope": "project", "scopeId": proj.ID})
	vols := decodeToolJSON[protocol.DriveVolumeListResult](t, volsRes)
	if len(vols.Volumes) != 1 || vols.Volumes[0].ID != vol.ID {
		t.Fatalf("expected agent-scoped drive volumes, got %+v", vols)
	}

	autoRes, _ := h.callTool("capy_automation_create", map[string]any{
		"name":   "Agent Proposed Automation",
		"prompt": "Check CI",
	})
	auto := decodeToolJSON[protocol.Automation](t, autoRes)
	if auto.Enabled {
		t.Fatalf("expected enabled=false by default for agent automation, got %+v", auto)
	}

	forgetRes, _ := h.callTool("capy_memory_forget", map[string]any{"id": saved.ID})
	forgotten := decodeToolJSON[protocol.MemoryTopic](t, forgetRes)
	if !forgotten.Forgotten {
		t.Fatalf("expected forgotten=true via agent token, got %+v", forgotten)
	}

	// Clean EOF stops RunStdioWithIO cleanly.
	if err := h.inW.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	select {
	case <-h.doneCh:
		if h.doneErr != nil {
			t.Fatalf("RunStdioWithIO returned error on EOF: %v", h.doneErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunStdioWithIO did not exit cleanly on EOF")
	}
}
