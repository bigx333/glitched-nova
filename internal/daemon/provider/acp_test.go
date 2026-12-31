package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// TestHelperACPProcess is invoked as a subprocess by ACP tests to emulate
// a full ACP JSON-RPC 2.0 stdio agent (like `agy acp --stdio`).
func TestHelperACPProcess(t *testing.T) {
	if os.Getenv("NOVA_ACP_HELPER") != "1" {
		return
	}
	args := extractHelperArgs(os.Args)
	runHelperACP(args)
	os.Exit(0)
}

func makeACPHelperBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	scriptPath := filepath.Join(t.TempDir(), "fake-agy")
	script := fmt.Sprintf("#!/bin/sh\nexec %q -test.run=^TestHelperACPProcess$ -- \"$@\"\n", exe)
	testscript.Write(t, scriptPath, script)
	return scriptPath
}

func helperAntigravityAdapter(t *testing.T, mode string, extraEnv map[string]string) *ACPAdapter {
	t.Helper()
	env := map[string]string{
		"NOVA_ACP_HELPER": "1",
		"ACP_HELPER_MODE": mode,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return NewAntigravityAdapter(AntigravityConfig{
		BinaryPath:            makeACPHelperBinary(t),
		ProbeTimeout:          3 * time.Second,
		ModelDiscoveryTimeout: 5 * time.Second,
		KillGrace:             300 * time.Millisecond,
		HeartbeatInterval:     40 * time.Millisecond,
		Env:                   env,
	})
}

func runHelperACP(args []string) {
	mode := os.Getenv("ACP_HELPER_MODE")
	if mode == "" {
		mode = "config_options"
	}
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("1.5.18")
		return
	}
	if len(args) < 2 || args[0] != "acp" || args[1] != "--stdio" {
		fmt.Fprintf(os.Stderr, "unexpected acp args: %v\n", args)
		os.Exit(2)
	}

	if recordPath := os.Getenv("ACP_HELPER_ARGS_FILE"); recordPath != "" {
		raw, _ := json.Marshal(args)
		_ = os.WriteFile(recordPath, raw, 0o600)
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
		Error  *acpRPCError    `json:"error"`
	}

	var (
		mu              sync.Mutex
		pendingClient   = make(map[string]chan rpcMsg)
		nextServerReqID int64
		cancelCh        = make(chan struct{}, 4)
		currentModel    = "gemini-2.5-pro"
		currentMode     = "default"
		currentEffort   = "medium"
		sessionID       = "acp_sess_100"
		recordedMCP     json.RawMessage
		recordedSets    []map[string]any
		recordedPrompts []json.RawMessage
	)

	sendClientRequest := func(method string, params any) rpcMsg {
		mu.Lock()
		nextServerReqID++
		id := fmt.Sprintf("srv_%d", nextServerReqID)
		ch := make(chan rpcMsg, 1)
		pendingClient[id] = ch
		mu.Unlock()

		writeFrame(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		return <-ch
	}

	buildConfigOptions := func() []map[string]any {
		return []map[string]any{
			{
				"id":           "model",
				"name":         "Model",
				"category":     "model",
				"type":         "select",
				"currentValue": currentModel,
				"options": []map[string]any{
					{
						"group": "Gemini",
						"name":  "Gemini Models",
						"options": []map[string]any{
							{"value": "gemini-2.5-flash", "name": "Gemini 2.5 Flash", "description": "Fast model"},
							{"value": "gemini-2.5-pro", "name": "Gemini 2.5 Pro", "description": "Reasoning model"},
						},
					},
					{"value": "claude-sonnet-4-5", "name": "Claude Sonnet 4.5", "description": "Partner model"},
				},
			},
			{
				"id":           "mode",
				"name":         "Mode",
				"category":     "mode",
				"type":         "select",
				"currentValue": currentMode,
				"options": []map[string]any{
					{"value": "default", "name": "Default"},
					{"value": "plan", "name": "Plan"},
					{"value": "accept_edits", "name": "Accept Edits"},
					{"value": "bypass_permissions", "name": "Bypass Permissions"},
				},
			},
			{
				"id":           "thought_level",
				"name":         "Thinking",
				"category":     "thought_level",
				"type":         "select",
				"currentValue": currentEffort,
				"options": []map[string]any{
					{"value": "low", "name": "Low"},
					{"value": "medium", "name": "Medium"},
					{"value": "high", "name": "High"},
					{"value": "max", "name": "Max"},
				},
			},
		}
	}

	dumpState := func() {
		stateFile := os.Getenv("ACP_HELPER_STATE_FILE")
		if stateFile == "" {
			return
		}
		mu.Lock()
		payload := map[string]any{
			"mcpServers": json.RawMessage(recordedMCP),
			"sets":       recordedSets,
			"prompts":    recordedPrompts,
			"model":      currentModel,
			"mode":       currentMode,
			"effort":     currentEffort,
		}
		mu.Unlock()
		raw, _ := json.Marshal(payload)
		_ = os.WriteFile(stateFile, raw, 0o600)
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg rpcMsg
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}

		// Handle client response to server-initiated request.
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
			caps := map[string]any{
				"loadSession": true,
				"promptCapabilities": map[string]any{
					"image": true,
				},
				"mcpCapabilities": map[string]any{
					"http": true,
					"sse":  false,
				},
			}
			if mode == "turn_usage" {
				caps["_meta"] = map[string]any{"antigravity": map[string]any{"turnUsage": true}}
			}
			result := map[string]any{
				"protocolVersion":   1,
				"agentCapabilities": caps,
				"agentInfo": map[string]any{
					"name":    "antigravity",
					"title":   "Antigravity",
					"version": "1.5.18",
				},
			}
			if mode == "unauthenticated" {
				result["authMethods"] = []map[string]any{
					{"id": "google", "name": "Google Sign-In", "description": "Run agy acp --login"},
				}
			}
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result":  result,
			})

		case "session/new":
			if mode == "unauthenticated" {
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"error": map[string]any{
						"code":    -32000,
						"message": "Authentication required",
					},
				})
				continue
			}
			var p struct {
				Cwd        string          `json:"cwd"`
				MCPServers json.RawMessage `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			recordedMCP = append(json.RawMessage(nil), p.MCPServers...)
			mu.Unlock()
			dumpState()

			if mode == "legacy_models" {
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"sessionId": sessionID,
						"models": map[string]any{
							"currentModelId": "gemini-2.5-pro",
							"availableModels": []map[string]any{
								{"modelId": "gemini-2.5-flash", "name": "Gemini 2.5 Flash"},
								{"modelId": "gemini-2.5-pro", "name": "Gemini 2.5 Pro"},
							},
						},
						"modes": map[string]any{
							"currentModeId": "default",
							"availableModes": []map[string]any{
								{"id": "default", "name": "Default"},
								{"id": "plan", "name": "Plan"},
							},
						},
					},
				})
			} else {
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"sessionId":     sessionID,
						"configOptions": buildConfigOptions(),
					},
				})
			}

		case "session/load":
			var p struct {
				SessionID  string          `json:"sessionId"`
				Cwd        string          `json:"cwd"`
				MCPServers json.RawMessage `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if mode == "load_fail" || p.SessionID == "stale_sess" {
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"error": map[string]any{
						"code":    -32002,
						"message": "session not found",
					},
				})
				continue
			}
			sessionID = p.SessionID
			// Emit historical replay chunk during session/load (must be suppressed by adapter!).
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": sessionID,
					"update": map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": "HISTORICAL_REPLAY_SHOULD_NOT_EMIT"},
					},
				},
			})
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"sessionId":     sessionID,
					"configOptions": buildConfigOptions(),
				},
			})

		case "session/set_config_option":
			var p struct {
				ConfigID string `json:"configId"`
				Value    string `json:"value"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			switch p.ConfigID {
			case "model":
				currentModel = p.Value
			case "mode":
				currentMode = p.Value
			case "thought_level":
				currentEffort = p.Value
			}
			recordedSets = append(recordedSets, map[string]any{"method": msg.Method, "configId": p.ConfigID, "value": p.Value})
			mu.Unlock()
			dumpState()
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"configOptions": buildConfigOptions(),
				},
			})

		case "session/set_model":
			var p struct {
				ModelID string `json:"modelId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			currentModel = p.ModelID
			recordedSets = append(recordedSets, map[string]any{"method": msg.Method, "modelId": p.ModelID})
			mu.Unlock()
			dumpState()
			writeFrame(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})

		case "session/set_mode":
			var p struct {
				ModeID string `json:"modeId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			mu.Lock()
			currentMode = p.ModeID
			recordedSets = append(recordedSets, map[string]any{"method": msg.Method, "modeId": p.ModeID})
			mu.Unlock()
			dumpState()
			writeFrame(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": map[string]any{}})

		case "session/cancel":
			select {
			case cancelCh <- struct{}{}:
			default:
			}

		case "session/prompt":
			rawID := append(json.RawMessage(nil), msg.ID...)
			rawParams := append(json.RawMessage(nil), msg.Params...)
			mu.Lock()
			recordedPrompts = append(recordedPrompts, rawParams)
			mu.Unlock()
			dumpState()

			// Run prompt handling in a goroutine so the main stdin scanner stays
			// free to receive permission responses and `session/cancel` notifications!
			go func() {
				var p struct {
					SessionID string `json:"sessionId"`
					Prompt    []struct {
						Type     string `json:"type"`
						Text     string `json:"text"`
						Data     string `json:"data"`
						MimeType string `json:"mimeType"`
					} `json:"prompt"`
				}
				_ = json.Unmarshal(rawParams, &p)
				var userText string
				for _, blk := range p.Prompt {
					if blk.Type == "text" && !strings.HasPrefix(blk.Text, "[System Instructions]") {
						userText = blk.Text
						break
					}
				}

				switch {
				case strings.HasPrefix(userText, "stream_full"):
					// Test defensive client fs/read_text_file call -> expects -32601 without hanging.
					fsResp := sendClientRequest("fs/read_text_file", map[string]any{
						"sessionId": p.SessionID,
						"path":      "/tmp/nonexistent",
					})
					if fsResp.Error == nil || fsResp.Error.Code != -32601 {
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"id":      rawID,
							"error":   map[string]any{"code": -32099, "message": "expected -32601 for fs/read_text_file"},
						})
						return
					}

					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_thought_chunk",
								"content":       map[string]any{"type": "text", "text": "Analyzing workspace..."},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "plan",
								"entries": []map[string]any{
									{"content": "Inspect files", "status": "completed"},
									{"content": "Run tests", "status": "in_progress"},
								},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "tool_call",
								"toolCallId":    "tc_1",
								"title":         "Run go test",
								"kind":          "execute",
								"status":        "in_progress",
								"rawInput":      map[string]any{"command": "go test ./..."},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "tool_call_update",
								"toolCallId":    "tc_1",
								"status":        "completed",
								"rawOutput":     map[string]any{"output": "ok glitched-nova/internal/daemon/provider"},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "All tests "},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "passed!"},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "usage_update",
								"used":          4200,
								"size":          100000,
								"inputTokens":   3000,
								"outputTokens":  1200,
								"cost":          map[string]any{"amount": 0.015, "currency": "USD"},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"id":      rawID,
						"result": map[string]any{
							"stopReason": "end_turn",
							"_meta": map[string]any{
								"usage": map[string]any{
									"inputTokens":  3000,
									"outputTokens": 1200,
									"totalTokens":  4200,
								},
							},
						},
					})

				case strings.HasPrefix(userText, "updates:"):
					var updates []json.RawMessage
					_ = json.Unmarshal([]byte(strings.TrimPrefix(userText, "updates:")), &updates)
					end := map[string]any{"stopReason": "end_turn"}
					for _, u := range updates {
						if bytes.Contains(u, []byte(`"stopReason"`)) {
							_ = json.Unmarshal(u, &end)
							continue
						}
						writeFrame(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": u}})
					}
					writeFrame(map[string]any{"jsonrpc": "2.0", "id": rawID, "result": end})

				case strings.HasPrefix(userText, "ask_permission"):
					permResp := sendClientRequest("session/request_permission", map[string]any{
						"sessionId": p.SessionID,
						"toolCall": map[string]any{
							"toolCallId": "tc_perm_1",
							"title":      "Run shell command",
							"kind":       "execute",
							"status":     "pending",
							"rawInput":   map[string]any{"command": "rm -rf build/tmp"},
							"locations":  []map[string]any{{"path": "build/tmp"}},
						},
						"options": []map[string]any{
							{"optionId": "opt_allow_once", "name": "Allow once", "kind": "allow_once"},
							{"optionId": "opt_allow_always", "name": "Always allow", "kind": "allow_always"},
							{"optionId": "opt_reject_once", "name": "Deny", "kind": "reject_once"},
							{"optionId": "opt_reject_always", "name": "Never allow", "kind": "reject_always"},
						},
					})
					var outcome struct {
						Outcome struct {
							Outcome  string `json:"outcome"`
							OptionID string `json:"optionId"`
						} `json:"outcome"`
					}
					_ = json.Unmarshal(permResp.Result, &outcome)

					if outcome.Outcome.Outcome == "cancelled" {
						// Wait briefly for session/cancel notification to verify cancellation path.
						select {
						case <-cancelCh:
						case <-time.After(1 * time.Second):
						}
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"id":      rawID,
							"result":  map[string]any{"stopReason": "cancelled"},
						})
						return
					}

					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "perm:" + outcome.Outcome.OptionID},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"id":      rawID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})

				default:
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "session/update",
						"params": map[string]any{
							"sessionId": p.SessionID,
							"update": map[string]any{
								"sessionUpdate": "agent_message_chunk",
								"content":       map[string]any{"type": "text", "text": "echo:" + userText},
							},
						},
					})
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"id":      rawID,
						"result":  map[string]any{"stopReason": "end_turn"},
					})
				}
			}()
		}
	}
}

func TestACPAdapter_ProbeAndModels_ConfigOptionsSchema(t *testing.T) {
	ctx := context.Background()
	adapter := helperAntigravityAdapter(t, "config_options", nil)

	caps := adapter.Capabilities()
	if !caps.Streaming || !caps.ResumeSession || !caps.ToolUse || !caps.Images || caps.SteerInFlight {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	info, err := adapter.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.Available || !info.Authenticated {
		t.Fatalf("expected available & authenticated, got: %+v", info)
	}
	if info.ID != AntigravityDriverID || info.Name != "Antigravity" || info.Version != "1.5.18" {
		t.Fatalf("unexpected provider metadata: %+v", info)
	}
	if info.DefaultModel != "gemini-2.5-pro" {
		t.Fatalf("expected default model gemini-2.5-pro, got %q", info.DefaultModel)
	}
	if len(info.Models) != 3 {
		t.Fatalf("expected 3 models (2 grouped + 1 flat), got %d: %+v", len(info.Models), info.Models)
	}
	if info.Models[0].ID != "gemini-2.5-pro" || !slices.Contains(info.Models[0].Tags, "default") {
		t.Fatalf("expected default model first with default tag, got %+v", info.Models[0])
	}

	cached, def := adapter.CachedModels()
	if def != "gemini-2.5-pro" || len(cached) != 3 {
		t.Fatalf("unexpected cached models: def=%q len=%d", def, len(cached))
	}
	models, err := adapter.Models(ctx)
	if err != nil || len(models) != 3 {
		t.Fatalf("Models: err=%v len=%d", err, len(models))
	}
}

func TestACPAdapter_ProbeAndModels_LegacyModelsSchema(t *testing.T) {
	ctx := context.Background()
	adapter := helperAntigravityAdapter(t, "legacy_models", nil)

	info, err := adapter.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.Available || !info.Authenticated {
		t.Fatalf("expected available & authenticated, got: %+v", info)
	}
	if info.DefaultModel != "gemini-2.5-pro" || len(info.Models) != 2 {
		t.Fatalf("unexpected legacy models: def=%q models=%+v", info.DefaultModel, info.Models)
	}
	if info.Models[0].ID != "gemini-2.5-pro" {
		t.Fatalf("expected default model moved to index 0, got %+v", info.Models)
	}
}

func TestACPAdapter_Probe_Unauthenticated(t *testing.T) {
	ctx := context.Background()
	adapter := helperAntigravityAdapter(t, "unauthenticated", nil)

	info, err := adapter.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe should not return fatal error when unauthenticated: %v", err)
	}
	if !info.Available {
		t.Fatalf("expected Available=true, got %+v", info)
	}
	if info.Authenticated {
		t.Fatalf("expected Authenticated=false, got %+v", info)
	}
	if !strings.Contains(info.Error, "agy acp --login") {
		t.Fatalf("expected actionable login hint, got %q", info.Error)
	}
	if len(info.Models) != 0 {
		t.Fatalf("expected no hardcoded models when unauthenticated, got %+v", info.Models)
	}
}

func TestACPAdapter_SessionMCPStreamingAndConfig(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	stateFile := filepath.Join(tmpDir, "state.json")

	// Write a Nova-style MCP config JSON with stdio (nova + custom env) + HTTP + SSE.
	mcpPath := filepath.Join(tmpDir, "mcp.json")
	mcpDoc := map[string]any{
		"mcpServers": map[string]any{
			"nova": map[string]any{
				"command": "/usr/local/bin/nova",
				"args":    []string{"mcp", "--data-dir", "/tmp/nova", "--thread", "thr_1"},
				"env": map[string]string{
					"Z_VAR": "last",
					"A_VAR": "first",
				},
			},
			"remote_http": map[string]any{
				"type": "http",
				"url":  "https://mcp.example.com/rpc",
				"headers": map[string]string{
					"X-B":           "2",
					"Authorization": "Bearer tok",
				},
			},
			"remote_sse": map[string]any{
				"type": "sse",
				"url":  "https://sse.example.com/events",
			},
		},
	}
	rawMCP, _ := json.Marshal(mcpDoc)
	if err := os.WriteFile(mcpPath, rawMCP, 0o600); err != nil {
		t.Fatal(err)
	}

	adapter := helperAntigravityAdapter(t, "config_options", map[string]string{
		"ACP_HELPER_STATE_FILE": stateFile,
	})

	ctrl := NewTurnControl(ctx)
	sess, err := adapter.StartSession(ctx, SessionRequest{
		ThreadID:       "thr_1",
		RunID:          "run_1",
		Cwd:            tmpDir,
		Model:          "gemini-2.5-flash",
		Effort:         protocol.EffortHigh,
		PermissionMode: protocol.PermissionPlan,
		SystemPrompt:   "You are Captain Nova. Use nova MCP tools.",
		MCPConfigPath:  mcpPath,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer func() { _ = sess.Close() }()

	startEv := waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)
	if startEv.SessionStarted.ProviderID != AntigravityDriverID || startEv.SessionStarted.Model != "gemini-2.5-flash" {
		t.Fatalf("unexpected SessionStarted: %+v", startEv.SessionStarted)
	}

	// Verify Steer returns ErrUnsupported.
	if err := sess.Steer(ctx, "st_1", "nope", nil); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported from Steer, got %v", err)
	}

	// Send turn with image attachment + non-image attachment.
	imgPath := filepath.Join(tmpDir, "tiny.png")
	// Minimal PNG header bytes.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sess.SendTurn(ctx, TurnInput{
		TurnID:    "turn_1",
		MessageID: "msg_1",
		Text:      "stream_full",
		Attachments: []TurnAttachment{
			{Filename: "tiny.png", MimeType: "image/png", Path: imgPath},
			{Filename: "notes.txt", MimeType: "text/plain", Path: filepath.Join(tmpDir, "notes.txt")},
		},
	}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}

	var (
		gotTurnStart  bool
		reasoningText strings.Builder
		assistantText strings.Builder
		toolRunning   bool
		toolDone      bool
		gotUsage      bool
		gotContext    bool
		gotComplete   *TurnCompletedEvent
	)
	deadline := time.After(5 * time.Second)
	for gotComplete == nil {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatal("events channel closed before TurnCompleted")
			}
			switch ev.Kind {
			case EventTurnStarted:
				gotTurnStart = true
			case EventReasoningDelta:
				reasoningText.WriteString(ev.ReasoningDelta.Delta)
			case EventTextDelta:
				assistantText.WriteString(ev.TextDelta.Delta)
			case EventToolCallUpdate:
				if ev.ToolCallUpdate.ToolCallID == "tc_1" {
					if ev.ToolCallUpdate.Phase == protocol.TurnPhaseRunning {
						toolRunning = true
					}
					if ev.ToolCallUpdate.Phase == protocol.TurnPhaseDone && strings.Contains(ev.ToolCallUpdate.OutputPreview, "ok glitched-nova/internal/daemon/provider") {
						toolDone = true
					}
				}
			case EventUsageUpdate:
				if ev.UsageUpdate.Usage.InputTokens == 3000 && ev.UsageUpdate.Usage.OutputTokens == 1200 {
					gotUsage = true
				}
				if ev.UsageUpdate.ContextUsage != nil && ev.UsageUpdate.ContextUsage.LimitTokens == 100000 {
					gotContext = true
				}
			case EventTurnCompleted:
				gotComplete = ev.TurnCompleted
			}
		case <-deadline:
			t.Fatal("timed out waiting for TurnCompleted")
		}
	}

	if !gotTurnStart || !toolRunning || !toolDone || !gotUsage || !gotContext {
		t.Fatalf("missing expected stream events: start=%v toolRun=%v toolDone=%v usage=%v ctx=%v",
			gotTurnStart, toolRunning, toolDone, gotUsage, gotContext)
	}
	if assistantText.String() != "All tests passed!" {
		t.Fatalf("unexpected assistant text: %q", assistantText.String())
	}
	if !strings.Contains(reasoningText.String(), "Analyzing workspace...") || !strings.Contains(reasoningText.String(), "Plan:") {
		t.Fatalf("expected thought + plan in reasoning stream, got %q", reasoningText.String())
	}
	if gotComplete.Outcome != "settled" || gotComplete.StopReason != "end_turn" {
		t.Fatalf("unexpected TurnCompleted: %+v", gotComplete)
	}

	// Verify helper recorded exact MCP servers, config option updates, system prompt, and attachments.
	rawState, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read stateFile: %v", err)
	}
	var st struct {
		MCPServers []struct {
			Type    string         `json:"type"`
			Name    string         `json:"name"`
			Command string         `json:"command"`
			Args    []string       `json:"args"`
			Env     []acpNameValue `json:"env"`
			URL     string         `json:"url"`
			Headers []acpNameValue `json:"headers"`
		} `json:"mcpServers"`
		Model   string            `json:"model"`
		Mode    string            `json:"mode"`
		Effort  string            `json:"effort"`
		Prompts []json.RawMessage `json:"prompts"`
	}
	if err := json.Unmarshal(rawState, &st); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	// Agent advertised http=true, sse=false -> should receive nova (stdio) + remote_http (http), NOT remote_sse.
	if len(st.MCPServers) != 2 {
		t.Fatalf("expected 2 MCP servers (nova + remote_http), got %d: %+v", len(st.MCPServers), st.MCPServers)
	}
	if st.MCPServers[0].Name != "nova" || st.MCPServers[0].Command != "/usr/local/bin/nova" {
		t.Fatalf("unexpected nova MCP server: %+v", st.MCPServers[0])
	}
	if len(st.MCPServers[0].Env) != 2 || st.MCPServers[0].Env[0].Name != "A_VAR" || st.MCPServers[0].Env[1].Name != "Z_VAR" {
		t.Fatalf("expected sorted env array for nova MCP server, got %+v", st.MCPServers[0].Env)
	}
	if st.MCPServers[1].Name != "remote_http" || st.MCPServers[1].Type != "http" || len(st.MCPServers[1].Headers) != 2 {
		t.Fatalf("unexpected remote_http MCP server: %+v", st.MCPServers[1])
	}
	if st.Model != "gemini-2.5-flash" || st.Mode != "plan" || st.Effort != "high" {
		t.Fatalf("expected model/mode/effort applied via configOptions, got model=%q mode=%q effort=%q", st.Model, st.Mode, st.Effort)
	}
	if len(st.Prompts) != 1 || !strings.Contains(string(st.Prompts[0]), "Captain Nova") || !strings.Contains(string(st.Prompts[0]), `"type":"image"`) {
		t.Fatalf("expected system prompt and image block in prompt payload, got %s", string(st.Prompts[0]))
	}
}

func TestACPAdapter_PermissionsInteractiveAndCancel(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	adapter := helperAntigravityAdapter(t, "config_options", nil)

	ctrl := NewTurnControl(ctx)
	sess, err := adapter.StartSession(ctx, SessionRequest{
		ThreadID:       "thr_perm",
		Cwd:            tmpDir,
		PermissionMode: protocol.PermissionSupervised,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer func() { _ = sess.Close() }()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	cases := []struct {
		name       string
		resolution map[string]any
		wantText   string
	}{
		{name: "allow_once", resolution: map[string]any{"decision": "allow"}, wantText: "perm:opt_allow_once"},
		{name: "allow_always", resolution: map[string]any{"decision": "always"}, wantText: "perm:opt_allow_always"},
		{name: "reject_once", resolution: map[string]any{"decision": "deny"}, wantText: "perm:opt_reject_once"},
	}

	for _, tc := range cases {
		if err := sess.SendTurn(ctx, TurnInput{Text: "ask_permission"}); err != nil {
			t.Fatalf("%s SendTurn: %v", tc.name, err)
		}
		reqEv := waitEvent(t, sess.Events(), EventRuntimeRequest, 3*time.Second)
		req := reqEv.RuntimeRequest.Request
		if !req.RawInput {
			t.Error("its text isn't marked as the tool's input")
		}
		if req.Kind != protocol.RequestKindPermission || req.Command != "rm -rf build/tmp" || req.TargetPath != "build/tmp" {
			t.Fatalf("%s unexpected RuntimeRequest: %+v", tc.name, req)
		}
		if err := sess.RespondRequest(ctx, req.ID, tc.resolution); err != nil {
			t.Fatalf("%s RespondRequest: %v", tc.name, err)
		}
		var text strings.Builder
		for {
			ev := waitAnyEvent(t, sess.Events(), 3*time.Second)
			if ev.Kind == EventTextDelta {
				text.WriteString(ev.TextDelta.Delta)
			}
			if ev.Kind == EventTurnCompleted {
				if ev.TurnCompleted.Outcome != "settled" {
					t.Fatalf("%s expected settled, got %+v", tc.name, ev.TurnCompleted)
				}
				break
			}
		}
		if text.String() != tc.wantText {
			t.Fatalf("%s expected %q, got %q", tc.name, tc.wantText, text.String())
		}
	}

	// Test StopTurn cancelling an active permission request + sending session/cancel.
	if err := sess.SendTurn(ctx, TurnInput{Text: "ask_permission"}); err != nil {
		t.Fatalf("cancel SendTurn: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventRuntimeRequest, 3*time.Second)
	if err := ctrl.StopTurn(ctx); err != nil {
		t.Fatalf("StopTurn: %v", err)
	}
	compEv := waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	if compEv.TurnCompleted.Outcome != "interrupted" || compEv.TurnCompleted.StopReason != "cancelled" {
		t.Fatalf("expected interrupted/cancelled on StopTurn, got %+v", compEv.TurnCompleted)
	}

	// Test PermissionFullAccess: passes --dangerously-skip-permissions AND auto-approves permission prompt!
	argsFile := filepath.Join(tmpDir, "full_args.json")
	fullAdapter := helperAntigravityAdapter(t, "config_options", map[string]string{
		"ACP_HELPER_ARGS_FILE": argsFile,
	})
	fullSess, err := fullAdapter.StartSession(ctx, SessionRequest{
		ThreadID:       "thr_full",
		Cwd:            tmpDir,
		PermissionMode: protocol.PermissionFullAccess,
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatalf("StartSession(full_access): %v", err)
	}
	defer func() { _ = fullSess.Close() }()
	_ = waitEvent(t, fullSess.Events(), EventSessionStarted, 3*time.Second)

	rawArgs, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read argsFile: %v", err)
	}
	if !strings.Contains(string(rawArgs), "--dangerously-skip-permissions") {
		t.Fatalf("expected --dangerously-skip-permissions in full_access args, got %s", string(rawArgs))
	}

	if err := fullSess.SendTurn(ctx, TurnInput{Text: "ask_permission"}); err != nil {
		t.Fatalf("full_access SendTurn: %v", err)
	}
	var fullText strings.Builder
	for {
		ev := waitAnyEvent(t, fullSess.Events(), 3*time.Second)
		if ev.Kind == EventRuntimeRequest {
			t.Fatalf("expected auto-approval without RuntimeRequest in full_access mode, got %+v", ev.RuntimeRequest)
		}
		if ev.Kind == EventTextDelta {
			fullText.WriteString(ev.TextDelta.Delta)
		}
		if ev.Kind == EventTurnCompleted {
			break
		}
	}
	if fullText.String() != "perm:opt_allow_once" {
		t.Fatalf("expected auto-approved allow_once, got %q", fullText.String())
	}
}

func TestACPAdapter_SessionLoadAndFallback(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 1. Successful session/load resume (suppressing historical replay notification).
	adapter := helperAntigravityAdapter(t, "config_options", nil)
	sess, err := adapter.StartSession(ctx, SessionRequest{
		ThreadID:          "thr_res",
		ProviderSessionID: "existing_sess_77",
		Cwd:               tmpDir,
		SystemPrompt:      "Should not re-send system prompt on resume",
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatalf("StartSession(resume): %v", err)
	}
	defer func() { _ = sess.Close() }()

	startEv := waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)
	if !startEv.SessionStarted.Resumed || startEv.SessionStarted.ProviderSessionID != "existing_sess_77" {
		t.Fatalf("expected resumed session existing_sess_77, got %+v", startEv.SessionStarted)
	}

	if err := sess.SendTurn(ctx, TurnInput{Text: "hello_again"}); err != nil {
		t.Fatalf("SendTurn(resume): %v", err)
	}
	var text strings.Builder
	for {
		ev := waitAnyEvent(t, sess.Events(), 3*time.Second)
		if ev.Kind == EventTextDelta {
			text.WriteString(ev.TextDelta.Delta)
		}
		if ev.Kind == EventTurnCompleted {
			break
		}
	}
	if strings.Contains(text.String(), "HISTORICAL_REPLAY_SHOULD_NOT_EMIT") {
		t.Fatalf("historical replay from session/load leaked into live events: %q", text.String())
	}
	if text.String() != "echo:hello_again" {
		t.Fatalf("expected echo:hello_again, got %q", text.String())
	}

	// 2. Fallback to session/new when session/load returns error.
	fallbackSess, err := adapter.StartSession(ctx, SessionRequest{
		ThreadID:          "thr_fb",
		ProviderSessionID: "stale_sess",
		Cwd:               tmpDir,
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatalf("StartSession(fallback): %v", err)
	}
	defer func() { _ = fallbackSess.Close() }()

	fbEv := waitEvent(t, fallbackSess.Events(), EventSessionStarted, 3*time.Second)
	if fbEv.SessionStarted.Resumed || fbEv.SessionStarted.ProviderSessionID != "acp_sess_100" {
		t.Fatalf("expected clean fallback to session/new, got %+v", fbEv.SessionStarted)
	}
}

func TestAntigravityACPLiveSmoke(t *testing.T) {
	if os.Getenv("NOVA_LIVE_AGY_TEST") != "1" {
		t.Skip("set NOVA_LIVE_AGY_TEST=1 to run live smoke test against installed agy acp binary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adapter := NewAntigravityAdapter(AntigravityConfig{})
	info, err := adapter.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	t.Logf("Antigravity probe: available=%v authenticated=%v version=%q defaultModel=%q models=%d err=%q",
		info.Available, info.Authenticated, info.Version, info.DefaultModel, len(info.Models), info.Error)
	if !info.Available {
		t.Fatalf("expected agy binary to be available")
	}
}

func waitAnyEvent(t *testing.T, ch <-chan AgentEvent, timeout time.Duration) AgentEvent {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("events channel closed unexpectedly")
		}
		return ev
	case <-timer.C:
		t.Fatalf("timed out after %s waiting for event", timeout)
		return AgentEvent{}
	}
}

func TestACPAdapterSendsSkillsListOnFirstTurnOnly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	stateFile := filepath.Join(t.TempDir(), "acp_skills_state.json")
	adapter := helperAntigravityAdapter(t, "default", map[string]string{"ACP_HELPER_STATE_FILE": stateFile})

	sess, err := adapter.StartSession(ctx, SessionRequest{
		ThreadID:     "thr_acp_skills",
		Cwd:          t.TempDir(),
		SystemPrompt: "Base instructions",
		Skills: SessionSkills{
			Root: "/tmp/run-skills/h1",
			List: []SessionSkill{{
				Name:        "deploy",
				Description: "Ship staging",
				Path:        "/tmp/run-skills/h1/skills/deploy/SKILL.md",
			}},
		},
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer func() { _ = sess.Close() }()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	if err := sess.SendTurn(ctx, TurnInput{RunID: "r1", Text: "first turn"}); err != nil {
		t.Fatalf("SendTurn 1: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

	if err := sess.SendTurn(ctx, TurnInput{RunID: "r2", Text: "second turn"}); err != nil {
		t.Fatalf("SendTurn 2: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

	raw, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read stateFile: %v", err)
	}
	var st struct {
		Prompts []struct {
			Prompt []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"prompt"`
		} `json:"prompts"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	if len(st.Prompts) != 2 {
		t.Fatalf("prompts = %d, want 2", len(st.Prompts))
	}
	joinPrompt := func(idx int) string {
		var parts []string
		for _, blk := range st.Prompts[idx].Prompt {
			parts = append(parts, blk.Text)
		}
		return strings.Join(parts, "\n")
	}
	p1 := joinPrompt(0)
	if !strings.Contains(p1, "<glitched-nova-skills>") || !strings.Contains(p1, "/tmp/run-skills/h1/skills/deploy/SKILL.md") || !strings.Contains(p1, "first turn") {
		t.Fatalf("first turn missing skills or text: %s", p1)
	}
	p2 := joinPrompt(1)
	if strings.Contains(p2, "<glitched-nova-skills>") {
		t.Fatalf("second turn should not repeat <glitched-nova-skills>: %s", p2)
	}
}
