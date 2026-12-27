package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// TestHelperServerACPProcess emulates `agy acp --stdio` for end-to-end daemon server tests.
func TestHelperServerACPProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("NOVA_SERVER_ACP_HELPER") != "1" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" {
			args = os.Args[i+1:]
			break
		}
	}
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("1.5.18")
		os.Exit(0)
	}
	if len(args) < 2 || args[0] != "acp" || args[1] != "--stdio" {
		fmt.Fprintf(os.Stderr, "unexpected args: %v\n", args)
		os.Exit(2)
	}

	var writeMu sync.Mutex
	writeFrame := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}

	type rpcMsg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
	}

	var (
		mu            sync.Mutex
		pendingClient = make(map[string]chan rpcMsg)
	)

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if len(msg.ID) > 0 && msg.Method == "" {
			idStr := strings.Trim(string(msg.ID), `"`)
			mu.Lock()
			ch, ok := pendingClient[idStr]
			if ok {
				delete(pendingClient, idStr)
			}
			mu.Unlock()
			if ok {
				ch <- msg
			}
			continue
		}

		switch msg.Method {
		case "initialize":
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"loadSession":        true,
						"promptCapabilities": map[string]any{"image": true},
						"mcpCapabilities":    map[string]any{"http": true, "sse": false},
					},
					"agentInfo": map[string]any{"name": "antigravity", "version": "1.5.18"},
				},
			})

		case "session/new":
			var p struct {
				MCPServers json.RawMessage `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if path := os.Getenv("NOVA_SERVER_ACP_MCP_FILE"); path != "" && len(p.MCPServers) > 2 {
				_ = os.WriteFile(path, p.MCPServers, 0o600)
			}
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"sessionId": "e2e_acp_sess_1",
					"configOptions": []map[string]any{
						{
							"id":           "model",
							"category":     "model",
							"type":         "select",
							"currentValue": "gemini-2.5-pro",
							"options": []map[string]any{
								{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
							},
						},
					},
				},
			})

		case "session/prompt":
			rawID := append(json.RawMessage(nil), msg.ID...)
			go func() {
				// Request interactive permission from Nova daemon & UI.
				ch := make(chan rpcMsg, 1)
				mu.Lock()
				pendingClient["perm_e2e_1"] = ch
				mu.Unlock()

				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      "perm_e2e_1",
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": "e2e_acp_sess_1",
						"toolCall": map[string]any{
							"toolCallId": "tc_e2e_1",
							"title":      "Run git status",
							"kind":       "execute",
							"status":     "pending",
							"rawInput":   map[string]any{"command": "git status"},
						},
						"options": []map[string]any{
							{"optionId": "allow_once_id", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "reject_once_id", "name": "Deny", "kind": "reject_once"},
						},
					},
				})

				resp := <-ch
				var out struct {
					Outcome struct {
						Outcome  string `json:"outcome"`
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				}
				_ = json.Unmarshal(resp.Result, &out)

				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "e2e_acp_sess_1",
						"update": map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": "Permission granted."},
						},
					},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": "e2e_acp_sess_1",
						"update": map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": "Resolved with " + out.Outcome.OptionID},
						},
					},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      rawID,
					"result":  map[string]any{"stopReason": "end_turn"},
				})
			}()
		}
	}
	os.Exit(0)
}

func TestServer_AntigravityACPThreadMCPAndPermissionResolution(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	tmpDir := t.TempDir()
	scriptPath := filepath.Join(tmpDir, "fake-agy-e2e")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestHelperServerACPProcess$ -- \"$@\"\n", exe)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake-agy-e2e: %v", err)
	}
	mcpRecordPath := filepath.Join(tmpDir, "recorded_mcp.json")

	agyAdapter := provider.NewAntigravityAdapter(provider.AntigravityConfig{
		BinaryPath:            scriptPath,
		ProbeTimeout:          3 * time.Second,
		ModelDiscoveryTimeout: 5 * time.Second,
		KillGrace:             300 * time.Millisecond,
		Env: map[string]string{
			"NOVA_SERVER_ACP_HELPER":   "1",
			"NOVA_SERVER_ACP_MCP_FILE": mcpRecordPath,
		},
	})

	srv := startTestServer(t, agyAdapter)
	c := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// 1. Verify provider.list returns Antigravity with live model discovery.
	provRes, err := c.ProviderList(ctx)
	if err != nil {
		t.Fatalf("ProviderList: %v", err)
	}
	provs := provRes.Providers
	if len(provs) != 1 || provs[0].ID != provider.AntigravityDriverID || !provs[0].Authenticated || provs[0].DefaultModel != "gemini-2.5-pro" {
		t.Fatalf("unexpected providers: %+v", provs)
	}

	// 2. Create project and Antigravity thread in supervised mode.
	repoDir := initTempGitRepo(t)
	proj, err := c.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "ACP Project",
		RootPath: repoDir,
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	thread, err := c.ThreadCreate(ctx, protocol.ThreadCreateParams{
		ProjectID:      proj.ID,
		Title:          "Antigravity E2E",
		ProviderID:     provider.AntigravityDriverID,
		ModelID:        "gemini-2.5-pro",
		PermissionMode: protocol.PermissionSupervised,
		WorktreePath:   repoDir,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	// 3. Subscribe to realtime deltas before sending user message.
	sub, err := c.SubscribeThread(ctx, protocol.SubscribeThreadParams{ThreadID: thread.ID})
	if err != nil {
		t.Fatalf("SubscribeThread: %v", err)
	}
	defer sub.Cancel()

	if _, err := c.MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: thread.ID,
		Text:     "Check git status",
	}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}

	// 4. Observe pending permission prompt, resolve via `request.resolve`, and await turn completion.
	var (
		resolvedReq bool
		gotText     strings.Builder
		gotTurnEnd  bool
	)
	for !gotTurnEnd {
		var ev protocol.RealtimeEvent
		ok, err := sub.NextContext(ctx, &ev)
		if err != nil {
			t.Fatalf("sub.NextContext (resolvedReq=%v text=%q): %v", resolvedReq, gotText.String(), err)
		}
		if !ok {
			t.Fatal("subscription closed early")
		}
		if ev.Type != protocol.RealtimeDelta || ev.Delta == nil {
			continue
		}
		switch ev.Delta.Kind {
		case protocol.DeltaRuntimeRequest:
			req := ev.Delta.RuntimeRequest.Request
			if req.Status == protocol.RequestStatusPending && !resolvedReq {
				if req.Kind != protocol.RequestKindPermission || req.Command != "git status" {
					t.Fatalf("unexpected RuntimeRequest: %+v", req)
				}
				resolvedReq = true
				if _, err := c.RequestResolve(ctx, protocol.RequestResolveParams{
					ID: req.ID,
					Resolution: protocol.RuntimeRequestResolution{
						Decision: "allow",
					},
				}); err != nil {
					t.Fatalf("RequestResolve: %v", err)
				}
			}
		case protocol.DeltaTextDelta:
			if ev.Delta.Text != nil {
				gotText.WriteString(ev.Delta.Text.Delta)
			}
		case protocol.DeltaTurnEnd:
			if ev.Delta.TurnEnd != nil && ev.Delta.TurnEnd.Outcome != "settled" {
				t.Fatalf("expected settled outcome, got %+v", ev.Delta.TurnEnd)
			}
			gotTurnEnd = true
		}
	}

	if !resolvedReq {
		t.Fatal("expected interactive permission request to be received and resolved")
	}
	if gotText.String() != "Resolved with allow_once_id" {
		t.Fatalf("unexpected assistant response: %q", gotText.String())
	}

	// 5. Verify `nova` MCP server was injected into ACP `session/new`!
	rawMCP, err := os.ReadFile(mcpRecordPath)
	if err != nil {
		t.Fatalf("expected nova MCP config to be passed to session/new: %v", err)
	}
	var mcpServers []struct {
		Name    string   `json:"name"`
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}
	if err := json.Unmarshal(rawMCP, &mcpServers); err != nil {
		t.Fatalf("unmarshal recorded mcpServers: %v", err)
	}
	foundNova := false
	for _, srv := range mcpServers {
		if srv.Name == "nova" && srv.Command != "" && len(srv.Args) >= 1 && srv.Args[0] == "mcp" {
			foundNova = true
			if !strings.Contains(strings.Join(srv.Args, " "), thread.ID) {
				t.Fatalf("expected nova mcp args to include thread ID %s, got %v", thread.ID, srv.Args)
			}
		}
	}
	if !foundNova {
		t.Fatalf("expected built-in 'nova' MCP server in ACP session/new mcpServers, got: %s", string(rawMCP))
	}
}
