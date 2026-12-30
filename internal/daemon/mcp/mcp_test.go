package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/sandboxgithub"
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
	return startTestDaemonIn(t, nil)
}

func startTestDaemonIn(t *testing.T, sandbox *sandboxgithub.Setup) (*server.Server, string) {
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

		SandboxGitHub: sandbox,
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

// connectAgentClient connects as `nova mcp` does for the agent of a thread.
func connectAgentClient(t *testing.T, srv *server.Server, threadID string) *client.Client {
	t.Helper()
	c, err := client.New(client.Options{
		StaticConfig: &protocol.BootstrapConfig{
			HTTPURL: srv.URL(), WSURL: srv.WSURL(), Token: srv.Tokens().Agent,
			Scope: protocol.ScopeAgent, ProtocolVersion: protocol.ProtocolVersion,
		},
		ExtraHeaders: map[string]string{lifecycle.AgentThreadHeader: lifecycle.AgentThreadProof(threadID, srv.Tokens().Full)},
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestMCP_StdioProvesItsThread(t *testing.T) {
	ctx := t.Context()
	srv, dataDir := startTestDaemon(t)
	user := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	for mode, allowed := range map[protocol.PermissionMode]bool{protocol.PermissionFullAccess: true, protocol.PermissionSupervised: false} {
		th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Caller", PermissionMode: mode})
		if err != nil {
			t.Fatal(err)
		}
		in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"automation_create","arguments":{"name":"N","prompt":"P","permission_mode":"full_access"}}}` + "\n")
		var out bytes.Buffer
		if err := mcp.RunStdioWithIO(ctx, dataDir, th.ID, "", in, &out); err != nil {
			t.Fatal(err)
		}
		if got := !strings.Contains(out.String(), "forbidden"); got != allowed {
			t.Errorf("%s agent creates a full_access automation: allowed=%v: %s", mode, got, out.String())
		}
	}
	autos, err := user.AutomationList(ctx, protocol.AutomationListParams{})
	if err != nil || len(autos.Automations) != 1 || autos.Automations[0].PermissionMode != protocol.PermissionFullAccess {
		t.Fatalf("automations: %+v, %v", autos, err)
	}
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

	// 3a. tools/list in default deferred mode returns the 8 eager core tools with valid JSON Schema.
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

	expectedEagerTools := []string{
		"tool_search",
		"tool_call",
		"todos_set",
		"clarify_questions",
		"thread_get",
		"reply_actions",
		"request_credentials",
		"thread_read_item",
		"show_visual",
		"html_preview",
		"html_render",
		"show_image",
	}
	gotEagerNames := make([]string, 0, len(listResult.Tools))
	for _, tool := range listResult.Tools {
		gotEagerNames = append(gotEagerNames, tool.Name)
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
	if !reflect.DeepEqual(gotEagerNames, expectedEagerTools) {
		t.Fatalf("deferred tools/list names = %v, want %v", gotEagerNames, expectedEagerTools)
	}

	// 3b. tools/list with ExposeAllTools=true returns all 57 built-in tools with valid JSON Schema.
	allH := newServerHarness(t, mcp.Config{
		ThreadID:       "thr_unit",
		ProjectID:      "proj_unit",
		ExposeAllTools: true,
	})
	allListResp := allH.call("tools/list", nil)
	if allListResp.Error != nil {
		t.Fatalf("ExposeAllTools tools/list error: %+v", allListResp.Error)
	}
	var allListResult struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(allListResp.Result, &allListResult); err != nil {
		t.Fatalf("decode ExposeAllTools tools/list: %v", err)
	}

	expectedTools := []string{
		"tool_search",
		"tool_call",
		"memory_list",
		"memory_get",
		"memory_save",
		"memory_forget",
		"issue_list",
		"issue_create",
		"issue_update",
		"issue_comment",
		"drive_volumes",
		"drive_create_volume",
		"drive_tree",
		"drive_read",
		"drive_write",
		"todos_get",
		"todos_set",
		"crew_list",
		"crew_spawn",
		"crew_message",
		"crew_read",
		"crew_wait",
		"crew_stop",
		"ports_list",
		"skills_list",
		"clarify_questions",
		"message_agent",
		"captain_create",
		"captain_list",
		"captain_status",
		"crew_remove",
		"subagent_list",
		"subagent_draft",
		"subagent_start",
		"subagent_create",
		"subagent_message",
		"subagent_read",
		"subagent_stop",
		"subagent_diff",
		"subagent_open_pr",
		"thread_list",
		"thread_get",
		"thread_rename",
		"thread_archive",
		"wait",
		"pr_list",
		"pr_overview",
		"pr_checks",
		"pr_comments",
		"pr_comment",
		"automation_list",
		"automation_create",
		"automation_update",
		"automation_trigger",
		"memory_supersede",
		"pr_autopilot_status",
		"pr_autopilot_set",
		"pr_autopilot_trigger",
		"reply_actions",
		"host_list",
		"sandbox_providers",
		"sandbox_list",
		"sandbox_create",
		"sandbox_start",
		"sandbox_stop",
		"request_credentials",
		"thread_read_item",
		"show_visual",
		"html_preview",
		"html_render",
		"show_image",
		"artifact_list",
		"artifact_save",
		"artifact_attach_pr",
		"provider_capabilities",
		"pool_status",
	}
	if len(expectedTools) != 76 {
		t.Fatalf("expectedTools count = %d, want 76", len(expectedTools))
	}
	gotNames := make([]string, 0, len(allListResult.Tools))
	for _, tool := range allListResult.Tools {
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
		t.Fatalf("ExposeAllTools tools/list names = %v, want %v", gotNames, expectedTools)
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

	_, unknownToolResp := h.callTool("nova_does_not_exist", map[string]any{})
	if unknownToolResp.Error == nil || unknownToolResp.Error.Code != mcp.JSONRPCInvalidParams {
		t.Fatalf("expected invalid params %d for unknown tool, got %+v", mcp.JSONRPCInvalidParams, unknownToolResp.Error)
	}

	nonObjArgsResp := h.call("tools/call", map[string]any{
		"name":      "memory_list",
		"arguments": []string{"not", "an", "object"},
	})
	if nonObjArgsResp.Error == nil || nonObjArgsResp.Error.Code != mcp.JSONRPCInvalidParams {
		t.Fatalf("expected invalid params %d for array arguments, got %+v", mcp.JSONRPCInvalidParams, nonObjArgsResp.Error)
	}

	invalidCases := []struct {
		name string
		args map[string]any
	}{
		{"memory_get", map[string]any{}},
		{"memory_save", map[string]any{"title": "only title"}},
		{"memory_list", map[string]any{"scope": "bogus"}},
		{"issue_create", map[string]any{"description": "no title"}},
		{"issue_create", map[string]any{"title": "bad prio", "priority": 9}},
		{"issue_comment", map[string]any{"issueId": "iss_1"}},
		{"drive_write", map[string]any{"volumeId": "vol_1", "path": "a.txt"}},
		{"todos_set", map[string]any{}},
		{"todos_set", map[string]any{"todos": []map[string]any{{"title": "x", "status": "bogus"}}}},
		{"crew_spawn", map[string]any{}},
		{"crew_spawn", map[string]any{"title": "x", "kind": "captain"}},
		{"crew_message", map[string]any{}},
		{"crew_message", map[string]any{"thread_id": "thr_1"}},
		{"crew_message", map[string]any{"thread_id": "thr_1", "text": "hi", "delivery": "invalid"}},
		{"crew_read", map[string]any{}},
		{"crew_read", map[string]any{"thread_id": "thr_1", "limit": 999}},
		{"crew_wait", map[string]any{"timeout_seconds": 9999}},
		{"crew_stop", map[string]any{}},
		{"clarify_questions", map[string]any{"questions": []any{}}},
		{"message_agent", map[string]any{"state": "invalid", "message": "hi"}},
		{"captain_create", map[string]any{}},
		{"crew_remove", map[string]any{}},
		{"subagent_stop", map[string]any{}},
		{"thread_rename", map[string]any{}},
		{"wait", map[string]any{}},
		{"pr_overview", map[string]any{"number": 0}},
		{"automation_create", map[string]any{"name": "only name"}},
		{"automation_update", map[string]any{"name": "no id"}},
		{"automation_update", map[string]any{"id": "auto_1"}},
		{"automation_update", map[string]any{"id": "auto_1", "prompt": "  "}},
		{"automation_create", map[string]any{"name": "n", "prompt": "p", "permission_mode": "root"}},
		{"automation_update", map[string]any{"id": "auto_1", "permission_mode": "root"}},
		{"memory_supersede", map[string]any{"id": "mem_1"}},
		{"reply_actions", map[string]any{}},
		{"reply_actions", map[string]any{"actions": []any{}}},
		{"reply_actions", map[string]any{"actions": []map[string]any{{"label": "Go", "prompt": "Do it", "target": "captain"}}}},
		{"reply_actions", map[string]any{"actions": []map[string]any{{"label": "Go", "target": "thread"}}}},
		{"reply_actions", map[string]any{"actions": []map[string]any{{"prompt": "Do it", "target": "subagent"}}}},
		{"host_list", map[string]any{"kind": "bogus"}},
		{"sandbox_list", map[string]any{"provider_id": "bogus"}},
		{"sandbox_create", map[string]any{}},
		{"sandbox_create", map[string]any{"provider_id": "bogus"}},
		{"sandbox_start", map[string]any{}},
		{"sandbox_start", map[string]any{"sandbox_id": "sbx_1", "provider_id": "bogus"}},
		{"sandbox_stop", map[string]any{}},
		{"sandbox_stop", map[string]any{"sandbox_id": "sbx_1", "provider_id": "bogus"}},
		{"request_credentials", map[string]any{}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []any{}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "1BAD"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "BAD-NAME"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "ENV"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "env"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "claude.env"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "API_KEY"}, {"name": "api_key"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "API_KEY", "url": "http://insecure.example.com"}}}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "API_KEY"}}, "scope": "workspace"}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "API_KEY"}}, "env_file": "../escape.env"}},
		{"request_credentials", map[string]any{"reason": "Need key", "fields": []map[string]any{{"name": "API_KEY"}}, "timeout_seconds": 9999}},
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
		"nova": mcp.BuiltinNovaServerSpec(
			`/Applications/Glitched Nova "Local"\bin/nova`,
			`/tmp/nova data`,
			"thr_123",
			"proj_456",
		),
		"my server.v2": {
			Transport: protocol.MCPTransportStdio,
			Command:   "/usr/local/bin/node",
			Args:      []string{"server.js", "--note", "line1\nline2\t\"quoted\"\\end\x01"},
			Cwd:       `/Users/dev/my "proj"`,
			Env: map[string]string{
				"API_KEY": "sec\"ret\\val",
				"PLAIN":   "ok",
				"DOT.KEY": "a\rb",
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
		"-c", `mcp_servers.my_server_v2.command="/usr/local/bin/node"`,
		"-c", `mcp_servers.my_server_v2.args=["server.js", "--note", "line1\nline2\t\"quoted\"\\end\u0001"]`,
		"-c", `mcp_servers.my_server_v2.cwd="/Users/dev/my \"proj\""`,
		"-c", `mcp_servers.my_server_v2.env={API_KEY = "sec\"ret\\val", "DOT.KEY" = "a\rb", PLAIN = "ok"}`,
		"-c", `mcp_servers.nova.command="/Applications/Glitched Nova \"Local\"\\bin/nova"`,
		"-c", `mcp_servers.nova.args=["mcp", "--data-dir", "/tmp/nova data", "--thread", "thr_123", "--project", "proj_456"]`,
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
	if parsed.MCPServers["nova"]["command"] != `/Applications/Glitched Nova "Local"\bin/nova` {
		t.Fatalf("unexpected nova command in Claude JSON: %v", parsed.MCPServers["nova"]["command"])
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

	// Seed a Project, Captain thread, Drive volume, and Skill on the real novad server.
	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "MCP E2E Project",
		Code:     "MCPE",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	captain := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:      "Fleet Captain",
		ProjectID:  proj.ID,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		Meta:       protocol.CaptainMeta{Alias: "fleet"},
	})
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
	saveRes, _ := h.callTool("memory_save", map[string]any{
		"title":       "MCP Architecture",
		"description": "Stdio MCP server notes",
		"body":        "Line-delimited JSON-RPC 2.0 over stdio.",
	})
	savedMem := decodeToolJSON[protocol.MemoryTopic](t, saveRes)
	if savedMem.ID == "" || savedMem.ProjectID != proj.ID || savedMem.SourceThreadID != captain.ID {
		t.Fatalf("unexpected saved memory: %+v", savedMem)
	}

	listMemRes, _ := h.callTool("memory_list", map[string]any{"query": "Architecture"})
	memList := decodeToolJSON[protocol.MemoryListResult](t, listMemRes)
	if len(memList.Topics) != 1 || memList.Topics[0].ID != savedMem.ID {
		t.Fatalf("unexpected memory list: %+v", memList.Topics)
	}

	getMemRes, _ := h.callTool("memory_get", map[string]any{"id": savedMem.ID})
	gotMem := decodeToolJSON[protocol.MemoryTopic](t, getMemRes)
	if gotMem.Body != "Line-delimited JSON-RPC 2.0 over stdio." {
		t.Fatalf("unexpected memory body: %q", gotMem.Body)
	}

	forgetRes, _ := h.callTool("memory_forget", map[string]any{"id": savedMem.ID})
	forgottenMem := decodeToolJSON[protocol.MemoryTopic](t, forgetRes)
	if !forgottenMem.Forgotten {
		t.Fatalf("expected forgotten=true, got %+v", forgottenMem)
	}

	afterForgetRes, _ := h.callTool("memory_list", map[string]any{"query": "Architecture"})
	afterForget := decodeToolJSON[protocol.MemoryListResult](t, afterForgetRes)
	if len(afterForget.Topics) != 0 {
		t.Fatalf("expected forgotten topic hidden by default, got %+v", afterForget.Topics)
	}

	// Nonexistent memory ID surfaces as MCP tool execution error (isError=true), not JSON-RPC protocol error.
	missingMemRes, missingRPC := h.callTool("memory_get", map[string]any{"id": "mem_missing"})
	if missingRPC.Error != nil {
		t.Fatalf("expected MCP tool execution error, got JSON-RPC error %+v", missingRPC.Error)
	}
	if !missingMemRes.IsError {
		t.Fatalf("expected isError=true for missing memory, got %+v", missingMemRes)
	}

	// 2. Issues roundtrip: create -> list -> update -> comment.
	createIssRes, _ := h.callTool("issue_create", map[string]any{
		"title":       "Wire nova mcp into CLI",
		"description": "Expose Nova tools over stdio.",
		"priority":    2,
	})
	createdIss := decodeToolJSON[protocol.Issue](t, createIssRes)
	if createdIss.ID == "" || createdIss.ProjectID != proj.ID || createdIss.Priority != protocol.IssuePriorityHigh {
		t.Fatalf("unexpected created issue: %+v", createdIss)
	}

	listIssRes, _ := h.callTool("issue_list", map[string]any{"query": "nova mcp"})
	issList := decodeToolJSON[protocol.IssueListResult](t, listIssRes)
	if len(issList.Issues) != 1 || issList.Issues[0].ID != createdIss.ID {
		t.Fatalf("unexpected issue list: %+v", issList.Issues)
	}

	updIssRes, _ := h.callTool("issue_update", map[string]any{
		"id":       createdIss.ID,
		"title":    "Wire nova mcp into CLI & Codex",
		"priority": 1,
	})
	updatedIss := decodeToolJSON[protocol.Issue](t, updIssRes)
	if updatedIss.Title != "Wire nova mcp into CLI & Codex" || updatedIss.Priority != protocol.IssuePriorityUrgent {
		t.Fatalf("unexpected updated issue: %+v", updatedIss)
	}

	commentRes, _ := h.callTool("issue_comment", map[string]any{
		"issueId": createdIss.ID,
		"body":    "Verified over MCP roundtrip.",
	})
	comment := decodeToolJSON[protocol.IssueComment](t, commentRes)
	if comment.IssueID != createdIss.ID || comment.Author != "agent" || comment.Body != "Verified over MCP roundtrip." {
		t.Fatalf("unexpected comment: %+v", comment)
	}

	// 3. Drive roundtrip: volumes -> write -> tree -> read.
	volsRes, _ := h.callTool("drive_volumes", map[string]any{"scope": "project", "scopeId": proj.ID})
	volsList := decodeToolJSON[protocol.DriveVolumeListResult](t, volsRes)
	if len(volsList.Volumes) != 1 || volsList.Volumes[0].ID != vol.ID {
		t.Fatalf("unexpected drive volumes: %+v", volsList.Volumes)
	}

	writeRes, _ := h.callTool("drive_write", map[string]any{
		"volumeId": vol.ID,
		"path":     "notes/spec.md",
		"content":  "# Nova MCP Spec\nReady.\n",
		"message":  "initial spec",
	})
	entry := decodeToolJSON[protocol.DriveEntry](t, writeRes)
	if entry.Path != "notes/spec.md" {
		t.Fatalf("unexpected drive entry: %+v", entry)
	}

	treeRes, _ := h.callTool("drive_tree", map[string]any{"volumeId": vol.ID, "prefix": "notes/"})
	tree := decodeToolJSON[protocol.DriveTreeResult](t, treeRes)
	if len(tree.Entries) != 1 || tree.Entries[0].Path != "notes/spec.md" {
		t.Fatalf("unexpected drive tree: %+v", tree.Entries)
	}

	readRes, _ := h.callTool("drive_read", map[string]any{"volumeId": vol.ID, "path": "notes/spec.md"})
	fileContent := decodeToolJSON[protocol.FileContent](t, readRes)
	if fileContent.Content != "# Nova MCP Spec\nReady.\n" {
		t.Fatalf("unexpected drive read content: %q", fileContent.Content)
	}

	// 4. Todos roundtrip: get (empty) -> set -> get.
	todosEmptyRes, _ := h.callTool("todos_get", map[string]any{})
	todosEmpty := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosEmptyRes)
	if todosEmpty.ThreadID != captain.ID || len(todosEmpty.Todos) != 0 {
		t.Fatalf("expected empty todos for captain, got %+v", todosEmpty)
	}

	todosSetRes, _ := h.callTool("todos_set", map[string]any{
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

	todosGetRes, _ := h.callTool("todos_get", map[string]any{})
	todosReloaded := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosGetRes)
	if !reflect.DeepEqual(todosReloaded.Todos, todosAfterSet.Todos) {
		t.Fatalf("todos mismatch after reload: got %+v want %+v", todosReloaded.Todos, todosAfterSet.Todos)
	}

	// 5. Full Crew orchestration roundtrip: spawn (+prompt) -> wait -> read -> message -> wait -> list -> stop + ownership guard.
	spawnRes, _ := h.callTool("crew_spawn", map[string]any{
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

	waitRes, _ := h.callTool("crew_wait", map[string]any{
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
		t.Fatalf("unexpected crew_wait result: %+v", waited)
	}

	readCrewRes, _ := h.callTool("crew_read", map[string]any{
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
		t.Fatalf("unexpected crew_read result: %+v", crewRead)
	}

	msgCrewRes, _ := h.callTool("crew_message", map[string]any{
		"thread_id": spawned.Thread.ID,
		"text":      "Follow-up crew instruction",
		"delivery":  "auto",
	})
	_ = decodeToolJSON[protocol.MessageSendResult](t, msgCrewRes)

	waitRes2, _ := h.callTool("crew_wait", map[string]any{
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
		t.Fatalf("unexpected second crew_wait result: %+v", waited2)
	}

	crewRes, _ := h.callTool("crew_list", map[string]any{})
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

	stopCrewRes, _ := h.callTool("crew_stop", map[string]any{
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
		t.Fatalf("unexpected crew_stop result: %+v", stopped)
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
		{"crew_read", map[string]any{"thread_id": unrelated.ID}},
		{"crew_message", map[string]any{"thread_id": unrelated.ID, "text": "nope"}},
		{"crew_stop", map[string]any{"thread_id": unrelated.ID}},
	} {
		res, rpcRes := h.callTool(tc.tool, tc.args)
		if rpcRes.Error != nil {
			t.Fatalf("%s on unrelated thread returned RPC error %+v, want tool isError", tc.tool, rpcRes.Error)
		}
		if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "not a crew or child thread") {
			t.Fatalf("%s on unrelated thread expected ownership error, got %+v", tc.tool, res)
		}
	}

	// 6. Extended Nova orchestration tools: captain_*, subagent_*, thread_*, wait, automation_*, memory_supersede, clarify_questions, message_agent.
	capCreateRes, _ := h.callTool("captain_create", map[string]any{"name": "Hub Captain"})
	if !capCreateRes.IsError || !strings.Contains(capCreateRes.Content[0].Text, "sandbox") {
		t.Fatalf("captain_create on the hub: %+v", capCreateRes)
	}
	newCap := *captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{Title: "Reliability Captain", ProjectID: proj.ID})

	// captain_create without project_id on a session with no ProjectID must fail cleanly.
	noProjH := newServerHarness(t, mcp.Config{
		DataDir:    t.TempDir(),
		ThreadID:   captain.ID,
		ProjectID:  "",
		ThreadKind: protocol.ThreadKindCaptain,
		Client:     fullClient,
	})
	_, noProjRPC := noProjH.callTool("captain_create", map[string]any{
		"name": "Scratchless Captain",
	})
	if noProjRPC.Error == nil || noProjRPC.Error.Code != -32602 || !strings.Contains(noProjRPC.Error.Message, "project_id is required to create a Captain") {
		t.Fatalf("expected -32602 invalid params error from captain_create without project_id, got %+v", noProjRPC.Error)
	}

	capListRes, _ := h.callTool("captain_list", map[string]any{"search": "Reliability"})
	capList := decodeToolJSON[protocol.CaptainListResult](t, capListRes)
	if len(capList.Captains) != 1 || capList.Captains[0].ID != newCap.ID {
		t.Fatalf("unexpected captain_list result: %+v", capList)
	}

	capStatusRes, _ := h.callTool("captain_status", map[string]any{"captain": "this"})
	capStatus := decodeToolJSON[struct {
		Captain struct {
			ID string `json:"id"`
		} `json:"captain"`
		Crew struct {
			Total int `json:"total"`
		} `json:"crew"`
	}](t, capStatusRes)
	if capStatus.Captain.ID != captain.ID || capStatus.Crew.Total != 1 {
		t.Fatalf("unexpected captain_status result: %+v", capStatus)
	}

	subCreateRes, _ := h.callTool("subagent_create", map[string]any{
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

	subListRes, _ := h.callTool("subagent_list", map[string]any{})
	subList := decodeToolJSON[struct {
		Subagents []struct {
			ID string `json:"id"`
		} `json:"subagents"`
	}](t, subListRes)
	if len(subList.Subagents) < 2 {
		t.Fatalf("expected at least 2 subagents, got %+v", subList.Subagents)
	}

	subStopRes, _ := h.callTool("subagent_stop", map[string]any{"thread_id": subCreated.Thread.ID})
	subStopped := decodeToolJSON[struct {
		Count int `json:"count"`
	}](t, subStopRes)
	if subStopped.Count != 1 {
		t.Fatalf("unexpected subagent_stop result: %+v", subStopped)
	}

	crewRemRes, _ := h.callTool("crew_remove", map[string]any{
		"thread_id": subCreated.Thread.ID,
		"reason":    "completed research",
	})
	crewRemoved := decodeToolJSON[struct {
		Removed []string `json:"removed"`
	}](t, crewRemRes)
	if len(crewRemoved.Removed) != 1 || crewRemoved.Removed[0] != subCreated.Thread.ID {
		t.Fatalf("unexpected crew_remove result: %+v", crewRemoved)
	}

	// Thread list, get, rename, archive, and wait.
	thListRes, _ := h.callTool("thread_list", map[string]any{"project_id": proj.ID, "include_subagents": true})
	thList := decodeToolJSON[protocol.ThreadListResult](t, thListRes)
	if len(thList.Threads) == 0 {
		t.Fatalf("expected threads in thread_list")
	}

	thRenRes, _ := h.callTool("thread_rename", map[string]any{
		"thread_id": subCreated.Thread.ID,
		"title":     "Renamed Subagent",
	})
	renamedTh := decodeToolJSON[protocol.Thread](t, thRenRes)
	if renamedTh.Title != "Renamed Subagent" || !renamedTh.TitleCustom {
		t.Fatalf("unexpected thread_rename result: %+v", renamedTh)
	}

	thGetRes, _ := h.callTool("thread_get", map[string]any{"thread_id": subCreated.Thread.ID})
	gotTh := decodeToolJSON[struct {
		Thread protocol.Thread `json:"thread"`
	}](t, thGetRes)
	if gotTh.Thread.Title != "Renamed Subagent" {
		t.Fatalf("unexpected thread_get result: %+v", gotTh)
	}

	thArchRes, _ := h.callTool("thread_archive", map[string]any{"thread_id": subCreated.Thread.ID, "archived": true})
	archTh := decodeToolJSON[struct {
		Done string `json:"done"`
		protocol.Thread
	}](t, thArchRes)
	if !archTh.Archived || archTh.Done != `Archived the thread "Renamed Subagent" (`+subCreated.Thread.ID+`).` {
		t.Fatalf("expected archived=true, got %+v", archTh)
	}

	genWaitRes, _ := h.callTool("wait", map[string]any{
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
		t.Fatalf("unexpected wait result: %+v", genWait)
	}

	// Automations: create defaults enabled=false, list, trigger.
	autoCreateRes, _ := h.callTool("automation_create", map[string]any{
		"name":      "Nightly Health Check",
		"prompt":    "Summarize test health",
		"cron_expr": "0 9 * * *",
	})
	createdAuto := decodeToolJSON[protocol.Automation](t, autoCreateRes)
	if createdAuto.ID == "" || createdAuto.Enabled {
		t.Fatalf("expected automation created with enabled=false by default, got %+v", createdAuto)
	}
	autoListRes, _ := h.callTool("automation_list", map[string]any{})
	autoList := decodeToolJSON[protocol.AutomationListResult](t, autoListRes)
	if len(autoList.Automations) != 1 || autoList.Automations[0].ID != createdAuto.ID {
		t.Fatalf("unexpected automation_list result: %+v", autoList)
	}
	autoUpdRes, _ := h.callTool("automation_update", map[string]any{
		"id":       createdAuto.ID,
		"name":     "  Weekly Health Check ",
		"cronExpr": "0 9 * * 1",
		"enabled":  true,
	})
	updatedAuto := decodeToolJSON[protocol.Automation](t, autoUpdRes)
	if updatedAuto.ID != createdAuto.ID || updatedAuto.Name != "Weekly Health Check" || updatedAuto.CronExpr != "0 9 * * 1" || !updatedAuto.Enabled {
		t.Fatalf("unexpected automation_update result: %+v", updatedAuto)
	}
	if updatedAuto.Prompt != createdAuto.Prompt {
		t.Fatalf("automation_update changed an omitted field: prompt %q -> %q", createdAuto.Prompt, updatedAuto.Prompt)
	}
	autoPauseRes, _ := h.callTool("automation_update", map[string]any{"id": createdAuto.ID, "enabled": false})
	if paused := decodeToolJSON[protocol.Automation](t, autoPauseRes); paused.Enabled || paused.Name != "Weekly Health Check" {
		t.Fatalf("expected automation paused with name kept, got %+v", paused)
	}
	// A timezone-only edit is validated against the stored cron schedule, so it
	// can't leave an enabled automation the scheduler silently won't register.
	autoPermRes, _ := h.callTool("automation_update", map[string]any{"id": createdAuto.ID, "permission_mode": "full_access"})
	if perm := decodeToolJSON[protocol.Automation](t, autoPermRes); perm.PermissionMode != protocol.PermissionFullAccess || perm.Name != "Weekly Health Check" {
		t.Fatalf("expected permission_mode full_access with name kept, got %+v", perm)
	}
	autoPermResetRes, _ := h.callTool("automation_update", map[string]any{"id": createdAuto.ID, "permissionMode": ""})
	if perm := decodeToolJSON[protocol.Automation](t, autoPermResetRes); perm.PermissionMode != "" {
		t.Fatalf("expected empty permission_mode to revert to inherit, got %q", perm.PermissionMode)
	}
	badTZRes, badTZResp := h.callTool("automation_update", map[string]any{"id": createdAuto.ID, "timezone": "Not/AZone"})
	if badTZResp.Error == nil && !badTZRes.IsError {
		t.Fatalf("expected invalid timezone to be rejected, got %+v", badTZRes)
	}
	// A cronless automation still rejects a bad timezone up front.
	manualRes, _ := h.callTool("automation_create", map[string]any{"name": "Manual only", "prompt": "Run on demand"})
	manualAuto := decodeToolJSON[protocol.Automation](t, manualRes)
	manualTZRes, manualTZResp := h.callTool("automation_update", map[string]any{"id": manualAuto.ID, "timezone": "Not/AZone"})
	if manualTZResp.Error == nil && !manualTZRes.IsError {
		t.Fatalf("expected invalid timezone on a cronless automation to be rejected, got %+v", manualTZRes)
	}
	autoGetRes, _ := h.callTool("automation_list", map[string]any{})
	for _, got := range decodeToolJSON[protocol.AutomationListResult](t, autoGetRes).Automations {
		if got.Timezone == "Not/AZone" {
			t.Fatalf("invalid timezone was saved: %+v", got)
		}
	}
	autoTrigRes, _ := h.callTool("automation_trigger", map[string]any{"id": createdAuto.ID})
	autoRun := decodeToolJSON[protocol.AutomationRun](t, autoTrigRes)
	if autoRun.AutomationID != createdAuto.ID {
		t.Fatalf("unexpected automation_trigger result: %+v", autoRun)
	}

	// Memory supersede.
	mem2Res, _ := h.callTool("memory_save", map[string]any{
		"title": "Temp Auth Rule",
		"body":  "Always check bearer tokens.",
	})
	mem2 := decodeToolJSON[protocol.MemoryTopic](t, mem2Res)
	supRes, _ := h.callTool("memory_supersede", map[string]any{
		"id":            mem2.ID,
		"superseded_by": ".nova/rules/auth.md",
	})
	sup := decodeToolJSON[struct {
		Topic        protocol.MemoryTopic `json:"topic"`
		SupersededBy string               `json:"supersededBy"`
		Retired      bool                 `json:"retired"`
	}](t, supRes)
	if !sup.Retired || !sup.Topic.Forgotten || sup.SupersededBy != ".nova/rules/auth.md" || !strings.Contains(sup.Topic.Body, "superseded-by: .nova/rules/auth.md") {
		t.Fatalf("unexpected memory_supersede result: %+v", sup)
	}

	// Clarify questions: creates live RuntimeRequest and unblocks when user resolves it via daemon RPC.
	// The new Captain asks. The first one may be in a turn about its finished crew,
	// and an answer that comes after such a turn is sent as a message instead.
	askHarness := newServerHarness(t, mcp.Config{
		ThreadID:  newCap.ID,
		ProjectID: proj.ID,
		Client:    fullClient,
	})
	resolveDone := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, rerr := fullClient.RequestList(ctx, protocol.RequestListParams{
				ThreadID: newCap.ID,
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

	clarifyRes, _ := askHarness.callTool("clarify_questions", map[string]any{
		"title": "Database Choice",
		"questions": []map[string]any{
			{
				"question": "Which database should we target?",
				"options":  []string{"SQLite", "Postgres"},
			},
		},
		"blocking":        true,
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
		t.Fatalf("unexpected clarify_questions result: %+v", clarified)
	}

	// Upward message_agent from crew thread -> parent Captain (omitted 'to').
	crewHarness := newServerHarness(t, mcp.Config{
		ThreadID:  spawned.Thread.ID,
		ProjectID: proj.ID,
		Client:    fullClient,
	})
	upwardRes, _ := crewHarness.callTool("message_agent", map[string]any{
		"message": "Finished task and verified all tests.",
		"state":   "final",
	})
	upward := decodeToolJSON[struct {
		FromThreadID       string `json:"fromThreadId"`
		ToThreadID         string `json:"toThreadId"`
		Upward             bool   `json:"upward"`
		State              string `json:"state"`
		NotificationItemID string `json:"notificationItemId"`
	}](t, upwardRes)
	if !upward.Upward || upward.FromThreadID != spawned.Thread.ID || upward.ToThreadID != captain.ID || upward.State != "final" || upward.NotificationItemID == "" {
		t.Fatalf("unexpected upward message_agent result: %+v", upward)
	}

	// 7. Workspace tools: skills_list & ports_list.
	skillsRes, _ := h.callTool("skills_list", map[string]any{"scope": "project"})
	skills := decodeToolJSON[protocol.SkillListResult](t, skillsRes)
	foundSkill := false
	for _, sk := range skills.Skills {
		if sk.Name == "e2e-skill" {
			foundSkill = true
			break
		}
	}
	if !foundSkill {
		t.Fatalf("expected e2e-skill in skills_list, got %+v", skills.Skills)
	}

	portsRes, _ := h.callTool("ports_list", map[string]any{})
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
	memSaveRes, _ := h.callTool("memory_save", map[string]any{
		"title": "Agent Scoped Fact",
		"body":  "Saved using ipc-token-agent.",
	})
	saved := decodeToolJSON[protocol.MemoryTopic](t, memSaveRes)
	if saved.SourceThreadID != th.ID || saved.ProjectID != proj.ID {
		t.Fatalf("unexpected agent-saved memory: %+v", saved)
	}

	issRes, _ := h.callTool("issue_create", map[string]any{
		"title": "Agent Issue",
	})
	iss := decodeToolJSON[protocol.Issue](t, issRes)
	if iss.ProjectID != proj.ID {
		t.Fatalf("unexpected agent-created issue: %+v", iss)
	}

	dwRes, _ := h.callTool("drive_write", map[string]any{
		"volumeId": vol.ID,
		"path":     "hello.txt",
		"content":  "agent-write",
	})
	_ = decodeToolJSON[protocol.DriveEntry](t, dwRes)

	drRes, _ := h.callTool("drive_read", map[string]any{
		"volumeId": vol.ID,
		"path":     "hello.txt",
	})
	fc := decodeToolJSON[protocol.FileContent](t, drRes)
	if fc.Content != "agent-write" {
		t.Fatalf("unexpected drive content: %q", fc.Content)
	}

	todosRes, _ := h.callTool("todos_get", map[string]any{})
	todosOut := decodeToolJSON[struct {
		ThreadID string              `json:"threadId"`
		Todos    []protocol.TodoItem `json:"todos"`
	}](t, todosRes)
	if todosOut.ThreadID != th.ID {
		t.Fatalf("unexpected threadId: %q", todosOut.ThreadID)
	}

	// Verify newly added ScopeAgent RPCs also succeed via ipc-token-agent!
	todosSetRes, _ := h.callTool("todos_set", map[string]any{
		"todos": []map[string]any{{"title": "Verify agent scope", "status": "completed"}},
	})
	_ = decodeToolJSON[map[string]any](t, todosSetRes)

	volsRes, _ := h.callTool("drive_volumes", map[string]any{"scope": "project", "scopeId": proj.ID})
	vols := decodeToolJSON[protocol.DriveVolumeListResult](t, volsRes)
	if len(vols.Volumes) != 1 || vols.Volumes[0].ID != vol.ID {
		t.Fatalf("expected agent-scoped drive volumes, got %+v", vols)
	}

	autoRes, _ := h.callTool("automation_create", map[string]any{
		"name":   "Agent Proposed Automation",
		"prompt": "Check CI",
	})
	auto := decodeToolJSON[protocol.Automation](t, autoRes)
	if auto.Enabled {
		t.Fatalf("expected enabled=false by default for agent automation, got %+v", auto)
	}
	// automation.update must be callable with the agent-scoped token nova mcp uses.
	updRes, updResp := h.callTool("automation_update", map[string]any{"id": auto.ID, "prompt": "Check CI and lint"})
	if updResp.Error != nil || updRes.IsError {
		t.Fatalf("automation_update via agent token failed: rpc=%+v result=%+v", updResp.Error, updRes)
	}
	if upd := decodeToolJSON[protocol.Automation](t, updRes); upd.Prompt != "Check CI and lint" || upd.Enabled {
		t.Fatalf("unexpected agent automation_update result: %+v", upd)
	}

	forgetRes, _ := h.callTool("memory_forget", map[string]any{"id": saved.ID})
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

// --- Multi-Host, Sandbox & Downward Permission Ceiling Tests ---

type mockMultiHostDaemon struct {
	srv *httptest.Server

	mu                 sync.Mutex
	hosts              []protocol.Host
	sandboxProviders   []protocol.SandboxProviderInfo
	sandboxes          map[string]protocol.SandboxInstance
	threads            map[string]protocol.Thread
	createdParams      []protocol.ThreadCreateParams
	threadListParams   []protocol.ThreadListParams
	sandboxCreateCalls []protocol.SandboxCreateParams
	sandboxStartCalls  []protocol.SandboxActionParams
	sandboxStopCalls   []protocol.SandboxActionParams
	messageSendCalls   []protocol.MessageSendParams
	calledMethods      []string
	nextThreadSeq      int
	nextSandboxSeq     int
}

func newMockMultiHostDaemon(t *testing.T) (*mockMultiHostDaemon, *client.Client) {
	t.Helper()
	m := &mockMultiHostDaemon{
		sandboxes: make(map[string]protocol.SandboxInstance),
		threads:   make(map[string]protocol.Thread),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", m.handleWS)
	m.srv = httptest.NewServer(mux)

	wsURL := "ws" + strings.TrimPrefix(m.srv.URL, "http") + "/ws"
	cfg := protocol.BootstrapConfig{
		HTTPURL:         m.srv.URL,
		WSURL:           wsURL,
		Token:           "agent-scope-test-token",
		Scope:           protocol.ScopeAgent,
		ProtocolVersion: protocol.ProtocolVersion,
	}
	c, err := client.New(client.Options{StaticConfig: &cfg})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := c.Connect(context.Background()); err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		m.srv.Close()
	})
	return m, c
}

func (m *mockMultiHostDaemon) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()

	var writeMu sync.Mutex
	send := func(ctx context.Context, resp protocol.Response) {
		raw, err := json.Marshal(resp)
		if err != nil {
			return
		}
		raw = append(raw, '\n')
		writeMu.Lock()
		_ = conn.Write(ctx, websocket.MessageText, raw)
		writeMu.Unlock()
	}

	ctx := r.Context()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var req protocol.Request
			if err := json.Unmarshal(line, &req); err != nil {
				continue
			}
			res, rpcErr := m.dispatch(req)
			var resp protocol.Response
			if rpcErr != nil {
				resp = protocol.NewErrorResponse(req.ID, rpcErr)
			} else {
				resp, _ = protocol.NewOKResponse(req.ID, res)
			}
			send(ctx, resp)
		}
	}
}

func (m *mockMultiHostDaemon) dispatch(req protocol.Request) (any, *protocol.RPCError) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.calledMethods = append(m.calledMethods, req.Method)
	// Strictly enforce ScopeAgent allowlist just like novad with ipc-token-agent!
	if protocol.RequiredScope(req.Method) != protocol.ScopeAgent {
		return nil, &protocol.RPCError{
			Code:    protocol.ErrCodeForbidden,
			Message: fmt.Sprintf("method %q requires ScopeFull, forbidden for ScopeAgent", req.Method),
		}
	}

	switch req.Method {
	case protocol.MethodHostList:
		var p protocol.HostListParams
		_ = json.Unmarshal(req.Params, &p)
		out := make([]protocol.Host, 0, len(m.hosts))
		for _, h := range m.hosts {
			if p.Kind != "" && h.Kind != p.Kind {
				continue
			}
			if !p.IncludeDisabled && !h.Enabled {
				continue
			}
			out = append(out, h)
		}
		return protocol.HostListResult{Hosts: out}, nil

	case protocol.MethodSandboxProviders:
		out := append([]protocol.SandboxProviderInfo(nil), m.sandboxProviders...)
		return protocol.SandboxProvidersResult{Providers: out}, nil

	case protocol.MethodSandboxList:
		var p protocol.SandboxListParams
		_ = json.Unmarshal(req.Params, &p)
		out := make([]protocol.SandboxInstance, 0, len(m.sandboxes))
		for _, inst := range m.sandboxes {
			if p.ProviderID != "" && inst.ProviderID != p.ProviderID {
				continue
			}
			out = append(out, inst)
		}
		return protocol.SandboxListResult{Sandboxes: out}, nil

	case protocol.MethodSandboxCreate:
		var p protocol.SandboxCreateParams
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &protocol.RPCError{Code: protocol.ErrCodeInvalidRequest, Message: err.Error()}
		}
		m.sandboxCreateCalls = append(m.sandboxCreateCalls, p)
		m.nextSandboxSeq++
		sbxID := fmt.Sprintf("sbx_%d", m.nextSandboxSeq)
		hostID := fmt.Sprintf("host_%s", sbxID)
		name := p.Name
		if name == "" {
			name = "sandbox-" + sbxID
		}
		now := time.Now().UTC()
		inst := protocol.SandboxInstance{
			ID:           sbxID,
			ProviderID:   p.ProviderID,
			HostID:       hostID,
			Name:         name,
			State:        "running",
			Size:         p.Size,
			Image:        p.Image,
			Platform:     "linux",
			Arch:         "amd64",
			WorkDir:      "/home/user/workspace",
			DesktopURL:   "https://desktop.secret.boat.dev/?token=never-leak-desktop",
			HTTPURL:      "https://internal-proxy.boat.dev:7777",
			WSURL:        "wss://internal-proxy.boat.dev:7777/ws",
			ProviderMeta: map[string]string{"internalToken": "never-leak-meta"},
			LastError:    "internal-secret-err",
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		m.sandboxes[sbxID] = inst
		host := protocol.Host{
			ID:           hostID,
			Name:         name,
			Kind:         protocol.HostKindSandbox,
			Transport:    protocol.HostTransportSandbox,
			Status:       protocol.HostStatusOnline,
			Enabled:      true,
			HasToken:     true,
			Address:      "10.99.0.42:7777",
			HTTPURL:      inst.HTTPURL,
			WSURL:        inst.WSURL,
			TokenHeader:  "X-Nova-Token",
			ExtraHeaders: map[string]string{"Authorization": "Bearer never-leak-header"},
			Platform:     "linux",
			Arch:         "amd64",
			Capabilities: []string{"multihost", "sandbox", "provider:claude", "model:claude-sonnet-4-6"},
			Sandbox: &protocol.HostSandboxMeta{
				ProviderID:   p.ProviderID,
				SandboxID:    sbxID,
				SandboxState: "running",
				Size:         p.Size,
				Image:        p.Image,
				DesktopURL:   inst.DesktopURL,
				Ephemeral:    p.Ephemeral,
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		m.hosts = append(m.hosts, host)
		return protocol.SandboxCreateResult{Sandbox: inst, Host: &host}, nil

	case protocol.MethodSandboxStart:
		var p protocol.SandboxActionParams
		_ = json.Unmarshal(req.Params, &p)
		m.sandboxStartCalls = append(m.sandboxStartCalls, p)
		inst, ok := m.sandboxes[p.SandboxID]
		if !ok {
			for id, s := range m.sandboxes {
				if p.HostID != "" && s.HostID == p.HostID {
					inst = s
					p.SandboxID = id
					ok = true
					break
				}
			}
		}
		if !ok {
			return nil, &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: "sandbox not found"}
		}
		inst.State = "running"
		inst.UpdatedAt = time.Now().UTC()
		m.sandboxes[inst.ID] = inst
		return inst, nil

	case protocol.MethodSandboxStop:
		var p protocol.SandboxActionParams
		_ = json.Unmarshal(req.Params, &p)
		m.sandboxStopCalls = append(m.sandboxStopCalls, p)
		inst, ok := m.sandboxes[p.SandboxID]
		if !ok {
			for id, s := range m.sandboxes {
				if p.HostID != "" && s.HostID == p.HostID {
					inst = s
					p.SandboxID = id
					ok = true
					break
				}
			}
		}
		if !ok {
			return nil, &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: "sandbox not found"}
		}
		inst.State = "stopped"
		inst.UpdatedAt = time.Now().UTC()
		m.sandboxes[inst.ID] = inst
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodThreadGet:
		var p protocol.IDParams
		_ = json.Unmarshal(req.Params, &p)
		th, ok := m.threads[p.ID]
		if !ok {
			return nil, &protocol.RPCError{Code: protocol.ErrCodeNotFound, Message: "thread not found"}
		}
		return th, nil

	case protocol.MethodThreadCreate, protocol.MethodCaptainCrewStart:
		var p protocol.ThreadCreateParams
		_ = json.Unmarshal(req.Params, &p) // both name what is used here alike
		m.createdParams = append(m.createdParams, p)
		m.nextThreadSeq++
		id := fmt.Sprintf("thr_child_%d", m.nextThreadSeq)
		now := time.Now().UTC()
		th := protocol.Thread{
			ID:             id,
			HostID:         p.HostID,
			Kind:           p.Kind,
			ProjectID:      p.ProjectID,
			ParentThreadID: p.ParentThreadID,
			CaptainID:      p.CaptainID,
			Title:          p.Title,
			Status:         protocol.ThreadStatusIdle,
			ProviderID:     p.ProviderID,
			ModelID:        p.ModelID,
			Effort:         p.Effort,
			PermissionMode: p.PermissionMode,
			WorktreeMode:   p.WorktreeMode,
			WorktreePath:   p.WorktreePath,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		m.threads[id] = th
		if req.Method == protocol.MethodCaptainCrewStart {
			return protocol.CrewStartResult{Thread: th, Place: protocol.CrewPlace{HostID: p.HostID, Machine: "Linux Build Box"}}, nil
		}
		return th, nil

	case protocol.MethodThreadList:
		var p protocol.ThreadListParams
		_ = json.Unmarshal(req.Params, &p)
		m.threadListParams = append(m.threadListParams, p)
		out := make([]protocol.Thread, 0)
		for _, th := range m.threads {
			if p.HostID != "" && th.HostID != p.HostID {
				continue
			}
			if p.ProjectID != "" && th.ProjectID != p.ProjectID {
				continue
			}
			out = append(out, th)
		}
		return protocol.ThreadListResult{Threads: out, Total: len(out)}, nil

	case protocol.MethodCaptainCrewAdd:
		return protocol.OKResult{OK: true}, nil

	case protocol.MethodMessageSend:
		var p protocol.MessageSendParams
		_ = json.Unmarshal(req.Params, &p)
		m.messageSendCalls = append(m.messageSendCalls, p)
		return protocol.MessageSendResult{
			Message: &protocol.Message{ID: "msg_1", ThreadID: p.ThreadID, Role: protocol.RoleUser, Text: p.Text},
			Run:     &protocol.Run{ID: "run_1", ThreadID: p.ThreadID, Status: protocol.RunStatusRunning},
		}, nil

	default:
		return nil, &protocol.RPCError{Code: protocol.ErrCodeUnsupported, Message: "unhandled method: " + req.Method}
	}
}

func TestMCP_MultiHostAndSandboxTools_RedactionAndLifecycle(t *testing.T) {
	mock, c := newMockMultiHostDaemon(t)
	now := time.Now().UTC()

	mock.mu.Lock()
	mock.hosts = []protocol.Host{
		{
			ID:           "host_local",
			Name:         "My MacBook",
			Kind:         protocol.HostKindLocal,
			Transport:    protocol.HostTransportLocal,
			Status:       protocol.HostStatusOnline,
			IsLocal:      true,
			Enabled:      true,
			Platform:     "darwin",
			Arch:         "arm64",
			Version:      "0.2.0",
			Capabilities: []string{"multihost", "provider:claude", "provider:codex", "model:claude-sonnet-4-6"},
			CreatedAt:    now,
			UpdatedAt:    now,
		},
		{
			ID:           "host_gpu",
			Name:         "GPU Box",
			Kind:         protocol.HostKindMachine,
			Transport:    protocol.HostTransportSSH,
			Status:       protocol.HostStatusOnline,
			Enabled:      true,
			HasToken:     true,
			Address:      "10.0.0.5:7777",
			HTTPURL:      "http://10.0.0.5:7777",
			WSURL:        "ws://10.0.0.5:7777/ws",
			TokenHeader:  "Authorization",
			ExtraHeaders: map[string]string{"Authorization": "Bearer super-secret-token"},
			Hostname:     "gpu-box.internal.corp",
			LastError:    "Bearer leaked-err-secret",
			SSH: &protocol.HostSSHConfig{
				Target:       "ubuntu@10.0.0.5",
				IdentityFile: "/Users/me/.ssh/id_secret_ed25519",
			},
			Platform:     "linux",
			Arch:         "amd64",
			Capabilities: []string{"multihost", "provider:codex", "model:gpt-5.3-codex"},
			ActiveRuns:   2,
			LatencyMs:    18,
			CreatedAt:    now,
			UpdatedAt:    now,
		},
		{
			ID:        "host_disabled",
			Name:      "Disabled Box",
			Kind:      protocol.HostKindMachine,
			Transport: protocol.HostTransportDirect,
			Status:    protocol.HostStatusOffline,
			Enabled:   false,
			Address:   "10.0.0.9:7777",
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
	mock.sandboxProviders = []protocol.SandboxProviderInfo{
		{
			ID:          protocol.SandboxProviderBoat,
			Name:        "Boat.dev",
			Description: "Managed Ubuntu sandboxes with preinstalled agents",
			Available:   true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey:     true,
				SupportsStopResume: true,
				SupportsSnapshots:  true,
				SupportsDesktopURL: true,
				PreinstalledAgents: []string{"claude", "codex"},
				Sizes: []protocol.SandboxSizeSpec{
					{ID: "small", Label: "Small", VCPU: 2, MemoryMB: 4096},
					{ID: "default", Label: "Default", VCPU: 4, MemoryMB: 8192, Default: true},
				},
			},
			CredentialFields: []protocol.SandboxCredentialField{
				{Key: "apiKey", Label: "API Key", EnvVar: "BOAT_API_KEY", Secret: true, Required: true},
			},
			Credentials: protocol.SandboxCredentialStatus{
				Configured: true,
				Source:     "keychain",
				MaskedHint: "boat_****9999",
				BaseURL:    "https://private.boat.internal",
			},
		},
		{
			ID:        protocol.SandboxProviderDocker,
			Name:      "Docker",
			Available: true,
			Capabilities: protocol.SandboxCapabilities{
				RequiresAPIKey: false,
			},
			Credentials: protocol.SandboxCredentialStatus{
				Configured: false,
				Source:     "none",
			},
		},
	}
	mock.mu.Unlock()

	h := newServerHarness(t, mcp.Config{
		ThreadID:  "thr_parent",
		ProjectID: "proj_1",
		Client:    c,
	})

	// 1. host_list: returns redacted hosts, extracts providers/models, excludes disabled & secrets.
	hostListRes, _ := h.callTool("host_list", map[string]any{})
	rawHostJSON := hostListRes.Content[0].Text
	for _, forbidden := range []string{
		"super-secret-token",
		"id_secret_ed25519",
		"10.0.0.5",
		"gpu-box.internal.corp",
		"leaked-err-secret",
		"httpUrl",
		"wsUrl",
		"extraHeaders",
		"tokenHeader",
		"hasToken",
		"host_disabled",
	} {
		if strings.Contains(rawHostJSON, forbidden) {
			t.Fatalf("host_list leaked forbidden content %q in response:\n%s", forbidden, rawHostJSON)
		}
	}
	hostList := decodeToolJSON[struct {
		Hosts []struct {
			ID        string              `json:"id"`
			Name      string              `json:"name"`
			Kind      protocol.HostKind   `json:"kind"`
			Status    protocol.HostStatus `json:"status"`
			Platform  string              `json:"platform"`
			Arch      string              `json:"arch"`
			Providers []string            `json:"providers"`
			Models    []string            `json:"models"`
		} `json:"hosts"`
	}](t, hostListRes)
	if len(hostList.Hosts) != 2 {
		t.Fatalf("expected 2 enabled hosts, got %d: %+v", len(hostList.Hosts), hostList.Hosts)
	}
	if hostList.Hosts[1].ID != "host_gpu" || hostList.Hosts[1].Platform != "linux" || hostList.Hosts[1].Arch != "amd64" {
		t.Fatalf("unexpected GPU host summary: %+v", hostList.Hosts[1])
	}
	if !reflect.DeepEqual(hostList.Hosts[1].Providers, []string{"codex"}) || !reflect.DeepEqual(hostList.Hosts[1].Models, []string{"gpt-5.3-codex"}) {
		t.Fatalf("unexpected extracted providers/models: %+v", hostList.Hosts[1])
	}

	// Kind filter on host_list.
	machineOnlyRes, _ := h.callTool("host_list", map[string]any{"kind": "machine"})
	machineOnly := decodeToolJSON[struct {
		Hosts []struct {
			ID string `json:"id"`
		} `json:"hosts"`
	}](t, machineOnlyRes)
	if len(machineOnly.Hosts) != 1 || machineOnly.Hosts[0].ID != "host_gpu" {
		t.Fatalf("expected only host_gpu with kind=machine, got %+v", machineOnly.Hosts)
	}

	// 2. sandbox_providers: zero credentials exposed, configured bool + capabilities + sizes present.
	provRes, _ := h.callTool("sandbox_providers", map[string]any{})
	rawProvJSON := provRes.Content[0].Text
	for _, forbidden := range []string{"boat_****9999", "keychain", "private.boat.internal", "credentialFields", "maskedHint", "BOAT_API_KEY"} {
		if strings.Contains(rawProvJSON, forbidden) {
			t.Fatalf("sandbox_providers leaked forbidden content %q in response:\n%s", forbidden, rawProvJSON)
		}
	}
	provs := decodeToolJSON[struct {
		Providers []struct {
			ID           protocol.SandboxProviderID   `json:"id"`
			Name         string                       `json:"name"`
			Configured   bool                         `json:"configured"`
			Capabilities protocol.SandboxCapabilities `json:"capabilities"`
			Sizes        []protocol.SandboxSizeSpec   `json:"sizes"`
		} `json:"providers"`
	}](t, provRes)
	if len(provs.Providers) != 2 || provs.Providers[0].ID != protocol.SandboxProviderBoat || !provs.Providers[0].Configured || len(provs.Providers[0].Sizes) != 2 {
		t.Fatalf("unexpected sandbox_providers result: %+v", provs.Providers)
	}
	if provs.Providers[1].ID != protocol.SandboxProviderDocker || provs.Providers[1].Configured {
		t.Fatalf("unexpected second provider: %+v", provs.Providers[1])
	}

	// 3. sandbox_create -> sandbox_list -> sandbox_stop -> sandbox_start.
	createSbxRes, _ := h.callTool("sandbox_create", map[string]any{
		"provider_id": "boat",
		"name":        "ci-sandbox",
		"size":        "default",
		"image":       "ubuntu-24.04",
		"repo_url":    "https://github.com/nova/repo",
	})
	rawCreateJSON := createSbxRes.Content[0].Text
	for _, forbidden := range []string{"never-leak-desktop", "never-leak-meta", "never-leak-header", "10.99.0.42", "internal-proxy.boat.dev", "internal-secret-err", "desktopUrl", "httpUrl", "wsUrl"} {
		if strings.Contains(rawCreateJSON, forbidden) {
			t.Fatalf("sandbox_create leaked forbidden content %q in response:\n%s", forbidden, rawCreateJSON)
		}
	}
	createdSbx := decodeToolJSON[struct {
		Sandbox struct {
			ID         string                     `json:"id"`
			ProviderID protocol.SandboxProviderID `json:"providerId"`
			HostID     string                     `json:"hostId"`
			Name       string                     `json:"name"`
			Status     string                     `json:"status"`
			Size       string                     `json:"size"`
			Image      string                     `json:"image"`
		} `json:"sandbox"`
		Host *struct {
			ID   string            `json:"id"`
			Kind protocol.HostKind `json:"kind"`
		} `json:"host"`
	}](t, createSbxRes)
	if createdSbx.Sandbox.ID != "sbx_1" || createdSbx.Sandbox.ProviderID != protocol.SandboxProviderBoat || createdSbx.Sandbox.HostID != "host_sbx_1" || createdSbx.Sandbox.Status != "running" {
		t.Fatalf("unexpected sandbox_create result: %+v", createdSbx)
	}
	if createdSbx.Host == nil || createdSbx.Host.ID != "host_sbx_1" || createdSbx.Host.Kind != protocol.HostKindSandbox {
		t.Fatalf("unexpected host in sandbox_create: %+v", createdSbx.Host)
	}
	mock.mu.Lock()
	if len(mock.sandboxCreateCalls) != 1 || mock.sandboxCreateCalls[0].RepoURL != "https://github.com/nova/repo" || mock.sandboxCreateCalls[0].Size != "default" || mock.sandboxCreateCalls[0].Image != "ubuntu-24.04" {
		t.Fatalf("unexpected sandbox.create RPC params: %+v", mock.sandboxCreateCalls)
	}
	mock.mu.Unlock()

	listSbxRes, _ := h.callTool("sandbox_list", map[string]any{"provider_id": "boat"})
	rawListSbxJSON := listSbxRes.Content[0].Text
	if strings.Contains(rawListSbxJSON, "never-leak-desktop") || strings.Contains(rawListSbxJSON, "never-leak-meta") {
		t.Fatalf("sandbox_list leaked sensitive fields:\n%s", rawListSbxJSON)
	}
	listSbx := decodeToolJSON[struct {
		Sandboxes []struct {
			ID         string                     `json:"id"`
			ProviderID protocol.SandboxProviderID `json:"providerId"`
			HostID     string                     `json:"hostId"`
			Name       string                     `json:"name"`
			Status     string                     `json:"status"`
		} `json:"sandboxes"`
	}](t, listSbxRes)
	if len(listSbx.Sandboxes) != 1 || listSbx.Sandboxes[0].ID != "sbx_1" || listSbx.Sandboxes[0].HostID != "host_sbx_1" || listSbx.Sandboxes[0].Status != "running" {
		t.Fatalf("unexpected sandbox_list result: %+v", listSbx.Sandboxes)
	}

	stopSbxRes, _ := h.callTool("sandbox_stop", map[string]any{"sandbox_id": "sbx_1"})
	stoppedSbx := decodeToolJSON[struct {
		OK        bool   `json:"ok"`
		SandboxID string `json:"sandboxId"`
	}](t, stopSbxRes)
	if !stoppedSbx.OK || stoppedSbx.SandboxID != "sbx_1" {
		t.Fatalf("unexpected sandbox_stop result: %+v", stoppedSbx)
	}

	startSbxRes, _ := h.callTool("sandbox_start", map[string]any{"sandbox_id": "sbx_1"})
	startedSbx := decodeToolJSON[struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		HostID string `json:"hostId"`
	}](t, startSbxRes)
	if startedSbx.ID != "sbx_1" || startedSbx.Status != "running" || startedSbx.HostID != "host_sbx_1" {
		t.Fatalf("unexpected sandbox_start result: %+v", startedSbx)
	}
}

func TestMCP_CrossHostSubagentAndCrew_HostValidationAndPermissionCeiling(t *testing.T) {
	mock, c := newMockMultiHostDaemon(t)
	now := time.Now().UTC()

	mock.mu.Lock()
	mock.hosts = []protocol.Host{
		{
			ID:        "host_local",
			Name:      "Local Mac",
			Kind:      protocol.HostKindLocal,
			Transport: protocol.HostTransportLocal,
			Status:    protocol.HostStatusOnline,
			IsLocal:   true,
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "host_linux",
			Name:      "Linux Build Box",
			Kind:      protocol.HostKindMachine,
			Transport: protocol.HostTransportSSH,
			Status:    protocol.HostStatusOnline,
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "host_offline",
			Name:      "Offline Server",
			Kind:      protocol.HostKindMachine,
			Transport: protocol.HostTransportDirect,
			Status:    protocol.HostStatusOffline,
			Enabled:   true,
			CreatedAt: now,
			UpdatedAt: now,
		},
		{
			ID:        "host_sbx_stopped",
			Name:      "Paused Boat",
			Kind:      protocol.HostKindSandbox,
			Transport: protocol.HostTransportSandbox,
			Status:    protocol.HostStatusStopped,
			Enabled:   true,
			Sandbox: &protocol.HostSandboxMeta{
				ProviderID:   protocol.SandboxProviderBoat,
				SandboxID:    "sbx_paused",
				SandboxState: "stopped",
			},
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
	mock.threads["thr_captain"] = protocol.Thread{
		ID:             "thr_captain",
		HostID:         "",
		Kind:           protocol.ThreadKindCaptain,
		ProjectID:      "proj_main",
		Title:          "Root Captain",
		Status:         protocol.ThreadStatusIdle,
		ProviderID:     "claude",
		ModelID:        "claude-sonnet-4-6",
		PermissionMode: protocol.PermissionSupervised,
		WorktreePath:   "/Users/dev/local-only-path",
		WorktreeMode:   "worktree",
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	mock.mu.Unlock()

	h := newServerHarness(t, mcp.Config{
		ThreadID:  "thr_captain",
		ProjectID: "proj_main",
		Client:    c,
	})

	// 1. subagent_create targeting online remote host by ID.
	subRes, _ := h.callTool("subagent_create", map[string]any{
		"title":           "Remote Linux Subagent",
		"host_id":         "host_linux",
		"permission_mode": "plan",
		"prompt":          "Run go test on linux",
	})
	subCreated := decodeToolJSON[struct {
		Thread struct {
			ID     string `json:"id"`
			HostID string `json:"hostId"`
		} `json:"thread"`
		Started bool `json:"started"`
	}](t, subRes)
	if subCreated.Thread.HostID != "host_linux" || !subCreated.Started {
		t.Fatalf("unexpected remote subagent result: %+v", subCreated)
	}
	mock.mu.Lock()
	if len(mock.createdParams) != 1 {
		t.Fatalf("expected 1 thread.create call, got %d", len(mock.createdParams))
	}
	p0 := mock.createdParams[0]
	if p0.HostID != "host_linux" || p0.PermissionMode != protocol.PermissionPlan || p0.WorktreePath != "" {
		t.Fatalf("unexpected remote thread.create params (should forward HostID & not leak local WorktreePath): %+v", p0)
	}
	mock.mu.Unlock()

	// 2. crew_spawn targeting online remote host by unique case-insensitive display name alias.
	crewRes, _ := h.callTool("crew_spawn", map[string]any{
		"title":   "Named Alias Worker",
		"host_id": "linux build box",
	})
	crewCreated := decodeToolJSON[struct {
		Thread struct {
			ID     string `json:"id"`
			HostID string `json:"hostId"`
		} `json:"thread"`
	}](t, crewRes)
	if crewCreated.Thread.HostID != "host_linux" {
		t.Fatalf("expected host alias resolution to host_linux, got %+v", crewCreated)
	}

	// A thread without a Captain starts one of its own, not in its folder (CAP-141).
	mock.mu.Lock()
	mock.threads["thr_alone"] = protocol.Thread{ID: "thr_alone", Kind: protocol.ThreadKindThread, ProjectID: "proj_main", Title: "Alone", PermissionMode: protocol.PermissionSupervised, WorktreePath: "/Users/dev/alone", WorktreeMode: "worktree"}
	mock.mu.Unlock()
	alone := newServerHarness(t, mcp.Config{ThreadID: "thr_alone", ProjectID: "proj_main", Client: c})
	for kind, want := range map[string]string{"thread": "", "side_thread": "/Users/dev/alone"} {
		alone.callTool("crew_spawn", map[string]any{"title": "Beside", "kind": kind})
		mock.mu.Lock()
		if got := mock.createdParams[len(mock.createdParams)-1]; got.Title != "Beside" || string(got.Kind) != kind || got.WorktreePath != want {
			t.Errorf("a %s starts with %+v, want folder %q", kind, got, want)
		}
		mock.mu.Unlock()
	}

	// 3. subagent_create targeting a stopped managed sandbox (auto-resume allowed).
	sbxSubRes, _ := h.callTool("subagent_create", map[string]any{
		"title":   "Sandbox Wake Worker",
		"host_id": "host_sbx_stopped",
	})
	sbxSub := decodeToolJSON[struct {
		Thread struct {
			HostID string `json:"hostId"`
		} `json:"thread"`
	}](t, sbxSubRes)
	if sbxSub.Thread.HostID != "host_sbx_stopped" {
		t.Fatalf("expected stopped sandbox host_id forwarded, got %+v", sbxSub)
	}

	// 4. Reject offline and unknown hosts before calling thread.create.
	mock.mu.Lock()
	createsBefore := len(mock.createdParams)
	mock.mu.Unlock()

	offlineRes, offlineRPC := h.callTool("subagent_create", map[string]any{
		"title":   "Should Fail Offline",
		"host_id": "host_offline",
	})
	if offlineRPC.Error != nil || !offlineRes.IsError || !strings.Contains(offlineRes.Content[0].Text, "not reachable") {
		t.Fatalf("expected unreachable error for offline host, got rpc=%+v res=%+v", offlineRPC.Error, offlineRes)
	}

	unknownRes, unknownRPC := h.callTool("crew_spawn", map[string]any{
		"title":   "Should Fail Unknown",
		"host_id": "host_does_not_exist",
	})
	if unknownRPC.Error != nil || !unknownRes.IsError || !strings.Contains(unknownRes.Content[0].Text, "not found") {
		t.Fatalf("expected not found error for unknown host, got rpc=%+v res=%+v", unknownRPC.Error, unknownRes)
	}

	mock.mu.Lock()
	if len(mock.createdParams) != createsBefore {
		t.Fatalf("expected no thread.create calls for offline/unknown hosts, got %d new calls", len(mock.createdParams)-createsBefore)
	}
	mock.mu.Unlock()

	// 5. thread_list forwards optional host_id filter.
	thListRes, _ := h.callTool("thread_list", map[string]any{
		"host_id": "host_linux",
	})
	thList := decodeToolJSON[protocol.ThreadListResult](t, thListRes)
	if len(thList.Threads) != 2 {
		t.Fatalf("expected 2 threads on host_linux, got %d: %+v", len(thList.Threads), thList.Threads)
	}
	for _, th := range thList.Threads {
		if th.HostID != "host_linux" {
			t.Fatalf("expected filtered thread hostId=host_linux, got %+v", th)
		}
	}
	mock.mu.Lock()
	if len(mock.threadListParams) != 1 || mock.threadListParams[0].HostID != "host_linux" {
		t.Fatalf("expected ThreadListParams.HostID=host_linux, got %+v", mock.threadListParams)
	}
	mock.mu.Unlock()

	// 6. Complete downward-only permission ceiling matrix across subagent_create & crew_spawn.
	type permCase struct {
		parent  protocol.PermissionMode
		child   protocol.PermissionMode
		allowed bool
	}
	matrix := []permCase{
		// plan (0) ceiling
		{protocol.PermissionPlan, protocol.PermissionPlan, true},
		{protocol.PermissionPlan, protocol.PermissionSupervised, false},
		{protocol.PermissionPlan, protocol.PermissionAutoEdit, false},
		{protocol.PermissionPlan, protocol.PermissionFullAccess, false},
		// empty (defaults to supervised=1) ceiling
		{"", protocol.PermissionPlan, true},
		{"", protocol.PermissionSupervised, true},
		{"", protocol.PermissionAutoEdit, false},
		{"", protocol.PermissionFullAccess, false},
		// supervised / ask (1) ceiling
		{protocol.PermissionSupervised, protocol.PermissionPlan, true},
		{protocol.PermissionSupervised, protocol.PermissionSupervised, true},
		{protocol.PermissionSupervised, protocol.PermissionAutoEdit, false},
		{protocol.PermissionSupervised, protocol.PermissionFullAccess, false},
		{protocol.PermissionMode("ask"), protocol.PermissionFullAccess, false},
		// auto_edit (2) ceiling
		{protocol.PermissionAutoEdit, protocol.PermissionPlan, true},
		{protocol.PermissionAutoEdit, protocol.PermissionSupervised, true},
		{protocol.PermissionAutoEdit, protocol.PermissionAutoEdit, true},
		{protocol.PermissionAutoEdit, protocol.PermissionFullAccess, false},
		// full_access (3) ceiling
		{protocol.PermissionFullAccess, protocol.PermissionPlan, true},
		{protocol.PermissionFullAccess, protocol.PermissionSupervised, true},
		{protocol.PermissionFullAccess, protocol.PermissionAutoEdit, true},
		{protocol.PermissionFullAccess, protocol.PermissionFullAccess, true},
	}

	for _, toolName := range []string{"subagent_create", "crew_spawn"} {
		for _, tc := range matrix {
			mock.mu.Lock()
			capTh := mock.threads["thr_captain"]
			capTh.PermissionMode = tc.parent
			mock.threads["thr_captain"] = capTh
			beforeCount := len(mock.createdParams)
			mock.mu.Unlock()

			res, rpcRes := h.callTool(toolName, map[string]any{
				"title":           fmt.Sprintf("perm-%s-to-%s", tc.parent, tc.child),
				"host_id":         "host_linux",
				"permission_mode": string(tc.child),
			})
			if rpcRes.Error != nil {
				t.Fatalf("%s(parent=%q, child=%q): unexpected JSON-RPC error: %+v", toolName, tc.parent, tc.child, rpcRes.Error)
			}
			if tc.allowed {
				if res.IsError {
					t.Fatalf("%s(parent=%q, child=%q): expected allowed, got tool error: %+v", toolName, tc.parent, tc.child, res.Content)
				}
			} else {
				if !res.IsError || len(res.Content) == 0 || !strings.Contains(res.Content[0].Text, "permission escalation denied") {
					t.Fatalf("%s(parent=%q, child=%q): expected permission escalation denied, got %+v", toolName, tc.parent, tc.child, res)
				}
				mock.mu.Lock()
				if len(mock.createdParams) != beforeCount {
					t.Fatalf("%s(parent=%q, child=%q): denied spawn still called thread.create", toolName, tc.parent, tc.child)
				}
				mock.mu.Unlock()
			}
		}
	}

	// 7. Downward-only permission ceiling also enforced on crew_message!
	mock.mu.Lock()
	capTh := mock.threads["thr_captain"]
	capTh.PermissionMode = protocol.PermissionSupervised
	mock.threads["thr_captain"] = capTh
	mock.mu.Unlock()

	escMsgRes, escMsgRPC := h.callTool("crew_message", map[string]any{
		"thread_id":       subCreated.Thread.ID,
		"text":            "Escalate permissions",
		"permission_mode": "full_access",
	})
	if escMsgRPC.Error != nil || !escMsgRes.IsError || !strings.Contains(escMsgRes.Content[0].Text, "permission escalation denied") {
		t.Fatalf("expected permission escalation denied on crew_message, got rpc=%+v res=%+v", escMsgRPC.Error, escMsgRes)
	}

	okMsgRes, _ := h.callTool("crew_message", map[string]any{
		"thread_id":       subCreated.Thread.ID,
		"text":            "Downgrade to plan mode",
		"permission_mode": "plan",
	})
	if okMsgRes.IsError {
		t.Fatalf("expected downward crew_message to succeed, got %+v", okMsgRes)
	}
}

func TestMCP_RequestCredentials(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	repoDir := t.TempDir()
	if out, gerr := exec.Command("git", "init", repoDir).CombinedOutput(); gerr != nil {
		t.Fatalf("git init: %v (%s)", gerr, string(out))
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".gitignore"), []byte(".env.local\n"), 0o644); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Credentials Project",
		Code:     "CRED",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	parent, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:  proj.ID,
		Title:      "Root Thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(parent): %v", err)
	}
	child, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		ParentThreadID: parent.ID,
		Kind:           protocol.ThreadKindSubagent,
		Title:          "Child Worker",
		ProviderID:     provider.MockDriverID,
		ModelID:        "mock-fast",
	})
	if err != nil {
		t.Fatalf("ThreadCreate(child): %v", err)
	}

	parentHarness := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  parent.ID,
		ProjectID: proj.ID,
		Client:    fullClient,
	})

	// 1. Valid request: waits for user resolution and returns strictly non-secret metadata.
	const secretOpenAI = "sk-super-secret-openai-99999"
	const secretStripe = "rk_live_super_secret_88888"

	resolveErrCh := make(chan error, 1)
	var capturedReq protocol.RuntimeRequest
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, rerr := fullClient.RequestList(ctx, protocol.RequestListParams{
				ThreadID: parent.ID,
				Status:   protocol.RequestStatusPending,
			})
			if rerr == nil && reqs != nil && len(reqs.Requests) > 0 {
				capturedReq = reqs.Requests[0]
				_, rerr = fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
					ID: capturedReq.ID,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "submit",
						EnvScope: protocol.EnvScopeProject,
						EnvValues: map[string]string{
							"OPENAI_API_KEY": secretOpenAI,
							"STRIPE_API_KEY": secretStripe,
						},
						Note: "should never leak " + secretOpenAI,
					},
				})
				resolveErrCh <- rerr
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		resolveErrCh <- context.DeadlineExceeded
	}()

	credRes, credRPC := parentHarness.callTool("request_credentials", map[string]any{
		"reason": "Need OpenAI and Stripe API keys to run integration tests.",
		"fields": []map[string]any{
			{
				"name":  "OPENAI_API_KEY",
				"label": "OpenAI API key",
				"url":   "https://platform.openai.com/api-keys",
			},
			{
				"name":     "STRIPE_API_KEY",
				"label":    "Stripe restricted key",
				"required": false,
			},
		},
		"env_file":        ".env.local",
		"scope":           "project",
		"timeout_seconds": 10,
	})
	if err := <-resolveErrCh; err != nil {
		t.Fatalf("background RequestResolve failed: %v", err)
	}
	if credRPC.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: %+v", credRPC.Error)
	}

	// Verify the created RuntimeRequest used RequestKindEnvRequest with secret EnvFields.
	if capturedReq.Kind != protocol.RequestKindEnvRequest {
		t.Fatalf("created request kind = %q, want %q", capturedReq.Kind, protocol.RequestKindEnvRequest)
	}
	if capturedReq.Title != "Credentials requested" {
		t.Fatalf("created request title = %q, want Credentials requested", capturedReq.Title)
	}
	if !strings.Contains(capturedReq.Description, "integration tests") || !strings.Contains(capturedReq.Description, ".env.local") {
		t.Fatalf("created request description = %q, want reason + env_file note", capturedReq.Description)
	}
	if len(capturedReq.EnvFields) != 2 ||
		capturedReq.EnvFields[0].Key != "OPENAI_API_KEY" || !capturedReq.EnvFields[0].Secret || !capturedReq.EnvFields[0].Required ||
		!strings.Contains(capturedReq.EnvFields[0].Description, "OpenAI API key") || !strings.Contains(capturedReq.EnvFields[0].Description, "https://platform.openai.com/api-keys") ||
		capturedReq.EnvFields[1].Key != "STRIPE_API_KEY" || !capturedReq.EnvFields[1].Secret || capturedReq.EnvFields[1].Required {
		t.Fatalf("unexpected created EnvFields: %+v", capturedReq.EnvFields)
	}

	// CRITICAL: verify zero raw secret values appear anywhere in the MCP response text or JSON-RPC frame.
	rawText := credRes.Content[0].Text
	if strings.Contains(rawText, secretOpenAI) || strings.Contains(rawText, secretStripe) ||
		strings.Contains(string(credRPC.Result), secretOpenAI) || strings.Contains(string(credRPC.Result), secretStripe) {
		t.Fatalf("SECURITY FAILURE: raw secret value leaked into request_credentials response: %s", rawText)
	}

	got := decodeToolJSON[struct {
		Status        string               `json:"status"`
		RequestID     string               `json:"requestId"`
		SavedKeys     []string             `json:"savedKeys"`
		EnvScriptPath string               `json:"envScriptPath"`
		SecretFiles   map[string]string    `json:"secretFiles"`
		EnvFile       string               `json:"envFile"`
		Scope         protocol.EnvVarScope `json:"scope"`
		Note          string               `json:"note"`
	}](t, credRes)

	wantVault := secrets.New(secrets.Under(dataDir))
	if got.Status != string(protocol.RequestStatusResolved) {
		t.Fatalf("status = %q, want resolved", got.Status)
	}
	if got.RequestID != capturedReq.ID {
		t.Fatalf("requestId = %q, want %q", got.RequestID, capturedReq.ID)
	}
	if !reflect.DeepEqual(got.SavedKeys, []string{"OPENAI_API_KEY", "STRIPE_API_KEY"}) {
		t.Fatalf("savedKeys = %v, want [OPENAI_API_KEY STRIPE_API_KEY]", got.SavedKeys)
	}
	if got.EnvScriptPath != wantVault.EnvScriptPath(parent.ID) {
		t.Fatalf("envScriptPath = %q, want %q", got.EnvScriptPath, wantVault.EnvScriptPath(parent.ID))
	}
	wantFiles := map[string]string{
		"OPENAI_API_KEY": filepath.Join(dataDir, "secrets", parent.ID, "OPENAI_API_KEY"),
		"STRIPE_API_KEY": filepath.Join(dataDir, "secrets", parent.ID, "STRIPE_API_KEY"),
	}
	if !reflect.DeepEqual(got.SecretFiles, wantFiles) {
		t.Fatalf("secretFiles = %v, want %v", got.SecretFiles, wantFiles)
	}
	if got.EnvFile != ".env.local" || got.Scope != protocol.EnvScopeProject {
		t.Fatalf("envFile=%q scope=%q, want .env.local / project", got.EnvFile, got.Scope)
	}
	if !strings.Contains(got.Note, ".env.local") || !strings.Contains(got.Note, got.EnvScriptPath) {
		t.Fatalf("unexpected note: %q", got.Note)
	}

	// 2. Dismissal handling: returns status="dismissed" with no savedKeys/files.
	dismissErrCh := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, rerr := fullClient.RequestList(ctx, protocol.RequestListParams{
				ThreadID: parent.ID,
				Status:   protocol.RequestStatusPending,
			})
			if rerr == nil && reqs != nil && len(reqs.Requests) > 0 {
				_, rerr = fullClient.RequestDismiss(ctx, reqs.Requests[0].ID)
				dismissErrCh <- rerr
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		dismissErrCh <- context.DeadlineExceeded
	}()

	dismissRes, dismissRPC := parentHarness.callTool("request_credentials", map[string]any{
		"reason":          "Optional analytics token.",
		"fields":          []map[string]any{{"name": "ANALYTICS_TOKEN"}},
		"env_file":        ".env.local",
		"timeout_seconds": 10,
	})
	if err := <-dismissErrCh; err != nil {
		t.Fatalf("background RequestDismiss failed: %v", err)
	}
	if dismissRPC.Error != nil {
		t.Fatalf("unexpected JSON-RPC error on dismiss: %+v", dismissRPC.Error)
	}
	dismissed := decodeToolJSON[struct {
		Status        string            `json:"status"`
		RequestID     string            `json:"requestId"`
		SavedKeys     []string          `json:"savedKeys"`
		EnvScriptPath string            `json:"envScriptPath"`
		SecretFiles   map[string]string `json:"secretFiles"`
		EnvFile       string            `json:"envFile"`
		Note          string            `json:"note"`
	}](t, dismissRes)
	if dismissed.Status != string(protocol.RequestStatusDismissed) || dismissed.RequestID == "" ||
		len(dismissed.SavedKeys) != 0 || dismissed.EnvScriptPath != "" || len(dismissed.SecretFiles) != 0 || dismissed.EnvFile != "" {
		t.Fatalf("unexpected dismissed result: %+v", dismissed)
	}

	// 3. Child-thread refusal: child/subagent threads cannot directly ask the user for credentials.
	childHarness := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  child.ID,
		ProjectID: proj.ID,
		Client:    fullClient,
	})
	childRes, childRPC := childHarness.callTool("request_credentials", map[string]any{
		"reason": "Child trying to ask user directly.",
		"fields": []map[string]any{{"name": "OPENAI_API_KEY"}},
	})
	if childRPC.Error != nil {
		t.Fatalf("expected MCP tool error (isError=true) for child thread, got JSON-RPC error: %+v", childRPC.Error)
	}
	if !childRes.IsError || len(childRes.Content) == 0 || !strings.Contains(strings.ToLower(childRes.Content[0].Text), "parent") {
		t.Fatalf("expected actionable parent-thread refusal for child, got: %+v", childRes)
	}
	childReqs, err := fullClient.RequestList(ctx, protocol.RequestListParams{ThreadID: child.ID})
	if err != nil {
		t.Fatalf("RequestList(child): %v", err)
	}
	if len(childReqs.Requests) != 0 {
		t.Fatalf("expected zero runtime requests created for refused child thread, got %+v", childReqs.Requests)
	}
}

// validateGeminiSchema recursively verifies that a JSON Schema object strictly
// complies with Gemini GenerateContentRequest.tools[].function_declarations[]
// Schema constraints:
//   - Every node must declare a valid "type" (string, number, integer, boolean, array, object).
//   - Every "array" must declare a non-empty "items" schema that recursively validates.
//   - Every "object" with "properties" must have valid child schemas and every
//     entry in "required" must exist in "properties" without duplicates.
//   - Any "enum" must be a non-empty list of strings on a "string" schema.
func validateGeminiSchema(t *testing.T, path string, node any, isRoot bool) {
	t.Helper()
	m, ok := node.(map[string]any)
	if !ok || len(m) == 0 {
		t.Errorf("%s: schema must be a non-empty JSON object, got %T", path, node)
		return
	}

	rawType, hasType := m["type"]
	if !hasType {
		t.Errorf("%s: missing required 'type' field", path)
		return
	}
	typ, ok := rawType.(string)
	if !ok || typ == "" {
		t.Errorf("%s: 'type' must be a non-empty string, got %T (%v)", path, rawType, rawType)
		return
	}

	if isRoot && typ != "object" {
		t.Errorf("%s: root inputSchema type = %q, want \"object\"", path, typ)
	}

	switch typ {
	case "string", "number", "integer", "boolean", "array", "object":
	default:
		t.Errorf("%s: unsupported Gemini schema type %q", path, typ)
		return
	}

	if rawEnum, hasEnum := m["enum"]; hasEnum {
		if typ != "string" {
			t.Errorf("%s: 'enum' is only valid for string schemas in Gemini, got type=%q", path, typ)
		}
		vals, ok := rawEnum.([]any)
		if !ok || len(vals) == 0 {
			t.Errorf("%s: 'enum' must be a non-empty array, got %T", path, rawEnum)
		} else {
			for i, v := range vals {
				if _, ok := v.(string); !ok {
					t.Errorf("%s.enum[%d]: enum value must be a string, got %T", path, i, v)
				}
			}
		}
	}

	switch typ {
	case "array":
		items, hasItems := m["items"]
		if !hasItems || items == nil {
			t.Errorf("%s: array schema is missing required 'items' field (rejected by Gemini HTTP 400)", path)
			return
		}
		validateGeminiSchema(t, path+".items", items, false)

	case "object":
		propsRaw, hasProps := m["properties"]
		var props map[string]any
		if hasProps {
			props, ok = propsRaw.(map[string]any)
			if !ok {
				t.Errorf("%s.properties: must be a JSON object, got %T", path, propsRaw)
				return
			}
			for propName, propSchema := range props {
				validateGeminiSchema(t, path+".properties["+propName+"]", propSchema, false)
			}
		} else if isRoot {
			t.Errorf("%s: root object schema must declare 'properties'", path)
		}

		if reqRaw, hasReq := m["required"]; hasReq {
			reqList, ok := reqRaw.([]any)
			if !ok {
				t.Errorf("%s.required: must be an array of strings, got %T", path, reqRaw)
				return
			}
			seen := make(map[string]bool, len(reqList))
			for i, entry := range reqList {
				name, ok := entry.(string)
				if !ok || name == "" {
					t.Errorf("%s.required[%d]: must be a non-empty string, got %T", path, i, entry)
					continue
				}
				if seen[name] {
					t.Errorf("%s.required[%d]: duplicate required property %q", path, i, name)
				}
				seen[name] = true
				if _, exists := props[name]; !exists {
					t.Errorf("%s.required[%d]: required property %q is not defined in properties", path, i, name)
				}
			}
		}
	}
}

func TestMCP_AllToolSchemasGeminiCompliant(t *testing.T) {
	validateList := func(label string, tools []mcp.ToolDefinition, wantMin int) map[string]map[string]any {
		t.Helper()
		if len(tools) < wantMin {
			t.Fatalf("%s: got %d tools, want >= %d", label, len(tools), wantMin)
		}
		schemas := make(map[string]map[string]any, len(tools))
		for _, tool := range tools {
			if strings.TrimSpace(tool.Name) == "" {
				t.Errorf("%s: registered tool has empty name", label)
				continue
			}
			var schema any
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				t.Errorf("%s: tool %s invalid inputSchema JSON: %v", label, tool.Name, err)
				continue
			}
			validateGeminiSchema(t, label+"."+tool.Name+".parameters", schema, true)
			if m, ok := schema.(map[string]any); ok {
				schemas[tool.Name] = m
			}
		}
		return schemas
	}

	// 1. Validate default eager tools/list (7 core tools).
	eagerH := newServerHarness(t, mcp.Config{
		ThreadID:  "thr_schema_audit",
		ProjectID: "proj_schema_audit",
	})
	eagerResp := eagerH.call("tools/list", nil)
	if eagerResp.Error != nil {
		t.Fatalf("eager tools/list error: %+v", eagerResp.Error)
	}
	var eagerList struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(eagerResp.Result, &eagerList); err != nil {
		t.Fatalf("decode eager tools/list: %v", err)
	}
	eagerSchemas := validateList("eager", eagerList.Tools, 11)
	for _, mustExist := range []string{
		"tool_search",
		"tool_call",
		"todos_set",
		"clarify_questions",
		"request_credentials",
		"thread_read_item",
		"show_visual",
		"html_preview",
		"html_render",
		"show_image",
	} {
		if _, ok := eagerSchemas[mustExist]; !ok {
			t.Fatalf("eager tools/list missing %s", mustExist)
		}
	}

	// 2. Validate Captain eager tools/list (11 tools).
	capH := newServerHarness(t, mcp.Config{
		ThreadID:   "thr_schema_captain",
		ProjectID:  "proj_schema_audit",
		ThreadKind: protocol.ThreadKindCaptain,
	})
	capResp := capH.call("tools/list", nil)
	if capResp.Error != nil {
		t.Fatalf("captain tools/list error: %+v", capResp.Error)
	}
	var capList struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(capResp.Result, &capList); err != nil {
		t.Fatalf("decode captain tools/list: %v", err)
	}
	validateList("captain", capList.Tools, 11)

	// 3. Validate the FULL internal catalog of ALL registered tools (eager + deferred).
	fullH := newServerHarness(t, mcp.Config{
		ThreadID:       "thr_schema_audit_all",
		ProjectID:      "proj_schema_audit",
		ExposeAllTools: true,
	})
	fullResp := fullH.call("tools/list", nil)
	if fullResp.Error != nil {
		t.Fatalf("ExposeAllTools tools/list error: %+v", fullResp.Error)
	}
	var fullList struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(fullResp.Result, &fullList); err != nil {
		t.Fatalf("decode ExposeAllTools tools/list: %v", err)
	}
	fullSchemas := validateList("full", fullList.Tools, 57)

	srv, err := mcp.NewServer(mcp.Config{ThreadID: "thr_all", ProjectID: "proj_all"})
	if err != nil {
		t.Fatalf("mcp.NewServer: %v", err)
	}
	if len(srv.AllTools()) != len(fullList.Tools) {
		t.Fatalf("srv.AllTools() count = %d, ExposeAllTools tools/list count = %d", len(srv.AllTools()), len(fullList.Tools))
	}
	validateList("allTools", srv.AllTools(), 57)
	if _, ok := fullSchemas["drive_create_volume"]; !ok {
		t.Fatalf("full tool catalog missing drive_create_volume")
	}

	// Verify tool_call declares Gemini-safe arguments + arguments_json without additionalProperties on arguments.
	toolCallRoot := fullSchemas["tool_call"]
	toolCallProps := toolCallRoot["properties"].(map[string]any)
	argSchema, ok := toolCallProps["arguments"].(map[string]any)
	if !ok || argSchema["type"] != "object" {
		t.Fatalf("tool_call.arguments schema = %#v, want object schema", toolCallProps["arguments"])
	}
	if _, hasAddl := argSchema["additionalProperties"]; hasAddl {
		t.Fatalf("tool_call.arguments must not set additionalProperties for Gemini compatibility")
	}
	argJSONSchema, ok := toolCallProps["arguments_json"].(map[string]any)
	if !ok || argJSONSchema["type"] != "string" {
		t.Fatalf("tool_call.arguments_json schema = %#v, want string schema", toolCallProps["arguments_json"])
	}

	// Explicitly assert the previously failing nested path on clarify_questions:
	// parameters.properties[questions].items.properties[options].items
	clarifyRoot, ok := fullSchemas["clarify_questions"]
	if !ok {
		t.Fatal("clarify_questions not found in full tool catalog")
	}
	qItems := clarifyRoot["properties"].(map[string]any)["questions"].(map[string]any)["items"].(map[string]any)
	opts := qItems["properties"].(map[string]any)["options"].(map[string]any)
	optItems, ok := opts["items"].(map[string]any)
	if !ok || optItems["type"] != "object" {
		t.Fatalf("clarify_questions options.items = %#v, want object schema", opts["items"])
	}
	optProps, _ := optItems["properties"].(map[string]any)
	for _, field := range []string{"id", "label", "description", "recommended"} {
		if _, exists := optProps[field]; !exists {
			t.Errorf("clarify_questions options.items.properties missing %q", field)
		}
	}

	// Also assert the top-level single-ask shorthand options.items schema and blocking flag.
	clarifyProps := clarifyRoot["properties"].(map[string]any)
	topOpts, ok := clarifyProps["options"].(map[string]any)
	if !ok || topOpts["type"] != "array" {
		t.Fatalf("clarify_questions top-level options = %#v, want array schema", clarifyProps["options"])
	}
	if _, ok := clarifyProps["blocking"].(map[string]any); !ok {
		t.Fatalf("clarify_questions missing blocking boolean property")
	}
}

func TestMCP_ClarifyQuestions_NonBlockingDefaultShorthandAndBlocking(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Clarify Async Project",
		Code:     "CLRF",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	capThread := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Clarify Captain",
		ProjectID: proj.ID,
	})

	h := newServerHarness(t, mcp.Config{
		DataDir:    dataDir,
		ThreadID:   capThread.ID,
		ProjectID:  proj.ID,
		ThreadKind: protocol.ThreadKindCaptain,
		Client:     connectAgentClient(t, srv, capThread.ID),
	})

	// 1. Default blocking: false with top-level single-ask shorthand returns immediately.
	start := time.Now()
	asyncRes, rpc := h.callTool("clarify_questions", map[string]any{
		"title":       "Approve database migration",
		"description": "Zero-downtime expand/contract migration is recommended.",
		"options": []map[string]any{
			{"id": "expand", "label": "Run expand/contract", "description": "Zero downtime", "recommended": true},
			{"id": "offline", "label": "Offline maintenance window"},
		},
		"allow_other":  true,
		"multi_select": false,
	})
	if rpc.Error != nil {
		t.Fatalf("clarify_questions async RPC error: %+v", rpc.Error)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("default clarify_questions should return immediately, took %v", elapsed)
	}
	asyncOut := decodeToolJSON[struct {
		Status    string `json:"status"`
		RequestID string `json:"requestId"`
		Title     string `json:"title"`
		Message   string `json:"message"`
	}](t, asyncRes)
	if asyncOut.Status != "waiting_for_user" || asyncOut.RequestID == "" || asyncOut.Title != "Approve database migration" {
		t.Fatalf("unexpected async clarify output: %+v", asyncOut)
	}
	if !strings.Contains(asyncOut.Message, "Posted Needs you card") {
		t.Fatalf("unexpected async clarify message: %q", asyncOut.Message)
	}

	// Verify persisted pending request and thread NeedsAttention + AttentionReason.
	storedReq, err := fullClient.RequestGet(ctx, asyncOut.RequestID)
	if err != nil {
		t.Fatalf("RequestGet: %v", err)
	}
	if storedReq.Status != protocol.RequestStatusPending || storedReq.Kind != protocol.RequestKindClarify || len(storedReq.Questions) != 1 {
		t.Fatalf("unexpected stored clarify request: %+v", storedReq)
	}
	if len(storedReq.Questions[0].Options) != 2 || !storedReq.Questions[0].Options[0].Recommended || !storedReq.Questions[0].AllowOther {
		t.Fatalf("unexpected shorthand question options: %+v", storedReq.Questions[0])
	}
	gotThread, err := fullClient.ThreadGet(ctx, capThread.ID)
	if err != nil {
		t.Fatalf("ThreadGet: %v", err)
	}
	if !gotThread.NeedsAttention || gotThread.AttentionReason != "Approve database migration" {
		t.Fatalf("expected NeedsAttention=true and AttentionReason='Approve database migration', got %+v", gotThread)
	}

	// Dismiss the first card cleanly without waking.
	if _, err := fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
		ID:         asyncOut.RequestID,
		Resolution: protocol.RuntimeRequestResolution{Decision: "dismiss"},
	}); err != nil {
		t.Fatalf("RequestResolve dismiss: %v", err)
	}

	// 2. Explicit blocking: true (via 'wait' alias) polls synchronously until resolved.
	resolveErr := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			reqs, rerr := fullClient.RequestList(ctx, protocol.RequestListParams{
				ThreadID: capThread.ID,
				Status:   protocol.RequestStatusPending,
			})
			if rerr == nil && reqs != nil && len(reqs.Requests) > 0 {
				_, rerr = fullClient.RequestResolve(ctx, protocol.RequestResolveParams{
					ID: reqs.Requests[0].ID,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "submit",
						Answers:  map[string][]string{"q-1": {"opt-1"}},
					},
				})
				resolveErr <- rerr
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		resolveErr <- context.DeadlineExceeded
	}()

	syncRes, rpc := h.callTool("clarify_questions", map[string]any{
		"title":           "Sync Pick",
		"options":         []string{"Option A", "Option B"},
		"wait":            true,
		"timeout_seconds": 10,
	})
	if rpc.Error != nil {
		t.Fatalf("clarify_questions blocking RPC error: %+v", rpc.Error)
	}
	if err := <-resolveErr; err != nil {
		t.Fatalf("background RequestResolve failed: %v", err)
	}
	syncOut := decodeToolJSON[struct {
		Status   protocol.RuntimeRequestStatus `json:"status"`
		Decision string                        `json:"decision"`
		Answers  map[string][]string           `json:"answers"`
	}](t, syncRes)
	if syncOut.Status != protocol.RequestStatusResolved || syncOut.Decision != "submit" || len(syncOut.Answers["q-1"]) != 1 || syncOut.Answers["q-1"][0] != "opt-1" {
		t.Fatalf("unexpected sync clarify output: %+v", syncOut)
	}
}

func TestMCP_MessageAgent_DeliversStructuredNotification(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Notify Project",
		Code:     "NTFY",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	captain := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Ops Captain",
		ProjectID: proj.ID,
	})
	crew, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:          "Migration Worker",
		ProjectID:      proj.ID,
		ParentThreadID: captain.ID,
		CaptainID:      captain.ID,
		Kind:           protocol.ThreadKindSubagent,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	agentClient := connectAgentClient(t, srv, crew.ID)
	crewHarness := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  crew.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	})

	res, rpc := crewHarness.callTool("message_agent", map[string]any{
		"message": "Migration verified green with 0 regressions.",
		"state":   "final",
	})
	if rpc.Error != nil {
		t.Fatalf("message_agent RPC error: %+v", rpc.Error)
	}
	out := decodeToolJSON[struct {
		FromThreadID       string `json:"fromThreadId"`
		ToThreadID         string `json:"toThreadId"`
		Upward             bool   `json:"upward"`
		State              string `json:"state"`
		NotificationItemID string `json:"notificationItemId"`
	}](t, res)
	if !out.Upward || out.FromThreadID != crew.ID || out.ToThreadID != captain.ID || out.State != "final" || out.NotificationItemID == "" {
		t.Fatalf("unexpected message_agent output: %+v", out)
	}

	// Verify the Captain received a structured notification TurnItem and NOT a raw `[agent report from ...]` user bubble.
	msgList, err := fullClient.MessageList(ctx, protocol.MessageListParams{ThreadID: captain.ID, Limit: 50})
	if err != nil {
		t.Fatalf("MessageList: %v", err)
	}
	foundNotif := false
	for _, item := range msgList.TurnItems {
		if item.ID == out.NotificationItemID && item.Kind == protocol.TurnItemKindNotification {
			foundNotif = true
			if !strings.Contains(item.OutputPreview, "Migration verified green") {
				t.Fatalf("expected notification preview to contain summary, got %q", item.OutputPreview)
			}
			if item.SubThreadID != crew.ID {
				t.Fatalf("expected notification SubThreadID=%q, got %q", crew.ID, item.SubThreadID)
			}
		}
	}
	if !foundNotif {
		t.Fatalf("expected TurnItemKindNotification %q in Captain turn items, got %+v", out.NotificationItemID, msgList.TurnItems)
	}
	for _, msg := range msgList.Messages {
		if msg.Role == protocol.RoleUser && strings.Contains(msg.Text, "[agent report from") {
			t.Fatalf("unexpected raw user bubble on Captain timeline: %q", msg.Text)
		}
	}
}

func TestMCP_CaptainDriveResilienceAndCreateVolume(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentClient := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Drive Resilience Project",
		Code:     "DRP",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}

	removeCaptainVolumes := func(captainID string) {
		t.Helper()
		vols, err := fullClient.DriveVolumeList(ctx, protocol.DriveVolumeListParams{
			Scope:   protocol.DriveScopeCaptain,
			ScopeID: captainID,
		})
		if err != nil {
			t.Fatalf("DriveVolumeList: %v", err)
		}
		for _, v := range vols.Volumes {
			if err := srv.Store().DeleteDriveVolume(ctx, v.ID); err != nil {
				t.Fatalf("remove volume %s: %v", v.ID, err)
			}
		}
	}

	// 1. drive_create_volume works with agent-scoped token and is discoverable under "drive".
	cap1 := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Legacy Captain One",
		ProjectID: proj.ID,
	})
	removeCaptainVolumes(cap1.ID)

	h1 := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  cap1.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	})

	searchRes, _ := h1.callTool("tool_search", map[string]any{"category": "drive"})
	searchOut := decodeToolJSON[struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}](t, searchRes)
	foundCreate := false
	for _, tool := range searchOut.Tools {
		if tool.Name == "drive_create_volume" {
			foundCreate = true
			break
		}
	}
	if !foundCreate {
		t.Fatalf("expected drive_create_volume in drive category search, got %+v", searchOut.Tools)
	}

	// Simulate older Captain with no volume: drive_volumes auto-creates it.
	volsRes, _ := h1.callTool("drive_volumes", map[string]any{"scope": "captain"})
	volsOut := decodeToolJSON[protocol.DriveVolumeListResult](t, volsRes)
	if len(volsOut.Volumes) != 1 || volsOut.Volumes[0].Scope != protocol.DriveScopeCaptain || volsOut.Volumes[0].ScopeID != cap1.ID {
		t.Fatalf("expected auto-created captain volume from drive_volumes, got %+v", volsOut.Volumes)
	}

	// Explicit drive_create_volume call with snake_case scope_id succeeds under agent token.
	createdRes, _ := h1.callTool("drive_create_volume", map[string]any{
		"scope":    "project",
		"scope_id": proj.ID,
		"name":     "Shared Docs",
	})
	createdVol := decodeToolJSON[protocol.DriveVolume](t, createdRes)
	if createdVol.ID == "" || createdVol.Scope != protocol.DriveScopeProject || createdVol.ScopeID != proj.ID || createdVol.Name != "Shared Docs" {
		t.Fatalf("unexpected drive_create_volume result: %+v", createdVol)
	}

	// 2. Older Captain with NO volume calling drive_write with placeholder "captain", "", and threadID.
	cap2 := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Legacy Captain Two",
		ProjectID: proj.ID,
	})
	removeCaptainVolumes(cap2.ID)

	h2 := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  cap2.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	})

	writeCapRes, _ := h2.callTool("drive_write", map[string]any{
		"volumeId": "captain",
		"path":     "NOTES.md",
		"content":  "# Captain Notes\nAll green.\n",
	})
	wroteEntry := decodeToolJSON[protocol.DriveEntry](t, writeCapRes)
	if wroteEntry.VolumeID == "" || wroteEntry.Path != "NOTES.md" {
		t.Fatalf("unexpected drive_write(captain) entry: %+v", wroteEntry)
	}

	// Empty volumeId and threadID also resolve to the Captain Drive volume on write/read/tree.
	writeEmptyRes, _ := h2.callTool("drive_write", map[string]any{
		"volumeId": "",
		"path":     "AGENTS.md",
		"content":  "# Agents\n",
	})
	wroteEmpty := decodeToolJSON[protocol.DriveEntry](t, writeEmptyRes)
	if wroteEmpty.VolumeID != wroteEntry.VolumeID || wroteEmpty.Path != "AGENTS.md" {
		t.Fatalf("expected empty volumeId to reuse captain volume %q, got %+v", wroteEntry.VolumeID, wroteEmpty)
	}

	writeThreadRes, _ := h2.callTool("drive_write", map[string]any{
		"volume_id": cap2.ID,
		"path":      "CREW.md",
		"content":   "# Crew\n",
	})
	wroteThread := decodeToolJSON[protocol.DriveEntry](t, writeThreadRes)
	if wroteThread.VolumeID != wroteEntry.VolumeID || wroteThread.Path != "CREW.md" {
		t.Fatalf("expected threadID volume_id to reuse captain volume %q, got %+v", wroteEntry.VolumeID, wroteThread)
	}

	treeRes, _ := h2.callTool("drive_tree", map[string]any{"volume_id": "default"})
	treeOut := decodeToolJSON[protocol.DriveTreeResult](t, treeRes)
	if len(treeOut.Entries) != 3 {
		t.Fatalf("expected 3 entries in Captain Drive tree, got %+v", treeOut.Entries)
	}

	readRes, _ := h2.callTool("drive_read", map[string]any{"volumeId": "this", "path": "NOTES.md"})
	readOut := decodeToolJSON[protocol.FileContent](t, readRes)
	if !strings.Contains(readOut.Content, "All green.") {
		t.Fatalf("unexpected drive_read(this) content: %q", readOut.Content)
	}

	// 3. Captain with NO volume passing a stale/missing volumeId triggers volume-not-found recovery and retry once.
	cap3 := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Legacy Captain Three",
		ProjectID: proj.ID,
	})
	removeCaptainVolumes(cap3.ID)

	h3 := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  cap3.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	})

	retryWriteRes, _ := h3.callTool("drive_write", map[string]any{
		"volumeId": "vol_missing_legacy_id",
		"path":     "NOTES.md",
		"content":  "# Recovered Notes\n",
	})
	recovered := decodeToolJSON[protocol.DriveEntry](t, retryWriteRes)
	if recovered.VolumeID == "" || recovered.VolumeID == "vol_missing_legacy_id" || recovered.Path != "NOTES.md" {
		t.Fatalf("expected recovered Captain Drive write, got %+v", recovered)
	}
}

func TestMCPThreadLinksAndRolePrompts(t *testing.T) {
	if !strings.Contains(protocol.DefaultCaptainRolePrompt, "nova://thread/<thread_id>") {
		t.Fatalf("expected DefaultCaptainRolePrompt to document nova://thread/<thread_id> links")
	}
	if !strings.Contains(protocol.DefaultCrewRolePrompt, "nova://thread/<thread_id>") {
		t.Fatalf("expected DefaultCrewRolePrompt to document nova://thread/<thread_id> links")
	}

	srv, dataDir := startTestDaemon(t)
	ctx := context.Background()
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	projDir := t.TempDir()
	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "Thread Links Proj",
		RootPath: projDir,
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	capThread := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
		Title:     "Link Captain",
		ProjectID: proj.ID,
	})

	h := newServerHarness(t, mcp.Config{
		DataDir:    dataDir,
		ThreadID:   capThread.ID,
		ProjectID:  proj.ID,
		ThreadKind: protocol.ThreadKindCaptain,
		Client:     fullClient,
	})

	spawnRes, _ := h.callTool("crew_spawn", map[string]any{
		"title": "Linked Crew Worker",
	})
	spawned := decodeToolJSON[struct {
		Thread struct {
			ID   string `json:"id"`
			Link string `json:"link"`
		} `json:"thread"`
	}](t, spawnRes)
	wantCrewLink := "nova://thread/" + spawned.Thread.ID
	if spawned.Thread.ID == "" || spawned.Thread.Link != wantCrewLink {
		t.Fatalf("expected crew_spawn thread.link=%q, got %+v", wantCrewLink, spawned.Thread)
	}

	crewListRes, _ := h.callTool("crew_list", map[string]any{})
	crewList := decodeToolJSON[struct {
		Crew []struct {
			ID   string `json:"id"`
			Link string `json:"link"`
		} `json:"crew"`
	}](t, crewListRes)
	if len(crewList.Crew) != 1 || crewList.Crew[0].Link != wantCrewLink {
		t.Fatalf("expected crew_list link=%q, got %+v", wantCrewLink, crewList.Crew)
	}

	capStatusRes, _ := h.callTool("captain_status", map[string]any{"captain": "this"})
	capStatus := decodeToolJSON[struct {
		Captain struct {
			ID   string `json:"id"`
			Link string `json:"link"`
		} `json:"captain"`
		Crew struct {
			Threads []struct {
				ID   string `json:"id"`
				Link string `json:"link"`
			} `json:"threads"`
		} `json:"crew"`
	}](t, capStatusRes)
	wantCapLink := "nova://thread/" + capThread.ID
	if capStatus.Captain.Link != wantCapLink || len(capStatus.Crew.Threads) != 1 || capStatus.Crew.Threads[0].Link != wantCrewLink {
		t.Fatalf("unexpected captain_status links: %+v", capStatus)
	}

	thListRes, _ := h.callTool("thread_list", map[string]any{"project_id": proj.ID, "include_subagents": true})
	thList := decodeToolJSON[struct {
		Threads []struct {
			ID   string `json:"id"`
			Link string `json:"link"`
		} `json:"threads"`
	}](t, thListRes)
	if len(thList.Threads) == 0 {
		t.Fatalf("expected threads from thread_list")
	}
	for _, th := range thList.Threads {
		if want := "nova://thread/" + th.ID; th.Link != want {
			t.Fatalf("expected thread_list thread %q link=%q, got %q", th.ID, want, th.Link)
		}
	}

	thGetRes, _ := h.callTool("thread_get", map[string]any{"thread_id": spawned.Thread.ID})
	thGet := decodeToolJSON[struct {
		Link string `json:"link"`
	}](t, thGetRes)
	if thGet.Link != wantCrewLink {
		t.Fatalf("expected thread_get link=%q, got %q", wantCrewLink, thGet.Link)
	}
}

func TestMCP_ManagedSubagentLifecycle(t *testing.T) {
	ctx := t.Context()
	srv, _ := startTestDaemon(t)
	cli := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	parent, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "local", ProviderID: provider.MockDriverID})
	if err != nil {
		t.Fatal(err)
	}
	h := newServerHarness(t, mcp.Config{ThreadID: parent.ID, Client: cli})
	draft, _ := h.callTool("subagent_draft", map[string]any{"title": "Check", "prompt": "check imports", "provider_id": provider.MockDriverID, "model_id": "mock-sonnet", "effort": "high"})
	d := decodeToolJSON[protocol.SubagentResult](t, draft)
	if d.Thread.Subagent == nil || d.Thread.Subagent.Status != protocol.SubagentStatusDraft || d.Thread.Subagent.Prompt != "check imports" || d.Thread.Effort != "high" {
		t.Fatalf("draft %+v", d)
	}
	revise, _ := h.callTool("subagent_draft", map[string]any{"ref": "Subagent 1", "prompt": "check the tests"})
	revised := decodeToolJSON[protocol.SubagentResult](t, revise)
	if revised.Thread.Subagent.Prompt != "check the tests" || revised.Thread.ID != d.Thread.ID {
		t.Fatal("revision created a second draft")
	}
	start, _ := h.callTool("subagent_start", map[string]any{"thread_id": d.Thread.ID, "placement": "shared"})
	result := decodeToolJSON[protocol.SubagentResult](t, start)
	if !result.Started || result.RunID == "" || result.Thread.Subagent.Prompt != "" || result.Thread.PermissionMode != protocol.PermissionPlan {
		t.Fatalf("start %+v", result)
	}
	read, _ := h.callTool("subagent_read", map[string]any{"ref": "1", "limit": 1})
	if got := decodeToolJSON[protocol.SubagentReadResult](t, read); len(got.Messages) != 1 {
		t.Fatal(got)
	}
	create, _ := h.callTool("subagent_create", map[string]any{"title": "Second", "prompt": "review", "placement": "shared"})
	if got := decodeToolJSON[protocol.SubagentResult](t, create); !got.Started || got.Thread.Subagent.Path != "2" {
		t.Fatal(got)
	}
	list, _ := h.callTool("subagent_list", map[string]any{"tree": true})
	if got := decodeToolJSON[protocol.SubagentListResult](t, list); len(got.Subagents) != 2 {
		t.Fatal(got)
	}
}

// An agent on a sandbox can start another Captain there.
func TestMCP_CaptainCreateOnASandbox(t *testing.T) {
	srv, _ := startTestDaemonIn(t, captaintest.InSandbox(t))
	cli := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	proj, err := cli.ProjectCreate(t.Context(), protocol.ProjectCreateParams{Name: "P", RootPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	h := newServerHarness(t, mcp.Config{DataDir: t.TempDir(), Client: cli, ProjectID: proj.ID})
	res, _ := h.callTool("captain_create", map[string]any{
		"name":        "Reliability Captain",
		"alias":       "rel",
		"description": "Owns reliability",
	})
	if c := decodeToolJSON[protocol.Thread](t, res); c.ID == "" || c.Kind != protocol.ThreadKindCaptain || c.ProjectID != proj.ID || c.CaptainMeta == nil || c.CaptainMeta.Alias != "rel" {
		t.Errorf("captain_create = %+v", c)
	}
	if _, rpc := h.callTool("captain_create", map[string]any{"name": "New", "host_id": "cloud:boat"}); rpc.Error == nil || !strings.Contains(rpc.Error.Message, "sandbox_create") {
		t.Errorf("captain_create on a sandbox still to be made: %+v", rpc.Error)
	}
}
