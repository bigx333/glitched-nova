package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

type fakePoolDaemon struct {
	mu     sync.Mutex
	status protocol.PoolStatus
	err    *protocol.RPCError
	calls  []string
}

func newFakePoolDaemon(t *testing.T, f *fakePoolDaemon) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			for _, line := range bytes.Split(data, []byte("\n")) {
				var req protocol.Request
				if len(bytes.TrimSpace(line)) == 0 || json.Unmarshal(line, &req) != nil {
					continue
				}
				resp := f.dispatch(req)
				raw, _ := json.Marshal(resp)
				_ = conn.Write(r.Context(), websocket.MessageText, append(raw, '\n'))
			}
		}
	}))
	cfg := protocol.BootstrapConfig{
		HTTPURL:         srv.URL,
		WSURL:           "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws",
		Token:           "agent-pool-test-token",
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
		srv.Close()
	})
	return c
}

func (f *fakePoolDaemon) dispatch(req protocol.Request) protocol.Response {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req.Method)
	if protocol.RequiredScope(req.Method) != protocol.ScopeAgent {
		return protocol.NewErrorResponse(req.ID, &protocol.RPCError{Code: protocol.ErrCodeForbidden, Message: "forbidden: " + req.Method})
	}
	if req.Method != protocol.MethodPoolStatus {
		return protocol.NewErrorResponse(req.ID, &protocol.RPCError{Code: protocol.ErrCodeUnsupported, Message: "unknown method: " + req.Method})
	}
	if f.err != nil {
		return protocol.NewErrorResponse(req.ID, f.err)
	}
	resp, _ := protocol.NewOKResponse(req.ID, f.status)
	return resp
}

func TestMCP_PoolStatus_SanitizesAndForwards(t *testing.T) {
	util := 0.73
	reset := int64(1_765_000_000_000)
	fake := &fakePoolDaemon{status: protocol.PoolStatus{
		Route:               "local",
		Accepting:           true,
		EnabledAccountCount: 1,
		Routing:             protocol.PoolAvailability{Claude: true},
		Config: protocol.PoolConfig{
			AnthropicUpstreamBaseURL: "https://internal-proxy.example",
			SwitchThreshold:          0.95,
			RoutingMode:              protocol.PoolRoutingWeeklyReset,
		},
		Hosts:  []protocol.PoolHubTokenSummary{{HostID: "host-secret", HostName: "Laptop", MintedAt: reset}},
		Parent: &protocol.PoolParentStatus{BaseURL: "http://parent.internal", Mode: protocol.PoolParentProxy, Availability: protocol.PoolAvailability{Claude: true}},
		Accounts: []protocol.PoolAccountSummary{
			{
				PoolAccount: protocol.PoolAccount{
					ID: "acct-1", Provider: protocol.PoolProviderClaude, Kind: protocol.PoolAccountKindOAuth,
					Label: "Work", Email: "person@example.com", AccountUUID: "uuid-secret", SubscriptionType: "max",
					Enabled: true, Priority: 1,
				},
				PoolQuotaState: protocol.PoolQuotaState{SevenDayUtilization: &util, SevenDayResetAt: &reset, Error: "upstream-401-body-secret"},
				Status:         protocol.PoolStatusReady,
			},
			{
				PoolAccount: protocol.PoolAccount{
					ID: "acct-2", Provider: protocol.PoolProviderCodex, Kind: protocol.PoolAccountKindOAuth,
					Label: "codex-owner@example.com", Email: "codex-owner@example.com", CodexAccountID: "acct-codex-secret",
					Enabled: true, Priority: 2,
				},
				Status: protocol.PoolStatusReady,
			},
		},
	}}
	h := newServerHarness(t, mcp.Config{
		ThreadID:   "thr_pool",
		ProjectID:  "proj_pool",
		ThreadKind: protocol.ThreadKindThread,
		Client:     newFakePoolDaemon(t, fake),
	})

	res, rpc := h.callTool("pool_status", map[string]any{})
	if rpc.Error != nil {
		t.Fatalf("pool_status RPC error: %+v", rpc.Error)
	}
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("pool_status result = %+v", res)
	}
	text := res.Content[0].Text
	for _, leak := range []string{"person@example.com", "codex-owner@example.com", "uuid-secret", "acct-codex-secret", "host-secret", "internal-proxy.example", "parent.internal", "upstream-401-body-secret"} {
		if strings.Contains(text, leak) {
			t.Errorf("pool_status leaked %q: %s", leak, text)
		}
	}
	got := decodeToolJSON[struct {
		RoutingMode protocol.PoolRoutingMode  `json:"routingMode"`
		Routing     protocol.PoolAvailability `json:"routing"`
		Parent      *struct {
			Mode protocol.PoolParentMode `json:"mode"`
		} `json:"parent"`
		Accounts []struct {
			ID                  string                     `json:"id"`
			Label               string                     `json:"label"`
			Status              protocol.PoolAccountStatus `json:"status"`
			SevenDayUtilization *float64                   `json:"sevenDayUtilization"`
		} `json:"accounts"`
	}](t, res)
	if got.RoutingMode != protocol.PoolRoutingWeeklyReset || !got.Routing.Claude || got.Parent == nil || got.Parent.Mode != protocol.PoolParentProxy {
		t.Fatalf("summary = %+v", got)
	}
	if len(got.Accounts) != 2 || got.Accounts[0].ID != "acct-1" || got.Accounts[0].Label != "Work" ||
		got.Accounts[0].Status != protocol.PoolStatusReady || got.Accounts[0].SevenDayUtilization == nil || *got.Accounts[0].SevenDayUtilization != util ||
		got.Accounts[1].Label != "codex #2" {
		t.Fatalf("accounts = %+v", got.Accounts)
	}

	fake.mu.Lock()
	fake.err = &protocol.RPCError{Code: protocol.ErrCodeInternal, Message: "pool offline"}
	if len(fake.calls) != 1 || fake.calls[0] != protocol.MethodPoolStatus {
		t.Fatalf("calls = %v", fake.calls)
	}
	fake.mu.Unlock()

	errRes, errRPC := h.callTool("pool_status", map[string]any{})
	if errRPC.Error != nil {
		t.Fatalf("want tool-level error, got JSON-RPC error %+v", errRPC.Error)
	}
	if !errRes.IsError || !strings.Contains(errRes.Content[0].Text, "pool offline") {
		t.Fatalf("error result = %+v", errRes)
	}
}

func TestMCP_PoolStatus_WithoutClient(t *testing.T) {
	h := newServerHarness(t, mcp.Config{ThreadID: "thr_pool", ProjectID: "proj_pool", ExposeAllTools: true})
	res, rpc := h.callTool("pool_status", map[string]any{})
	if rpc.Error != nil {
		t.Fatalf("RPC error: %+v", rpc.Error)
	}
	if !res.IsError {
		t.Fatalf("want isError without a daemon client, got %+v", res)
	}
}
