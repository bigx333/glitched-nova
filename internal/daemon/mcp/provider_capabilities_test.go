package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

type fakeProviderCapsRPCDaemon struct {
	srv *httptest.Server

	mu            sync.Mutex
	capCalls      []protocol.ProviderCapabilitiesParams
	capResult     protocol.ProviderCapabilitiesResult
	errByMethod   map[string]*protocol.RPCError
	calledMethods []string
}

func newFakeProviderCapsRPCDaemon(t *testing.T) (*fakeProviderCapsRPCDaemon, *client.Client) {
	t.Helper()
	f := &fakeProviderCapsRPCDaemon{
		errByMethod: make(map[string]*protocol.RPCError),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", f.handleWS)
	f.srv = httptest.NewServer(mux)

	wsURL := "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/ws"
	cfg := protocol.BootstrapConfig{
		HTTPURL:         f.srv.URL,
		WSURL:           wsURL,
		Token:           "agent-provider-caps-test-token",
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
		f.srv.Close()
	})
	return f, c
}

func (f *fakeProviderCapsRPCDaemon) handleWS(w http.ResponseWriter, r *http.Request) {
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
			res, rpcErr := f.dispatch(req)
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

func (f *fakeProviderCapsRPCDaemon) dispatch(req protocol.Request) (any, *protocol.RPCError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calledMethods = append(f.calledMethods, req.Method)
	if protocol.RequiredScope(req.Method) != protocol.ScopeAgent {
		return nil, &protocol.RPCError{
			Code:    protocol.ErrCodeForbidden,
			Message: "method forbidden for ScopeAgent: " + req.Method,
		}
	}
	if rpcErr, ok := f.errByMethod[req.Method]; ok {
		return nil, rpcErr
	}
	switch req.Method {
	case protocol.MethodProviderCapabilities:
		var p protocol.ProviderCapabilitiesParams
		if len(req.Params) > 0 {
			_ = json.Unmarshal(req.Params, &p)
		}
		f.capCalls = append(f.capCalls, p)
		return f.capResult, nil
	default:
		return nil, &protocol.RPCError{Code: protocol.ErrCodeUnsupported, Message: "unknown method: " + req.Method}
	}
}

func TestMCP_ProviderCapabilities_DiscoveryAndSchemas(t *testing.T) {
	type searchEntry struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Categories  []string        `json:"categories"`
		Deferred    bool            `json:"deferred"`
		InputSchema json.RawMessage `json:"inputSchema"`
	}
	type searchResp struct {
		TotalMatches int           `json:"totalMatches"`
		Tools        []searchEntry `json:"tools"`
	}

	h := newServerHarness(t, mcp.Config{ThreadID: "thr_disc", ProjectID: "proj_disc"})

	res, rpc := h.callTool("tool_search", map[string]any{"query": "provider_capabilities"})
	if rpc.Error != nil {
		t.Fatalf("tool_search(provider_capabilities) RPC error: %+v", rpc.Error)
	}
	got := decodeToolJSON[searchResp](t, res)
	if got.TotalMatches == 0 || got.Tools[0].Name != "provider_capabilities" {
		t.Fatalf("tool_search(provider_capabilities) returned %+v, want provider_capabilities first", got.Tools)
	}
	if !got.Tools[0].Deferred {
		t.Fatalf("expected provider_capabilities to be deferred")
	}
	var parsed any
	if err := json.Unmarshal(got.Tools[0].InputSchema, &parsed); err != nil {
		t.Fatalf("unmarshal provider_capabilities inputSchema: %v", err)
	}
	validateGeminiSchema(t, "provider_capabilities.inputSchema", parsed, true)

	skillsRes, rpc := h.callTool("tool_search", map[string]any{
		"category":       "skills",
		"include_schema": false,
		"limit":          50,
	})
	if rpc.Error != nil {
		t.Fatalf("tool_search(category=skills) RPC error: %+v", rpc.Error)
	}
	skillsGot := decodeToolJSON[searchResp](t, skillsRes)
	found := false
	for _, entry := range skillsGot.Tools {
		if entry.Name == "provider_capabilities" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected category=skills to include provider_capabilities, got %+v", skillsGot.Tools)
	}
}

func TestMCP_ProviderCapabilities_RPCDispatch(t *testing.T) {
	fake, rpcClient := newFakeProviderCapsRPCDaemon(t)
	fake.capResult = protocol.ProviderCapabilitiesResult{
		Providers: []protocol.ProviderCapabilitySummary{
			{
				ID:            "claude",
				Name:          "Claude Code",
				Available:     true,
				Authenticated: true,
				DefaultModel:  "claude-opus-4-6",
				Models: []protocol.ModelInfo{
					{
						ID:             "claude-opus-4-6",
						ProviderID:     "claude",
						Name:           "Claude Opus 4.6",
						SupportsEffort: true,
						Speeds:         []protocol.ModelSpeed{protocol.ModelSpeedFast},
					},
				},
				Capabilities: protocol.ProviderCapabilities{
					EffortLevels: []string{"low", "medium", "high", "xhigh", "max"},
				},
			},
		},
	}

	h := newServerHarness(t, mcp.Config{
		ThreadID:   "thr_caps",
		ProjectID:  "proj_caps",
		ThreadKind: protocol.ThreadKindThread,
		Client:     rpcClient,
	})

	// 1. Direct tools/call for provider_capabilities with host_id and refresh.
	capRes, rpc := h.callTool("provider_capabilities", map[string]any{
		"host_id": "host-remote-1",
		"refresh": true,
	})
	if rpc.Error != nil {
		t.Fatalf("provider_capabilities RPC error: %+v", rpc.Error)
	}
	gotCaps := decodeToolJSON[protocol.ProviderCapabilitiesResult](t, capRes)
	if !reflect.DeepEqual(gotCaps, fake.capResult) {
		t.Fatalf("provider_capabilities result = %+v, want %+v", gotCaps, fake.capResult)
	}

	// 2. Deferred tool_call for provider_capabilities with hostId alias.
	wrapRes, rpc := h.callTool("tool_call", map[string]any{
		"name": "provider_capabilities",
		"arguments": map[string]any{
			"hostId": "host-remote-2",
		},
	})
	if rpc.Error != nil {
		t.Fatalf("tool_call(provider_capabilities) RPC error: %+v", rpc.Error)
	}
	wrapOut := decodeToolJSON[struct {
		Tool   string          `json:"tool"`
		Result json.RawMessage `json:"result"`
	}](t, wrapRes)
	if wrapOut.Tool != "provider_capabilities" {
		t.Fatalf("tool_call wrapped tool = %q, want provider_capabilities", wrapOut.Tool)
	}
	var wrappedCaps protocol.ProviderCapabilitiesResult
	if err := json.Unmarshal(wrapOut.Result, &wrappedCaps); err != nil {
		t.Fatalf("unmarshal wrapped provider_capabilities: %v", err)
	}
	if !reflect.DeepEqual(wrappedCaps, fake.capResult) {
		t.Fatalf("wrapped provider_capabilities = %+v, want %+v", wrappedCaps, fake.capResult)
	}

	// Verify exact RPC calls and forwarded params.
	fake.mu.Lock()
	wantCapCalls := []protocol.ProviderCapabilitiesParams{
		{HostID: "host-remote-1", Refresh: true},
		{HostID: "host-remote-2", Refresh: false},
	}
	if !reflect.DeepEqual(fake.capCalls, wantCapCalls) {
		t.Fatalf("forwarded provider.capabilities params = %+v, want %+v", fake.capCalls, wantCapCalls)
	}
	wantMethods := []string{
		protocol.MethodProviderCapabilities,
		protocol.MethodProviderCapabilities,
	}
	if !reflect.DeepEqual(fake.calledMethods, wantMethods) {
		t.Fatalf("called RPC methods = %v, want %v", fake.calledMethods, wantMethods)
	}

	// 3. Daemon RPC errors surface as MCP tool errors (isError=true).
	fake.errByMethod[protocol.MethodProviderCapabilities] = &protocol.RPCError{
		Code:    protocol.ErrCodeInternal,
		Message: "providers unavailable",
	}
	fake.mu.Unlock()

	errRes, errRPC := h.callTool("provider_capabilities", map[string]any{})
	if errRPC.Error != nil {
		t.Fatalf("expected tool-level error, got JSON-RPC error: %+v", errRPC.Error)
	}
	if !errRes.IsError || len(errRes.Content) == 0 || !strings.Contains(errRes.Content[0].Text, "providers unavailable") {
		t.Fatalf("expected isError=true with daemon message, got %+v", errRes)
	}
}
