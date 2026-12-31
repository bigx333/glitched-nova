package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// TestHelperProcess is invoked as a subprocess by unit tests to emulate
// Claude Code CLI, Codex app-server, and process-group teardown behavior.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	mode := os.Getenv("HELPER_MODE")
	args := extractHelperArgs(os.Args)

	switch mode {
	case "claude":
		runHelperClaude(args)
	case "claude-prompt-pred":
		runHelperClaudePromptPred(args)
	case "codex":
		runHelperCodex(args)
	case "codex-prompt-pred":
		runHelperCodexPromptPred(args)
	case "codex-unauth":
		runHelperCodexUnauth(args)
	case "pgid-sleeper":
		runHelperPGIDSleeper()
	case "pgid-child":
		select {}
	default:
		fmt.Fprintf(os.Stderr, "unknown HELPER_MODE %q\n", mode)
		os.Exit(2)
	}
	os.Exit(0)
}

func extractHelperArgs(osArgs []string) []string {
	for i, a := range osArgs {
		if a == "--" {
			return osArgs[i+1:]
		}
	}
	return nil
}

func helperClaudeAdapter(t *testing.T) *ClaudeAdapter {
	t.Helper()
	return NewClaudeAdapter(ClaudeConfig{
		BinaryPath:        os.Args[0],
		ExtraArgs:         []string{"-test.run=TestHelperProcess", "--"},
		ProbeTimeout:      3 * time.Second,
		HeartbeatInterval: 40 * time.Millisecond,
		Env: map[string]string{
			"GO_WANT_HELPER_PROCESS": "1",
			"HELPER_MODE":            "claude",
			"CLAUDE_CONFIG_DIR":      t.TempDir(),
		},
	})
}

func helperCodexAdapter(t *testing.T, mode string) *CodexAdapter {
	t.Helper()
	if mode == "" {
		mode = "codex"
	}
	return NewCodexAdapter(CodexConfig{
		BinaryPath:        os.Args[0],
		ExtraArgs:         []string{"-test.run=TestHelperProcess", "--"},
		ProbeTimeout:      3 * time.Second,
		HeartbeatInterval: 40 * time.Millisecond,
		Env: map[string]string{
			"GO_WANT_HELPER_PROCESS": "1",
			"HELPER_MODE":            mode,
			"CODEX_HOME":             t.TempDir(),
		},
	})
}

// --- Helper Subprocess Implementations ---

func runHelperClaude(args []string) {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("2.1.12 (Claude Code)")
		return
	}
	if len(args) >= 3 && args[0] == "auth" && args[1] == "status" && args[2] == "--json" {
		fmt.Println(`{"loggedIn":true,"email":"dev@nova.local","subscriptionType":"max","authMethod":"oauth"}`)
		return
	}

	// Verify expected stream-json flags.
	var hasInput, hasOutput, hasVerbose bool
	var resumeID, model string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--input-format":
			if i+1 < len(args) && args[i+1] == "stream-json" {
				hasInput = true
			}
		case "--output-format":
			if i+1 < len(args) && args[i+1] == "stream-json" {
				hasOutput = true
			}
		case "--verbose":
			hasVerbose = true
		case "--resume":
			if i+1 < len(args) {
				resumeID = args[i+1]
			}
		case "--model":
			if i+1 < len(args) {
				model = args[i+1]
			}
		}
	}
	if !hasInput || !hasOutput || !hasVerbose {
		fmt.Fprintf(os.Stderr, "missing required stream-json args: %v\n", args)
		os.Exit(2)
	}

	sid := resumeID
	if sid == "" {
		sid = "claude_sess_42"
	}
	if model == "" {
		model = "claude-sonnet-4-6"
	}

	writeLine := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}

	writeLine(map[string]any{
		"type":       "system",
		"subtype":    "init",
		"session_id": sid,
		"model":      model,
		"tools":      []string{"Bash", "Read", "Edit"},
		"cwd":        ".",
	})

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var in map[string]any
		if err := json.Unmarshal([]byte(line), &in); err != nil {
			continue
		}
		if in["type"] == "control_request" {
			reqMap, _ := in["request"].(map[string]any)
			if reqMap["subtype"] == "get_usage" {
				reqID, _ := in["request_id"].(string)
				if os.Getenv("HELPER_USAGE") == "error" {
					writeLine(map[string]any{
						"type":     "control_response",
						"response": map[string]any{"subtype": "error", "request_id": reqID, "error": "Unknown subtype"},
					})
					continue
				}
				writeLine(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": reqID,
						"response": map[string]any{
							"subscription_type":     "max",
							"rate_limits_available": true,
							// Future relative to the real clock: the RateLimitStore expires windows past their reset.
							"rate_limits": map[string]any{
								"five_hour": map[string]any{"utilization": 42, "resets_at": time.Now().Add(3 * time.Hour).UTC().Format(time.RFC3339)},
								"seven_day": map[string]any{"utilization": 18, "resets_at": time.Now().Add(4 * 24 * time.Hour).UTC().Format(time.RFC3339)},
							},
						},
					},
				})
				continue
			}
			if reqMap["subtype"] == "initialize" {
				reqID, _ := in["request_id"].(string)
				writeLine(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": reqID,
						"response": map[string]any{
							"models": []map[string]any{
								{
									"value":                 "default",
									"resolvedModel":         "claude-opus-5-5",
									"displayName":           "Default (recommended)",
									"description":           "Use the default model (currently Opus 5.5) · $4/$20 per Mtok",
									"supportsEffort":        true,
									"supportedEffortLevels": []string{"low", "medium", "high", "xhigh", "max"},
								},
								{
									"value":                 "opus",
									"resolvedModel":         "claude-opus-5-5",
									"displayName":           "Opus",
									"description":           "Opus 5.5 · Best for everyday, complex tasks · $4/$20 per Mtok",
									"supportsEffort":        true,
									"supportedEffortLevels": []string{"low", "medium", "high", "xhigh", "max"},
								},
								{
									"value":                 "fable",
									"resolvedModel":         "claude-fable-5-2",
									"displayName":           "Fable",
									"description":           "Fable 5.2 · Most capable for hardest tasks",
									"supportsEffort":        true,
									"supportedEffortLevels": []string{"low", "medium", "high", "xhigh", "max"},
								},
								{
									"value":                 "sonnet",
									"resolvedModel":         "claude-sonnet-5-5",
									"displayName":           "Sonnet",
									"description":           "Sonnet 5.5 · Efficient for routine tasks · $2/$10 per Mtok",
									"supportsEffort":        true,
									"supportedEffortLevels": []string{"low", "medium", "high", "xhigh", "max"},
								},
							},
						},
					},
				})
			}
			continue
		}
		if in["type"] != "user" {
			continue
		}
		prompt := extractHelperUserText(in)

		switch prompt {
		case "ask_approval":
			// 1. Thinking + text + tool_use forming via stream_event.
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type": "message_start",
					"message": map[string]any{
						"id":    "msg_claude_1",
						"usage": map[string]any{"input_tokens": 120, "cache_read_input_tokens": 30},
					},
				},
			})
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 0,
					"delta": map[string]any{"type": "thinking_delta", "thinking": "Checking tests..."},
				},
			})
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 1,
					"delta": map[string]any{"type": "text_delta", "text": "Running "},
				},
			})
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 1,
					"delta": map[string]any{"type": "text_delta", "text": "go test."},
				},
			})
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_start",
					"index": 2,
					"content_block": map[string]any{
						"type": "tool_use",
						"id":   "toolu_1",
						"name": "Bash",
					},
				},
			})
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 2,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": `{"command":"go test ./..."}`},
				},
			})
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_stop",
					"index": 2,
				},
			})

			// 2. Ask for permission via control_request.
			writeLine(map[string]any{
				"type":       "control_request",
				"request_id": "perm_1",
				"request": map[string]any{
					"subtype":     "can_use_tool",
					"tool_name":   "Bash",
					"tool_use_id": "toolu_1",
					"input":       map[string]any{"command": "go test ./..."},
					"description": "Run unit tests",
				},
			})

			// Wait for control_response and optional steer before finishing.
			approved := false
			for scanner.Scan() {
				var resp map[string]any
				if json.Unmarshal(scanner.Bytes(), &resp) != nil {
					continue
				}
				if resp["type"] == "control_response" {
					inner, _ := resp["response"].(map[string]any)
					body, _ := inner["response"].(map[string]any)
					if inner["request_id"] == "perm_1" && body["behavior"] == "allow" {
						approved = true
					}
					break
				}
			}
			if !approved {
				fmt.Fprintln(os.Stderr, "expected allow control_response for perm_1")
				os.Exit(3)
			}

			// Emit tool_result user message.
			writeLine(map[string]any{
				"type": "user",
				"message": map[string]any{
					"role": "user",
					"content": []map[string]any{
						{
							"type":        "tool_result",
							"tool_use_id": "toolu_1",
							"content":     "PASS\nok glitched-nova/internal/daemon/provider 0.12s\n",
							"is_error":    false,
						},
					},
				},
			})

			// Emit duplicate assistant text block to verify deduplication.
			writeLine(map[string]any{
				"type": "assistant",
				"message": map[string]any{
					"id": "msg_claude_1",
					"content": []map[string]any{
						{"type": "text", "text": "Running go test."},
					},
				},
			})

			// Emit final result.
			writeLine(map[string]any{
				"type":           "result",
				"subtype":        "success",
				"session_id":     sid,
				"is_error":       false,
				"total_cost_usd": 0.0125,
				"usage": map[string]any{
					"input_tokens":            120,
					"output_tokens":           45,
					"cache_read_input_tokens": 30,
				},
			})

		case "steerable_turn":
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 0,
					"delta": map[string]any{"type": "text_delta", "text": "working..."},
				},
			})
			for scanner.Scan() {
				var steerIn map[string]any
				if json.Unmarshal(scanner.Bytes(), &steerIn) != nil {
					continue
				}
				if steerID, _ := steerIn["steer_id"].(string); steerID != "" {
					msg, _ := steerIn["message"].(map[string]any)
					rawContent, _ := json.Marshal(msg["content"])
					writeLine(map[string]any{
						"type": "stream_event",
						"event": map[string]any{
							"type":  "content_block_delta",
							"index": 0,
							"delta": map[string]any{"type": "text_delta", "text": "steer_content:" + string(rawContent)},
						},
					})
					writeLine(map[string]any{
						"type":     "system",
						"subtype":  "steer_ack",
						"steer_id": steerID,
						"text":     extractHelperUserText(steerIn),
					})
					break
				}
			}
			writeLine(map[string]any{
				"type":       "result",
				"subtype":    "success",
				"session_id": sid,
				"is_error":   false,
			})

		case "interruptible_turn":
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 0,
					"delta": map[string]any{"type": "text_delta", "text": "starting long job"},
				},
			})
			for scanner.Scan() {
				var ctrlIn map[string]any
				if json.Unmarshal(scanner.Bytes(), &ctrlIn) != nil {
					continue
				}
				if ctrlIn["type"] == "control_request" {
					reqMap, _ := ctrlIn["request"].(map[string]any)
					if reqMap["subtype"] == "interrupt" {
						writeLine(map[string]any{
							"type":       "result",
							"subtype":    "interrupted",
							"session_id": sid,
							"is_error":   false,
						})
						break
					}
				}
			}

		case "lifecycle_steer":
			// Like CLI 2.1.335: no steer_ack; a stdin user message's uuid comes
			// back as command_lifecycle. The first steer is dequeued ("started"),
			// the second only "queued" before the process dies.
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 0,
					"delta": map[string]any{"type": "text_delta", "text": "working..."},
				},
			})
			steers := 0
			for scanner.Scan() {
				var steerIn map[string]any
				if json.Unmarshal(scanner.Bytes(), &steerIn) != nil || steerIn["type"] != "user" {
					continue
				}
				cmdID, _ := steerIn["uuid"].(string)
				writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": "queued"})
				steers++
				if steers == 2 {
					fmt.Fprintln(os.Stderr, "simulated crash with a queued steer")
					os.Exit(1)
				}
				writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": "started"})
			}

		case "steer_no_lifecycle", "steer_queued_at_result":
			// An older CLI emits no command_lifecycle frames, so a steer is
			// never acked; a newer one reports it "queued" before the result.
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 0,
					"delta": map[string]any{"type": "text_delta", "text": "working..."},
				},
			})
			for scanner.Scan() {
				var steerIn map[string]any
				if json.Unmarshal(scanner.Bytes(), &steerIn) != nil || steerIn["type"] != "user" {
					continue
				}
				if prompt == "steer_queued_at_result" {
					cmdID, _ := steerIn["uuid"].(string)
					writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": "queued"})
				}
				writeLine(map[string]any{"type": "result", "subtype": "success", "session_id": sid})
				break
			}

		case "lifecycle_stop":
			// Like CLI 2.1.335 on Stop: the first steer is folded into the turn
			// ("started"), the second stays "queued". An interrupt with
			// cancel_queued cancels the queued one before the result; the
			// folded one is cancelled with the aborted turn after it.
			writeLine(map[string]any{
				"type": "stream_event",
				"event": map[string]any{
					"type":  "content_block_delta",
					"index": 0,
					"delta": map[string]any{"type": "text_delta", "text": "working..."},
				},
			})
			var cmdIDs []string
			for scanner.Scan() {
				var in map[string]any
				if json.Unmarshal(scanner.Bytes(), &in) != nil {
					continue
				}
				if in["type"] == "user" {
					cmdID, _ := in["uuid"].(string)
					cmdIDs = append(cmdIDs, cmdID)
					writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": "queued"})
					if len(cmdIDs) == 1 {
						writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdID, "state": "started"})
					}
					continue
				}
				reqMap, _ := in["request"].(map[string]any)
				if in["type"] != "control_request" || reqMap["subtype"] != "interrupt" {
					continue
				}
				cancelled := []string{}
				if reqMap["cancel_queued"] == true && len(cmdIDs) == 2 {
					cancelled = append(cancelled, cmdIDs[1])
					writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdIDs[1], "state": "cancelled"})
				}
				writeLine(map[string]any{
					"type": "control_response",
					"response": map[string]any{
						"subtype":    "success",
						"request_id": in["request_id"],
						"response":   map[string]any{"still_queued": []string{}, "cancelled": cancelled},
					},
				})
				writeLine(map[string]any{"type": "result", "subtype": "interrupted", "session_id": sid})
				if len(cmdIDs) > 0 {
					writeLine(map[string]any{"type": "command_lifecycle", "command_uuid": cmdIDs[0], "state": "cancelled"})
				}
				break
			}

		case "crash_on_steer":
			// Emit open tool call, wait for steer, then crash BEFORE acking steer.
			writeLine(map[string]any{
				"type": "assistant",
				"message": map[string]any{
					"id": "msg_crash",
					"content": []map[string]any{
						{
							"type":  "tool_use",
							"id":    "toolu_open",
							"name":  "Bash",
							"input": map[string]any{"command": "sleep 999"},
						},
					},
				},
			})
			for scanner.Scan() {
				var steerIn map[string]any
				if json.Unmarshal(scanner.Bytes(), &steerIn) != nil {
					continue
				}
				if steerID, _ := steerIn["steer_id"].(string); steerID != "" {
					fmt.Fprintln(os.Stderr, "simulated crash before steer ack")
					os.Exit(1)
				}
			}

		case "silent_wait":
			// Stay completely silent while waiting for interrupt to test heartbeats
			// and confirm no silence-based stall timeout kills the process.
			for scanner.Scan() {
				var ctrlIn map[string]any
				if json.Unmarshal(scanner.Bytes(), &ctrlIn) != nil {
					continue
				}
				// Nova also asks for other things in a turn, such as context usage.
				if req, _ := ctrlIn["request"].(map[string]any); ctrlIn["type"] == "control_request" && req["subtype"] == "interrupt" {
					writeLine(map[string]any{
						"type":       "result",
						"subtype":    "interrupted",
						"session_id": sid,
					})
					break
				}
			}

		default:
			if strings.HasPrefix(prompt, "inspect_attachments") {
				msg, _ := in["message"].(map[string]any)
				rawContent, _ := json.Marshal(msg["content"])
				writeLine(map[string]any{
					"type": "assistant",
					"message": map[string]any{
						"id": "msg_att",
						"content": []map[string]any{
							{"type": "text", "text": string(rawContent)},
						},
					},
				})
				writeLine(map[string]any{
					"type":       "result",
					"subtype":    "success",
					"session_id": sid,
				})
				continue
			}
			writeLine(map[string]any{
				"type": "assistant",
				"message": map[string]any{
					"id": "msg_echo",
					"content": []map[string]any{
						{"type": "text", "text": "echo:" + prompt},
					},
				},
			})
			writeLine(map[string]any{
				"type":       "result",
				"subtype":    "success",
				"session_id": sid,
			})
		}
	}
}

func extractHelperUserText(in map[string]any) string {
	msg, _ := in["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	for _, item := range content {
		m, _ := item.(map[string]any)
		if t, _ := m["text"].(string); t != "" {
			return t
		}
	}
	return ""
}

func runHelperCodex(args []string) {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("codex-cli 0.42.0")
		return
	}
	if len(args) >= 2 && args[0] == "login" && args[1] == "status" {
		// Real codex-cli prints login status to stderr with exit code 0.
		fmt.Fprintln(os.Stderr, "Logged in using ChatGPT (dev@nova.local)")
		return
	}
	if len(args) == 0 || args[0] != "app-server" {
		fmt.Fprintf(os.Stderr, "unexpected codex args: %v\n", args)
		os.Exit(2)
	}

	writeFrame := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	threadID := "thr_codex_99"
	var terminals []map[string]string
	var failList, reuseID bool
	turnSeq := 0
	var usageIn, usageCached, usageOut int64 // thread-cumulative, like Codex's tokenUsage.total

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}

		switch req.Method {
		case "initialize":
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"userAgent": "codex-app-server/0.42.0",
				},
			})
		case "initialized":
			// Notification; no response.
		case "account/rateLimits/read":
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"rateLimits": map[string]any{
						"limitId":   "codex",
						"planType":  "plus",
						// Future relative to the real clock: the RateLimitStore expires windows past their reset.
						"primary":   map[string]any{"usedPercent": 64, "windowDurationMins": 300, "resetsAt": time.Now().Add(3 * time.Hour).Unix()},
						"secondary": map[string]any{"usedPercent": 12, "windowDurationMins": 10080, "resetsAt": time.Now().Add(4 * 24 * time.Hour).Unix()},
					},
				},
			})
		case "thread/start":
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"thread": map[string]any{
						"id":    threadID,
						"model": "gpt-5.4",
						"cwd":   req.Params["cwd"],
					},
				},
			})
		case "thread/resume":
			if tid, _ := req.Params["threadId"].(string); tid != "" {
				threadID = tid
			}
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"thread": map[string]any{
						"id":    threadID,
						"model": "gpt-5.4",
					},
				},
			})
		case "model/list":
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"data": []map[string]any{
						{"id": "gpt-5.4", "displayName": "GPT-5.4", "contextWindow": 400000},
						{"id": "gpt-5.3-codex", "displayName": "GPT-5.3 Codex", "contextWindow": 272000},
					},
				},
			})
		case "thread/backgroundTerminals/list":
			if failList {
				failList = false
				writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32000, "message": "try later"}})
				continue
			}
			if terminals == nil {
				writeFrame(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "method not found"}})
				continue
			}
			page := map[string]any{"data": terminals}
			if len(terminals) == 2 {
				if req.Params["cursor"] == "more" {
					page["data"] = terminals[1:]
				} else {
					page["data"], page["nextCursor"] = terminals[:1], "more"
				}
			}
			writeFrame(map[string]any{"id": req.ID, "result": page})
			if reuseID && req.Params["cursor"] == "more" {
				terminals[1] = map[string]string{"processId": "42", "itemId": "another", "command": "npm run dev"}
				reuseID = false
			}
		case "thread/backgroundTerminals/terminate":
			ok := req.Params["threadId"] == threadID && req.Params["processId"] == "42" && len(terminals) == 2
			if ok {
				terminals = terminals[:1]
			}
			writeFrame(map[string]any{"id": req.ID, "result": map[string]bool{"terminated": ok}})
		case "turn/start":
			turnSeq++
			turnID := fmt.Sprintf("turn_codex_%d", turnSeq)
			prompt := extractCodexPrompt(req.Params)
			if prompt == "background" || prompt == "reuse terminal" {
				reuseID = prompt == "reuse terminal"
				failList = reuseID
				terminals = []map[string]string{{"processId": "41", "itemId": "test", "command": "make test"}, {"processId": "42", "itemId": "server", "command": "npm run dev"}}
			}
			usageScript := ""
			if rest, ok := strings.CutPrefix(prompt, "usage_script:"); ok {
				prompt, usageScript = "usage_script", rest
			}
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"turn": map[string]any{"id": turnID},
				},
			})
			writeFrame(map[string]any{
				"jsonrpc": "2.0",
				"method":  "turn/started",
				"params":  map[string]any{"turn": map[string]any{"id": turnID}},
			})

			switch prompt {
			case "run_with_approval":
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/reasoning/summaryTextDelta",
					"params":  map[string]any{"itemId": "rsn_1", "delta": "Planning command execution."},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/started",
					"params": map[string]any{
						"item": map[string]any{
							"id":      "cmd_1",
							"type":    "commandExecution",
							"command": "git status",
						},
					},
				})
				// Server-initiated approval request.
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"id":      9001,
					"method":  "item/commandExecution/requestApproval",
					"params": map[string]any{
						"itemId":  "cmd_1",
						"turnId":  turnID,
						"command": "git status",
						"reason":  "Inspect repository state",
					},
				})

				approved := false
				for scanner.Scan() {
					var resp struct {
						ID     int64          `json:"id"`
						Result map[string]any `json:"result"`
					}
					if json.Unmarshal(scanner.Bytes(), &resp) == nil && resp.ID == 9001 {
						if resp.Result["decision"] == "accept" {
							approved = true
						}
						break
					}
				}
				if !approved {
					fmt.Fprintln(os.Stderr, "expected accept decision for request 9001")
					os.Exit(3)
				}

				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/commandExecution/outputDelta",
					"params":  map[string]any{"itemId": "cmd_1", "delta": "On branch main\n"},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/completed",
					"params": map[string]any{
						"item": map[string]any{
							"id":               "cmd_1",
							"type":             "commandExecution",
							"status":           "completed",
							"command":          "git status",
							"aggregatedOutput": "On branch main\n",
							"exitCode":         0,
						},
					},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/agentMessage/delta",
					"params":  map[string]any{"itemId": "amsg_1", "delta": "Working tree is clean."},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "thread/tokenUsage/updated",
					"params": map[string]any{
						"turnId": turnID,
						"tokenUsage": map[string]any{
							"total": map[string]any{
								"inputTokens":           200,
								"outputTokens":          50,
								"reasoningOutputTokens": 20,
								"totalTokens":           250,
							},
							"last": map[string]any{
								"inputTokens":           200,
								"outputTokens":          50,
								"reasoningOutputTokens": 20,
								"totalTokens":           250,
							},
							"modelContextWindow": 400000,
						},
					},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "turn/completed",
					"params": map[string]any{
						"turn": map[string]any{"id": turnID, "status": "completed"},
					},
				})

			case "steerable_turn":
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/agentMessage/delta",
					"params":  map[string]any{"itemId": "amsg_s", "delta": "initial "},
				})
				for scanner.Scan() {
					var sub struct {
						ID     json.RawMessage `json:"id"`
						Method string          `json:"method"`
						Params map[string]any  `json:"params"`
					}
					if json.Unmarshal(scanner.Bytes(), &sub) == nil && sub.Method == "turn/steer" {
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"id":      sub.ID,
							"result":  map[string]any{"ok": true},
						})
						steerText := extractCodexPrompt(sub.Params)
						rawInput, _ := json.Marshal(sub.Params["input"])
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"method":  "item/agentMessage/delta",
							"params":  map[string]any{"itemId": "amsg_s", "delta": "steered:" + steerText},
						})
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"method":  "item/agentMessage/delta",
							"params":  map[string]any{"itemId": "amsg_s", "delta": "|steer_input:" + string(rawInput)},
						})
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"method":  "turn/completed",
							"params":  map[string]any{"turn": map[string]any{"id": turnID, "status": "completed"}},
						})
						break
					}
				}

			case "interruptible_turn":
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/agentMessage/delta",
					"params":  map[string]any{"itemId": "amsg_i", "delta": "running..."},
				})
				for scanner.Scan() {
					var sub struct {
						ID     json.RawMessage `json:"id"`
						Method string          `json:"method"`
					}
					if json.Unmarshal(scanner.Bytes(), &sub) == nil && sub.Method == "turn/interrupt" {
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"id":      sub.ID,
							"result":  map[string]any{},
						})
						writeFrame(map[string]any{
							"jsonrpc": "2.0",
							"method":  "turn/completed",
							"params":  map[string]any{"turn": map[string]any{"id": turnID, "status": "interrupted"}},
						})
						break
					}
				}

			case "usage_script":
				// Replays scripted tokenUsage payloads (see codexUsageScript)
				// during the turn and after turn/completed.
				var script struct {
					During []map[string]any `json:"during"`
					After  []map[string]any `json:"after"`
				}
				_ = json.Unmarshal([]byte(usageScript), &script)
				sendUsage := func(tu map[string]any) {
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "thread/tokenUsage/updated",
						"params":  map[string]any{"threadId": "thr_codex_99", "turnId": turnID, "tokenUsage": tu},
					})
				}
				for _, tu := range script.During {
					sendUsage(tu)
				}
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "turn/completed",
					"params":  map[string]any{"turn": map[string]any{"id": turnID, "status": "completed"}},
				})
				for _, tu := range script.After {
					sendUsage(tu)
				}

			case "two_responses":
				// One turn with two model responses (e.g. a tool call and the
				// reply). Each response re-reads the whole history as input.
				for _, resp := range [][3]int64{{1000, 800, 100}, {1300, 1100, 50}} {
					usageIn += resp[0]
					usageCached += resp[1]
					usageOut += resp[2]
					writeFrame(map[string]any{
						"jsonrpc": "2.0",
						"method":  "thread/tokenUsage/updated",
						"params": map[string]any{
							"threadId": "thr_codex_99",
							"turnId":   turnID,
							"tokenUsage": map[string]any{
								"total": map[string]any{
									"inputTokens":           usageIn,
									"cachedInputTokens":     usageCached,
									"outputTokens":          usageOut,
									"reasoningOutputTokens": 0,
									"totalTokens":           usageIn + usageOut,
								},
								"last": map[string]any{
									"inputTokens":           resp[0],
									"cachedInputTokens":     resp[1],
									"outputTokens":          resp[2],
									"reasoningOutputTokens": 0,
									"totalTokens":           resp[0] + resp[2],
								},
								"modelContextWindow": 10000,
							},
						},
					})
				}
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "turn/completed",
					"params":  map[string]any{"turn": map[string]any{"id": turnID, "status": "completed"}},
				})

			default:
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "item/agentMessage/delta",
					"params":  map[string]any{"itemId": "amsg_d", "delta": "codex:" + prompt},
				})
				writeFrame(map[string]any{
					"jsonrpc": "2.0",
					"method":  "turn/completed",
					"params":  map[string]any{"turn": map[string]any{"id": turnID, "status": "completed"}},
				})
			}
		}
	}
}

func runHelperCodexUnauth(args []string) {
	if len(args) > 0 && args[0] == "--version" {
		fmt.Println("codex-cli 0.42.0")
		return
	}
	if len(args) >= 2 && args[0] == "login" && args[1] == "status" {
		fmt.Println("Not logged in")
		os.Exit(1)
	}
	os.Exit(2)
}

func extractCodexPrompt(params map[string]any) string {
	inputs, _ := params["input"].([]any)
	for _, item := range inputs {
		m, _ := item.(map[string]any)
		if t, _ := m["text"].(string); t != "" {
			return t
		}
	}
	return ""
}

func runHelperPGIDSleeper() {
	// Ignore SIGTERM so KillProcessGroup must escalate to SIGKILL after grace!
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM)

	child := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
	child.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE=pgid-child")
	if err := child.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "spawn child: %v\n", err)
		os.Exit(2)
	}
	fmt.Printf("PID=%d CHILD=%d\n", os.Getpid(), child.Process.Pid)
	select {}
}

// --- Unit & Integration Tests ---

func TestTurnControlStopVsCancelAndProcessGroupKill(t *testing.T) {
	ctrl := NewTurnControl(context.Background())
	ctrl.SetKillGrace(120 * time.Millisecond)

	// Verify StopTurn does NOT cancel runtime context.
	stopHookCalled := false
	ctrl.SetStopHook(func(ctx context.Context) error {
		stopHookCalled = true
		return nil
	})
	ctrl.BeginTurn("turn_1")
	if err := ctrl.StopTurn(context.Background()); err != nil {
		t.Fatalf("StopTurn failed: %v", err)
	}
	if !stopHookCalled {
		t.Fatalf("expected StopTurn hook to be called")
	}
	select {
	case <-ctrl.StopCh():
	default:
		t.Fatalf("expected StopCh to be closed after StopTurn")
	}
	if ctrl.Context().Err() != nil {
		t.Fatalf("StopTurn must NOT cancel runtime teardown Context()")
	}

	// Verify process-group kill terminates BOTH parent (ignoring SIGTERM) and grandchild.
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperProcess")
	ConfigureProcessGroup(cmd)
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "HELPER_MODE=pgid-sleeper")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start pgid-sleeper: %v", err)
	}
	ctrl.TrackProcess(cmd.Process.Pid)

	reader := bufio.NewReader(stdout)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read sleeper pids: %v", err)
	}
	var childPID int
	for _, field := range strings.Fields(line) {
		if strings.HasPrefix(field, "CHILD=") {
			childPID, _ = strconv.Atoi(strings.TrimPrefix(field, "CHILD="))
		}
	}
	if childPID <= 0 {
		t.Fatalf("expected valid child PID in %q", line)
	}
	if !isProcessAlive(childPID) {
		t.Fatalf("expected child process %d to be alive before Cancel", childPID)
	}

	ctrl.Cancel()
	_ = cmd.Wait()
	ctrl.MarkProcessExited()

	if ctrl.Context().Err() == nil {
		t.Fatalf("expected Context() to be canceled after Cancel()")
	}

	// Wait briefly for OS to reap SIGKILL'd grandchild.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && isProcessAlive(childPID) {
		time.Sleep(20 * time.Millisecond)
	}
	if isProcessAlive(childPID) {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("grandchild process %d survived KillProcessGroup!", childPID)
	}
}

func TestTurnControlSteerLedger(t *testing.T) {
	ctrl := NewTurnControl(context.Background())

	s1 := ctrl.RecordSteer("st_1", "first steer", nil)
	ctrl.RecordSteer("st_1", "duplicate ignored", nil)
	s2 := ctrl.RecordSteer("st_2", "second steer", nil)

	pending := ctrl.PendingSteers()
	if len(pending) != 2 || pending[0].ID != s1.ID || pending[1].ID != s2.ID {
		t.Fatalf("unexpected pending steers: %+v", pending)
	}

	acked, ok := ctrl.AckSteer("st_1")
	if !ok || acked.Text != "first steer" {
		t.Fatalf("expected AckSteer(st_1) to succeed, got %+v %v", acked, ok)
	}

	drained := ctrl.DrainSteers()
	if len(drained) != 1 || drained[0].ID != "st_2" || drained[0].Text != "second steer" {
		t.Fatalf("expected DrainSteers to return [st_2], got %+v", drained)
	}
	if rem := ctrl.PendingSteers(); len(rem) != 0 {
		t.Fatalf("expected empty ledger after drain, got %+v", rem)
	}
}

func TestClaudeAdapterPassiveProbe(t *testing.T) {
	adapter := helperClaudeAdapter(t)
	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe returned error: %v", err)
	}
	if !info.Available || !info.Authenticated {
		t.Fatalf("expected available & authenticated Claude probe, got %+v", info)
	}
	if info.Version != "2.1.12 (Claude Code)" {
		t.Fatalf("unexpected version: %q", info.Version)
	}
	if info.AccountLabel != "dev@nova.local" || info.PlanLabel != "max" {
		t.Fatalf("unexpected account/plan: %q / %q", info.AccountLabel, info.PlanLabel)
	}
	if info.DefaultModel != "claude-opus-5-5" {
		t.Fatalf("expected live DefaultModel claude-opus-5-5, got %q", info.DefaultModel)
	}
	if len(info.Models) != 3 || info.Models[0].ID != "claude-opus-5-5" || info.Models[0].Name != "Opus 5.5" {
		t.Fatalf("unexpected live Claude models: %+v", info.Models)
	}
	if info.Models[0].InputCostPer1M != 4.0 || info.Models[0].OutputCostPer1M != 20.0 {
		t.Fatalf("expected parsed pricing 4/20, got %v/%v", info.Models[0].InputCostPer1M, info.Models[0].OutputCostPer1M)
	}

	// Missing binary probe should return Available=false cleanly with ZERO fake models.
	missing := NewClaudeAdapter(ClaudeConfig{
		BinaryPath: "/nonexistent/nova-claude-missing",
		Env:        map[string]string{"CLAUDE_CONFIG_DIR": t.TempDir()},
	})
	minfo, err := missing.Probe(context.Background())
	if err != nil {
		t.Fatalf("missing binary Probe returned err: %v", err)
	}
	if minfo.Available || len(minfo.Models) != 0 || minfo.DefaultModel != "" {
		t.Fatalf("expected Available=false and empty models for missing binary, got %+v", minfo)
	}
	mModels, err := missing.Models(context.Background())
	if err != nil || len(mModels) != 0 {
		t.Fatalf("expected empty Models() for missing binary, got %+v err=%v", mModels, err)
	}
}

func TestClaudeLiveModelDiscoverySettingsAliasAndCustomModel(t *testing.T) {
	cfgDir := t.TempDir()
	settings := `{"model":"fable","env":{"ANTHROPIC_DEFAULT_OPUS_MODEL":"gateway/custom-opus"}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := NewClaudeAdapter(ClaudeConfig{
		BinaryPath:   os.Args[0],
		ExtraArgs:    []string{"-test.run=TestHelperProcess", "--"},
		ProbeTimeout: 3 * time.Second,
		Env: map[string]string{
			"GO_WANT_HELPER_PROCESS": "1",
			"HELPER_MODE":            "claude",
			"CLAUDE_CONFIG_DIR":      cfgDir,
		},
	})
	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	// Alias "fable" in settings.json should resolve to "claude-fable-5-2" and move to index 0.
	if info.DefaultModel != "claude-fable-5-2" {
		t.Fatalf("expected resolved settings default claude-fable-5-2, got %q", info.DefaultModel)
	}
	if len(info.Models) != 4 || info.Models[0].ID != "claude-fable-5-2" {
		t.Fatalf("expected 4 models with claude-fable-5-2 first, got %+v", info.Models)
	}
	foundCustom := false
	for _, m := range info.Models {
		if m.ID == "gateway/custom-opus" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom gateway model from settings.json, got %+v", info.Models)
	}
}

func TestCodexLiveModelDiscoveryCacheAndConfig(t *testing.T) {
	codexHome := t.TempDir()
	cacheJSON := `{
		"fetched_at": "2026-11-29T10:00:00Z",
		"models": [
			{"slug": "gpt-5.4", "display_name": "GPT-5.4", "visibility": "list", "context_window": 500000, "supported_reasoning_levels": [{"effort":"high"}]},
			{"slug": "gpt-hidden", "display_name": "Hidden", "visibility": "hide", "context_window": 128000}
		]
	}`
	if err := os.WriteFile(filepath.Join(codexHome, "models_cache.json"), []byte(cacheJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte("model = \"gpt-5.3-codex\"\n[features]\nmodel = \"ignored\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	adapter := NewCodexAdapter(CodexConfig{
		BinaryPath:   os.Args[0],
		ExtraArgs:    []string{"-test.run=TestHelperProcess", "--"},
		ProbeTimeout: 3 * time.Second,
		Env: map[string]string{
			"GO_WANT_HELPER_PROCESS": "1",
			"HELPER_MODE":            "codex",
			"CODEX_HOME":             codexHome,
		},
	})
	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.Available || !info.Authenticated {
		t.Fatalf("expected available+authenticated Codex, got %+v", info)
	}
	if info.DefaultModel != "gpt-5.3-codex" {
		t.Fatalf("expected config.toml default gpt-5.3-codex, got %q", info.DefaultModel)
	}
	if len(info.Models) != 2 || info.Models[0].ID != "gpt-5.3-codex" {
		t.Fatalf("expected 2 live models with default first, got %+v", info.Models)
	}

	// Unauthenticated Codex must return empty models (no hardcoded stale models).
	unauth := helperCodexAdapter(t, "codex-unauth")
	uinfo, err := unauth.Probe(context.Background())
	if err != nil {
		t.Fatalf("unauth Probe: %v", err)
	}
	if uinfo.Authenticated || len(uinfo.Models) != 0 || uinfo.DefaultModel != "" {
		t.Fatalf("expected unauthenticated Codex to have empty models, got %+v", uinfo)
	}

	// Missing Codex binary must return empty models (no hardcoded stale models).
	missing := NewCodexAdapter(CodexConfig{
		BinaryPath: "/nonexistent/nova-codex-missing",
		Env:        map[string]string{"CODEX_HOME": t.TempDir()},
	})
	minfo, err := missing.Probe(context.Background())
	if err != nil {
		t.Fatalf("missing Probe: %v", err)
	}
	if minfo.Available || len(minfo.Models) != 0 || minfo.DefaultModel != "" {
		t.Fatalf("expected missing Codex to have empty models, got %+v", minfo)
	}
}

func TestClaudeAdapterStreamControlSteerStopAndHeartbeat(t *testing.T) {
	adapter := helperClaudeAdapter(t)
	ctrl := NewTurnControl(context.Background())
	ctrl.SetKillGrace(100 * time.Millisecond)

	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID:          "thr_1",
		RunID:             "run_1",
		Model:             "claude-sonnet-4-6",
		PermissionMode:    protocol.PermissionSupervised,
		HeartbeatInterval: 40 * time.Millisecond,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()

	// Wait for SessionStarted.
	ev := waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)
	if ev.SessionStarted.ProviderSessionID != "claude_sess_42" {
		t.Fatalf("unexpected session id: %q", ev.SessionStarted.ProviderSessionID)
	}
	if sess.ProviderSessionID() != "claude_sess_42" {
		t.Fatalf("ProviderSessionID mismatch: %q", sess.ProviderSessionID())
	}

	// Turn 1: Streaming deltas + control_request permission roundtrip + tool_result + usage.
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "ask_approval"}); err != nil {
		t.Fatalf("SendTurn 1: %v", err)
	}

	var gotReasoning, gotText, gotCmdOut string
	var gotApprovalReq, gotToolDone, gotUsage, gotTurnDone bool
	deadline := time.After(5 * time.Second)
	for !gotTurnDone {
		select {
		case e, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events channel closed prematurely")
			}
			switch e.Kind {
			case EventReasoningDelta:
				gotReasoning += e.ReasoningDelta.Delta
			case EventTextDelta:
				gotText += e.TextDelta.Delta
			case EventCommandOutputChunk:
				gotCmdOut += e.CommandOutputChunk.Chunk
			case EventRuntimeRequest:
				gotApprovalReq = true
				if e.RuntimeRequest.Request.ID != "perm_1" || e.RuntimeRequest.Request.Kind != protocol.RequestKindPermission {
					t.Fatalf("unexpected runtime request: %+v", e.RuntimeRequest.Request)
				}
				if err := sess.RespondRequest(context.Background(), "perm_1", map[string]any{"decision": "allow"}); err != nil {
					t.Fatalf("RespondRequest: %v", err)
				}
			case EventToolCallUpdate:
				if e.ToolCallUpdate.Phase == protocol.TurnPhaseDone && e.ToolCallUpdate.ToolCallID == "toolu_1" {
					gotToolDone = true
				}
			case EventUsageUpdate:
				if e.UsageUpdate.Usage.TotalTokens > 0 {
					gotUsage = true
				}
			case EventTurnCompleted:
				if e.TurnCompleted.Outcome != "settled" {
					t.Fatalf("expected settled outcome, got %+v", e.TurnCompleted)
				}
				gotTurnDone = true
			}
		case <-deadline:
			t.Fatalf("timeout waiting for turn 1 completion")
		}
	}

	if gotReasoning != "Checking tests..." {
		t.Fatalf("unexpected reasoning: %q", gotReasoning)
	}
	if gotText != "Running go test." {
		t.Fatalf("expected deduplicated text %q, got %q", "Running go test.", gotText)
	}
	if !gotApprovalReq || !gotToolDone || !gotUsage || !strings.Contains(gotCmdOut, "PASS") {
		t.Fatalf("missing expected events: approval=%v toolDone=%v usage=%v cmdOut=%q", gotApprovalReq, gotToolDone, gotUsage, gotCmdOut)
	}

	// Turn 2: In-flight steering + ledger acknowledgment.
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "steerable_turn"}); err != nil {
		t.Fatalf("SendTurn 2: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	if err := sess.Steer(context.Background(), "steer_claude_1", "focus on provider tests", nil); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	steeredEv := waitEvent(t, sess.Events(), EventSteered, 3*time.Second)
	if steeredEv.Steered.SteerID != "steer_claude_1" {
		t.Fatalf("unexpected Steered event: %+v", steeredEv.Steered)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	if rem := ctrl.PendingSteers(); len(rem) != 0 {
		t.Fatalf("expected steer ledger cleared after ack, got %+v", rem)
	}

	// Turn 3: Silent wait emits periodic Heartbeats (no stall kill) and StopTurn
	// interrupts the turn in-place while keeping the subprocess alive for Turn 4!
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "silent_wait"}); err != nil {
		t.Fatalf("SendTurn 3: %v", err)
	}
	hb := waitEvent(t, sess.Events(), EventHeartbeat, 2*time.Second)
	if !hb.Heartbeat.Alive || hb.Heartbeat.PID <= 0 {
		t.Fatalf("unexpected heartbeat: %+v", hb.Heartbeat)
	}
	if err := ctrl.StopTurn(context.Background()); err != nil {
		t.Fatalf("StopTurn: %v", err)
	}
	intEv := waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	if intEv.TurnCompleted.Outcome != "interrupted" {
		t.Fatalf("expected interrupted turn, got %+v", intEv.TurnCompleted)
	}
	if ctrl.Context().Err() != nil {
		t.Fatalf("StopTurn must preserve runtime context")
	}
	// The CLI would begin a turn with a steer that comes after the stop.
	if err := sess.Steer(context.Background(), "steer_late", "too late", nil); !errors.Is(err, ErrTurnStopped) {
		t.Fatalf("Steer after StopTurn = %v, want ErrTurnStopped", err)
	}

	// Turn 4: Subprocess is STILL alive after StopTurn!
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "after_stop"}); err != nil {
		t.Fatalf("SendTurn 4 after StopTurn failed: %v", err)
	}
	echoEv := waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	if echoEv.TextDelta.Delta != "echo:after_stop" {
		t.Fatalf("unexpected turn 4 echo: %q", echoEv.TextDelta.Delta)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
}

func TestClaudeAdapterSteerDrainOnCrash(t *testing.T) {
	adapter := helperClaudeAdapter(t)
	ctrl := NewTurnControl(context.Background())

	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_crash",
		RunID:    "run_crash",
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()

	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	if err := sess.SendTurn(context.Background(), TurnInput{Text: "crash_on_steer"}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	// Wait for open tool call to be registered.
	_ = waitEvent(t, sess.Events(), EventToolCallUpdate, 3*time.Second)

	// Send steer; helper crashes immediately without emitting Steered.
	if err := sess.Steer(context.Background(), "steer_lost", "do not lose me", nil); err != nil {
		t.Fatalf("Steer: %v", err)
	}

	var sawFailedTool, sawErrorTurn bool
	for ev := range sess.Events() {
		if ev.Kind == EventToolCallUpdate && ev.ToolCallUpdate.ToolCallID == "toolu_open" && ev.ToolCallUpdate.Phase == protocol.TurnPhaseFailed {
			sawFailedTool = true
		}
		if ev.Kind == EventTurnCompleted && ev.TurnCompleted.Outcome == "error" {
			sawErrorTurn = true
		}
	}
	if !sawFailedTool || !sawErrorTurn {
		t.Fatalf("expected terminal settlement on crash: failedTool=%v errorTurn=%v", sawFailedTool, sawErrorTurn)
	}

	// Verify at-least-once steer ledger retained the unacknowledged steer!
	drained := ctrl.DrainSteers()
	if len(drained) != 1 || drained[0].ID != "steer_lost" || drained[0].Text != "do not lose me" {
		t.Fatalf("expected unacked steer drained for re-dispatch, got %+v", drained)
	}
}

// The CLI never sends steer_ack; a steer is acked when command_lifecycle
// reports it "started", and one that was only "queued" stays in the ledger.
func TestClaudeAdapterSteerAckedOnCommandLifecycle(t *testing.T) {
	adapter := helperClaudeAdapter(t)
	ctrl := NewTurnControl(context.Background())

	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_lifecycle",
		RunID:    "run_lifecycle",
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	if err := sess.SendTurn(context.Background(), TurnInput{Text: "lifecycle_steer"}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)

	// A non-UUID steer ID still round-trips through the CLI command uuid.
	if err := sess.Steer(context.Background(), "steer_started", "first", nil); err != nil {
		t.Fatalf("Steer 1: %v", err)
	}
	steered := waitEvent(t, sess.Events(), EventSteered, 3*time.Second)
	if steered.Steered.SteerID != "steer_started" || steered.Steered.Text != "first" {
		t.Fatalf("unexpected Steered event: %+v", steered.Steered)
	}

	if err := sess.Steer(context.Background(), "steer_queued", "second", nil); err != nil {
		t.Fatalf("Steer 2: %v", err)
	}
	for ev := range sess.Events() {
		if ev.Kind == EventSteered {
			t.Fatalf("queued-only steer must not be acked: %+v", ev.Steered)
		}
	}
	pending := ctrl.PendingSteers()
	if len(pending) != 1 || pending[0].ID != "steer_queued" {
		t.Fatalf("expected only the queued steer left in the ledger, got %+v", pending)
	}
}

// A result reports a steer as queued only when the CLI said "queued" for it,
// and only once. A CLI that emits no command_lifecycle frames never acks a
// steer, and one may never end a queued command; later turn ends must not
// report it queued: each would hold the run for a follow-up turn that never
// comes.
func TestClaudeAdapterQueuedSteersNeedLifecycleFrames(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		queued bool
	}{
		{"steer_no_lifecycle", false},
		{"steer_queued_at_result", true},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			adapter := helperClaudeAdapter(t)
			ctrl := NewTurnControl(context.Background())
			sess, err := adapter.StartSession(context.Background(), SessionRequest{ThreadID: "thr_q", RunID: "run_q"}, ctrl)
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}
			defer sess.Close()
			_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

			if err := sess.SendTurn(context.Background(), TurnInput{Text: tc.prompt}); err != nil {
				t.Fatalf("SendTurn: %v", err)
			}
			_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
			if err := sess.Steer(context.Background(), "steer_1", "change of plan", nil); err != nil {
				t.Fatalf("Steer: %v", err)
			}
			done := waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
			if got := done.TurnCompleted.QueuedSteerIDs; tc.queued != (len(got) == 1 && got[0] == "steer_1") || (!tc.queued && len(got) != 0) {
				t.Fatalf("QueuedSteerIDs = %v, want queued=%v", got, tc.queued)
			}
			// Later turn ends don't report the steer again: never acked (no
			// frames), or reported once and never started or dropped.
			if err := sess.SendTurn(context.Background(), TurnInput{Text: "next"}); err != nil {
				t.Fatalf("SendTurn next: %v", err)
			}
			done = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
			if got := done.TurnCompleted.QueuedSteerIDs; len(got) != 0 {
				t.Fatalf("later turn QueuedSteerIDs = %v, want none", got)
			}
		})
	}
}

// Stop sends cancel_queued; a steer cancelled before "started" leaves the
// ledger as EventSteerDropped (with its attachments) ahead of the stopped
// turn's completion, while a steer already folded into the turn is not dropped.
func TestClaudeAdapterStopDropsQueuedSteer(t *testing.T) {
	adapter := helperClaudeAdapter(t)
	ctrl := NewTurnControl(context.Background())
	sess, err := adapter.StartSession(context.Background(), SessionRequest{ThreadID: "thr_stop", RunID: "run_stop"}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	if err := sess.SendTurn(context.Background(), TurnInput{Text: "lifecycle_stop"}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	if err := sess.Steer(context.Background(), "steer_folded", "first", nil); err != nil {
		t.Fatalf("Steer 1: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventSteered, 3*time.Second)
	att := TurnAttachment{ID: "att_1", Filename: "a.txt", MimeType: "text/plain"}
	if err := sess.Steer(context.Background(), "steer_queued", "second", []TurnAttachment{att}); err != nil {
		t.Fatalf("Steer 2: %v", err)
	}
	if err := sess.StopTurn(context.Background()); err != nil {
		t.Fatalf("StopTurn: %v", err)
	}

	var dropped []SteerDroppedEvent
	deadline := time.After(3 * time.Second)
	for done := false; !done; {
		select {
		case ev := <-sess.Events():
			switch ev.Kind {
			case EventSteerDropped:
				dropped = append(dropped, *ev.SteerDropped)
			case EventTurnCompleted:
				if len(dropped) != 1 {
					t.Fatalf("expected the queued steer dropped before the turn ended, got %+v", dropped)
				}
				done = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for the stopped turn; dropped=%+v", dropped)
		}
	}
	got := dropped[0]
	if got.State != "cancelled" || got.Steer.ID != "steer_queued" || got.Steer.Text != "second" ||
		len(got.Steer.Attachments) != 1 || got.Steer.Attachments[0].ID != "att_1" {
		t.Fatalf("unexpected dropped steer: %+v", got)
	}
	if pending := ctrl.PendingSteers(); len(pending) != 0 {
		t.Fatalf("dropped steer must leave the ledger, got %+v", pending)
	}
	// The folded steer's post-result "cancelled" must not be reported as dropped.
	_ = sess.Close()
	for ev := range sess.Events() {
		if ev.Kind == EventSteerDropped {
			t.Fatalf("folded steer reported dropped: %+v", ev.SteerDropped)
		}
	}
}

func TestCodexAdapterPassiveProbe(t *testing.T) {
	adapter := helperCodexAdapter(t, "codex")
	info, err := adapter.Probe(context.Background())
	if err != nil {
		t.Fatalf("Probe error: %v", err)
	}
	if !info.Available || !info.Authenticated {
		t.Fatalf("expected available & authenticated Codex probe, got %+v", info)
	}
	if info.Version != "codex-cli 0.42.0" || info.AccountLabel != "dev@nova.local" || info.PlanLabel != "ChatGPT" {
		t.Fatalf("unexpected Codex probe details: %+v", info)
	}

	unauth := helperCodexAdapter(t, "codex-unauth")
	uinfo, err := unauth.Probe(context.Background())
	if err != nil {
		t.Fatalf("unauth Probe error: %v", err)
	}
	if !uinfo.Available || uinfo.Authenticated {
		t.Fatalf("expected available=true authenticated=false, got %+v", uinfo)
	}
}

func TestCodexAdapterJSONRPCApprovalsSteerStopAndResume(t *testing.T) {
	adapter := helperCodexAdapter(t, "codex")
	ctrl := NewTurnControl(context.Background())
	ctrl.SetKillGrace(100 * time.Millisecond)

	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID:       "thr_codex_1",
		RunID:          "run_codex_1",
		Model:          "Default", // verify sentinel does not break wire
		PermissionMode: protocol.PermissionSupervised,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()

	startEv := waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)
	if startEv.SessionStarted.ProviderSessionID != "thr_codex_99" || startEv.SessionStarted.Resumed {
		t.Fatalf("unexpected SessionStarted: %+v", startEv.SessionStarted)
	}

	// Verify model/list RPC on live session.
	cs := sess.(*codexSession)
	models, err := cs.ListModels(context.Background())
	if err != nil || len(models) != 2 || models[0].ID != "gpt-5.4" {
		t.Fatalf("unexpected model/list result: %+v err=%v", models, err)
	}

	// Turn 1: Streaming deltas + server-initiated approval request + command output + usage.
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "run_with_approval"}); err != nil {
		t.Fatalf("SendTurn 1: %v", err)
	}

	var gotReason, gotText, gotOut string
	var gotApproval, gotToolDone, gotUsage, gotDone bool
	deadline := time.After(5 * time.Second)
	for !gotDone {
		select {
		case e, ok := <-sess.Events():
			if !ok {
				t.Fatalf("codex events closed early")
			}
			switch e.Kind {
			case EventReasoningDelta:
				gotReason += e.ReasoningDelta.Delta
			case EventTextDelta:
				gotText += e.TextDelta.Delta
			case EventCommandOutputChunk:
				gotOut += e.CommandOutputChunk.Chunk
			case EventRuntimeRequest:
				gotApproval = true
				if e.RuntimeRequest.Request.Kind != protocol.RequestKindPermission || e.RuntimeRequest.Request.Command != "git status" {
					t.Fatalf("unexpected codex approval request: %+v", e.RuntimeRequest.Request)
				}
				if err := sess.RespondRequest(context.Background(), e.RuntimeRequest.Request.ID, map[string]any{"decision": "allow"}); err != nil {
					t.Fatalf("RespondRequest: %v", err)
				}
			case EventToolCallUpdate:
				if e.ToolCallUpdate.ItemID == "cmd_1" && e.ToolCallUpdate.Phase == protocol.TurnPhaseDone {
					gotToolDone = true
				}
			case EventUsageUpdate:
				if e.UsageUpdate.Usage.TotalTokens == 250 && e.UsageUpdate.ContextUsage != nil {
					gotUsage = true
				}
			case EventTurnCompleted:
				if e.TurnCompleted.Outcome != "settled" {
					t.Fatalf("expected settled outcome, got %+v", e.TurnCompleted)
				}
				gotDone = true
			}
		case <-deadline:
			t.Fatalf("timeout waiting for codex turn 1")
		}
	}
	if !gotApproval || !gotToolDone || !gotUsage || gotReason == "" || gotText != "Working tree is clean." || !strings.Contains(gotOut, "On branch main") {
		t.Fatalf("missing codex turn 1 outputs: approval=%v tool=%v usage=%v reason=%q text=%q out=%q", gotApproval, gotToolDone, gotUsage, gotReason, gotText, gotOut)
	}

	// Turn 2: turn/steer RPC.
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "steerable_turn"}); err != nil {
		t.Fatalf("SendTurn 2: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	if err := sess.Steer(context.Background(), "st_codex_1", "add tests", nil); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	var gotSteered, gotTurn2Done bool
	steerDeadline := time.After(3 * time.Second)
	for !gotSteered || !gotTurn2Done {
		select {
		case e, ok := <-sess.Events():
			if !ok {
				t.Fatalf("codex events closed during steer turn")
			}
			switch e.Kind {
			case EventSteered:
				if e.Steered.SteerID != "st_codex_1" {
					t.Fatalf("unexpected Steered: %+v", e.Steered)
				}
				gotSteered = true
			case EventTurnCompleted:
				gotTurn2Done = true
			}
		case <-steerDeadline:
			t.Fatalf("timed out waiting for steer=%v turnCompleted=%v", gotSteered, gotTurn2Done)
		}
	}
	if len(ctrl.PendingSteers()) != 0 {
		t.Fatalf("expected empty steer ledger after codex steer ack")
	}

	// Turn 3: turn/interrupt RPC (StopTurn) keeps app-server alive for Turn 4.
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "interruptible_turn"}); err != nil {
		t.Fatalf("SendTurn 3: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	if err := ctrl.StopTurn(context.Background()); err != nil {
		t.Fatalf("StopTurn: %v", err)
	}
	intEv := waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	if intEv.TurnCompleted.Outcome != "interrupted" {
		t.Fatalf("expected interrupted turn, got %+v", intEv.TurnCompleted)
	}

	// Turn 4: still alive!
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "still_here"}); err != nil {
		t.Fatalf("SendTurn 4: %v", err)
	}
	ev4 := waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	if ev4.TextDelta.Delta != "codex:still_here" {
		t.Fatalf("unexpected turn 4 delta: %q", ev4.TextDelta.Delta)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

	// Verify thread/resume path.
	resumedSess, err := adapter.StartSession(context.Background(), SessionRequest{
		ProviderSessionID: "thr_prev_777",
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("StartSession resume: %v", err)
	}
	defer resumedSess.Close()
	rEv := waitEvent(t, resumedSess.Events(), EventSessionStarted, 3*time.Second)
	if !rEv.SessionStarted.Resumed || rEv.SessionStarted.ProviderSessionID != "thr_prev_777" {
		t.Fatalf("expected resumed session thr_prev_777, got %+v", rEv.SessionStarted)
	}
}

func TestMockAdapterAndRegistry(t *testing.T) {
	exitZero := 0
	mock := NewMockAdapter(
		MockTurnScript{
			ReasoningChunks: []string{"Thinking..."},
			Tools: []MockToolScript{
				{
					ItemID:       "mock_cmd_1",
					ToolName:     "Bash",
					InputSummary: "echo hi",
					OutputChunks: []string{"hi\n"},
					ExitCode:     &exitZero,
				},
			},
			Requests: []MockRequestScript{
				{
					ID:       "mock_perm_1",
					Kind:     protocol.RequestKindPermission,
					Title:    "Allow echo",
					ToolName: "Bash",
					Command:  "echo hi",
				},
			},
			TextChunks: []string{"Hello ", "world!"},
			Usage:      &protocol.TokenUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
		},
		MockTurnScript{
			WaitUntilStopped: true,
		},
	)

	reg := NewRegistry(helperClaudeAdapter(t), helperCodexAdapter(t, "codex"), mock)
	providers, err := reg.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Registry.Refresh: %v", err)
	}
	if len(providers) != 3 {
		t.Fatalf("expected 3 providers, got %d", len(providers))
	}

	// Verify SetModelFlags overrides model enabled/favorite flags.
	f := false
	tr := true
	if err := reg.SetModelFlags(MockDriverID, "mock-sonnet", &f, &tr); err != nil {
		t.Fatalf("SetModelFlags: %v", err)
	}
	models, err := reg.Models(context.Background(), MockDriverID)
	if err != nil || len(models) != 1 || models[0].Enabled || !models[0].Favorite {
		t.Fatalf("unexpected flagged models: %+v err=%v", models, err)
	}

	// A change that can't be saved isn't made, so that the caller hears of it.
	reg.KeepModelFlags(nil, func(protocol.ProviderSetModelFlagsParams) ([]protocol.ProviderSetModelFlagsParams, error) {
		return nil, errors.New("disk full")
	})
	if err := reg.SetModelFlags(MockDriverID, "mock-sonnet", &tr, &f); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("SetModelFlags without a place to save: %v", err)
	}
	if models, err := reg.Models(context.Background(), MockDriverID); err != nil || len(models) != 1 || models[0].Enabled || !models[0].Favorite {
		t.Fatalf("models after a failed save: %+v err=%v", models, err)
	}

	ad, err := reg.Get(MockDriverID)
	if err != nil {
		t.Fatalf("Registry.Get(mock): %v", err)
	}
	ctrl := NewTurnControl(context.Background())
	sess, err := ad.StartSession(context.Background(), SessionRequest{ThreadID: "thr_m"}, ctrl)
	if err != nil {
		t.Fatalf("Mock StartSession: %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, time.Second)

	if err := sess.SendTurn(context.Background(), TurnInput{Text: "go"}); err != nil {
		t.Fatalf("Mock SendTurn 1: %v", err)
	}
	var text string
	var gotReq, gotDone bool
	for !gotDone {
		ev := <-sess.Events()
		switch ev.Kind {
		case EventRuntimeRequest:
			gotReq = true
			if err := sess.RespondRequest(context.Background(), ev.RuntimeRequest.Request.ID, map[string]any{"decision": "allow"}); err != nil {
				t.Fatalf("Mock RespondRequest: %v", err)
			}
		case EventTextDelta:
			text += ev.TextDelta.Delta
		case EventTurnCompleted:
			gotDone = true
		}
	}
	if !gotReq || text != "Hello world!" {
		t.Fatalf("unexpected mock turn 1 result: gotReq=%v text=%q", gotReq, text)
	}

	// Turn 2: steer + StopTurn.
	if err := sess.SendTurn(context.Background(), TurnInput{Text: "wait"}); err != nil {
		t.Fatalf("Mock SendTurn 2: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTurnStarted, time.Second)
	if err := sess.Steer(context.Background(), "m_st_1", "pivot", nil); err != nil {
		t.Fatalf("Mock Steer: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventSteered, time.Second)
	if err := ctrl.StopTurn(context.Background()); err != nil {
		t.Fatalf("Mock StopTurn: %v", err)
	}
	endEv := waitEvent(t, sess.Events(), EventTurnCompleted, time.Second)
	if endEv.TurnCompleted.Outcome != "interrupted" {
		t.Fatalf("expected interrupted mock turn 2, got %+v", endEv.TurnCompleted)
	}
}

func TestImporterClaudeAndCodex(t *testing.T) {
	tmp := t.TempDir()
	claudeDir := filepath.Join(tmp, "claude-projects", "-Users-dev-repo")
	codexDir := filepath.Join(tmp, "codex-sessions", "2026", "11", "28")
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}

	claudePath := filepath.Join(claudeDir, "sess-claude-1.jsonl")
	claudeJSONL := strings.Join([]string{
		`{"type":"summary","summary":"Fix provider race condition","timestamp":"2026-11-28T10:00:00Z"}`,
		`{"type":"user","uuid":"u1","sessionId":"sess-claude-1","cwd":"/Users/dev/repo","gitBranch":"main","timestamp":"2026-11-28T10:00:01Z","message":{"role":"user","content":"Please fix the race in adapter.go"}}`,
		`{"type":"assistant","uuid":"a1","sessionId":"sess-claude-1","timestamp":"2026-11-28T10:00:05Z","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"thinking","thinking":"Inspecting mutex usage"},{"type":"text","text":"I will run go test -race first."},{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"go test -race ./..."}}],"usage":{"input_tokens":100,"output_tokens":40}}}`,
		`{"type":"user","uuid":"u2","sessionId":"sess-claude-1","timestamp":"2026-11-28T10:00:07Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"PASS\nok","is_error":false}]}}`,
		`{corrupt trailing line`,
	}, "\n")
	if err := os.WriteFile(claudePath, []byte(claudeJSONL), 0o644); err != nil {
		t.Fatal(err)
	}

	codexPath := filepath.Join(codexDir, "rollout-codex-1.jsonl")
	codexJSONL := strings.Join([]string{
		`{"timestamp":"2026-11-28T12:00:00Z","type":"session_meta","payload":{"id":"sess-codex-1","timestamp":"2026-11-28T12:00:00Z","cwd":"/Users/dev/codex-app","model":"gpt-5.4","git":{"branch":"feat/providers"}}}`,
		`{"timestamp":"2026-11-28T12:00:01Z","type":"response_item","payload":{"type":"message","id":"m1","role":"user","content":[{"type":"input_text","text":"Add codex app-server tests"}]}}`,
		`{"timestamp":"2026-11-28T12:00:02Z","type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"Need TestHelperProcess"}]}}`,
		`{"timestamp":"2026-11-28T12:00:03Z","type":"response_item","payload":{"type":"function_call","call_id":"call_1","name":"shell_command","arguments":"{\"command\":\"go test ./...\"}"}}`,
		`{"timestamp":"2026-11-28T12:00:04Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"ok glitched-nova/internal/daemon/provider"}}`,
		`{"timestamp":"2026-11-28T12:00:05Z","type":"response_item","payload":{"type":"message","id":"m2","role":"assistant","content":[{"type":"output_text","text":"Added full JSON-RPC tests."}]}}`,
	}, "\n")
	if err := os.WriteFile(codexPath, []byte(codexJSONL), 0o644); err != nil {
		t.Fatal(err)
	}

	imp := NewImporter()
	cands, err := imp.Discover(context.Background(), ImporterOptions{
		ClaudeRoot: filepath.Join(tmp, "claude-projects"),
		CodexRoot:  filepath.Join(tmp, "codex-sessions"),
		ImportedIDs: map[string]bool{
			ImportKey("claude:sess-claude-1"): true,
		},
	})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected 2 candidates, got %d: %+v", len(cands), cands)
	}

	// Sorted newest-first: Codex (12:00) before Claude (10:00).
	if cands[0].Source != CodexDriverID || cands[0].ID != ImportKey("codex:sess-codex-1") || cands[0].AlreadyImport {
		t.Fatalf("unexpected first candidate: %+v", cands[0])
	}
	if cands[1].Source != ClaudeDriverID || cands[1].ID != ImportKey("claude:sess-claude-1") || !cands[1].AlreadyImport {
		t.Fatalf("unexpected second candidate: %+v", cands[1])
	}

	// Parse Claude session.
	claudeParsed, err := imp.ParseSession(context.Background(), cands[1])
	if err != nil {
		t.Fatalf("ParseSession claude: %v", err)
	}
	if claudeParsed.Thread.Title != "Fix provider race condition" ||
		claudeParsed.Thread.WorktreePath != "/Users/dev/repo" ||
		claudeParsed.Thread.ModelID != "claude-sonnet-4-6" ||
		claudeParsed.Thread.Branch != "main" {
		t.Fatalf("unexpected parsed claude thread: %+v", claudeParsed.Thread)
	}
	if len(claudeParsed.Messages) != 2 {
		t.Fatalf("expected 2 claude messages (tool_result-only user skipped), got %d: %+v", len(claudeParsed.Messages), claudeParsed.Messages)
	}
	if claudeParsed.Messages[1].Reasoning != "Inspecting mutex usage" {
		t.Fatalf("unexpected claude reasoning: %q", claudeParsed.Messages[1].Reasoning)
	}
	if len(claudeParsed.TurnItems) != 1 || claudeParsed.TurnItems[0].OutputPreview != "PASS\nok" || claudeParsed.TurnItems[0].Kind != protocol.TurnItemCommand {
		t.Fatalf("unexpected claude turn items: %+v", claudeParsed.TurnItems)
	}

	// Parse Codex session.
	codexParsed, err := imp.ParseSession(context.Background(), cands[0])
	if err != nil {
		t.Fatalf("ParseSession codex: %v", err)
	}
	if codexParsed.Thread.Title != "Add codex app-server tests" ||
		codexParsed.Thread.WorktreePath != "/Users/dev/codex-app" ||
		codexParsed.Thread.Branch != "feat/providers" ||
		codexParsed.Thread.ModelID != "gpt-5.4" {
		t.Fatalf("unexpected parsed codex thread: %+v", codexParsed.Thread)
	}
	if len(codexParsed.Messages) != 2 || codexParsed.Messages[1].Reasoning != "Need TestHelperProcess" {
		t.Fatalf("unexpected codex messages: %+v", codexParsed.Messages)
	}
	if len(codexParsed.TurnItems) != 1 || !strings.Contains(codexParsed.TurnItems[0].OutputPreview, "ok glitched-nova/internal/daemon/provider") {
		t.Fatalf("unexpected codex turn items: %+v", codexParsed.TurnItems)
	}
}

func TestClaudeAdapterMultimodalImageAndFileAttachments(t *testing.T) {
	tmp := t.TempDir()
	// Minimal valid 1x1 PNG header + payload.
	pngBytes := []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
	}
	imgPath := filepath.Join(tmp, "shot.png")
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(tmp, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("hello notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	largeImgPath := filepath.Join(tmp, "huge.png")
	largeBuf := make([]byte, claudeMaxInlineImageBytes+16)
	copy(largeBuf, pngBytes)
	if err := os.WriteFile(largeImgPath, largeBuf, 0o600); err != nil {
		t.Fatal(err)
	}

	adapter := helperClaudeAdapter(t)
	ctrl := NewTurnControl(context.Background())
	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_att",
		RunID:    "run_att",
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	if err := sess.SendTurn(context.Background(), TurnInput{
		Text: "inspect_attachments",
		Attachments: []TurnAttachment{
			{ID: "a1", Filename: "shot.png", MimeType: "image/png", Path: imgPath},
			{ID: "a2", Filename: "notes.txt", MimeType: "text/plain", Path: txtPath},
			{ID: "a3", Filename: "huge.png", MimeType: "image/png", Path: largeImgPath},
		},
	}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}

	ev := waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

	var blocks []struct {
		Type   string `json:"type"`
		Text   string `json:"text"`
		Source struct {
			Type      string `json:"type"`
			MediaType string `json:"media_type"`
			Data      string `json:"data"`
		} `json:"source"`
	}
	if err := json.Unmarshal([]byte(ev.TextDelta.Delta), &blocks); err != nil {
		t.Fatalf("unmarshal echoed content blocks: %v (raw=%q)", err, ev.TextDelta.Delta)
	}
	if len(blocks) != 4 {
		t.Fatalf("expected 4 content blocks (text + image + txt ref + large img ref), got %d: %+v", len(blocks), blocks)
	}
	if blocks[0].Type != "text" || blocks[0].Text != "inspect_attachments" {
		t.Fatalf("unexpected block[0]: %+v", blocks[0])
	}
	if blocks[1].Type != "image" || blocks[1].Source.Type != "base64" || blocks[1].Source.MediaType != "image/png" || blocks[1].Source.Data == "" {
		t.Fatalf("expected inline base64 image/png block, got %+v", blocks[1])
	}
	if blocks[2].Type != "text" || !strings.Contains(blocks[2].Text, txtPath) {
		t.Fatalf("expected non-image attachment text reference with real path, got %+v", blocks[2])
	}
	if blocks[3].Type != "text" || !strings.Contains(blocks[3].Text, largeImgPath) {
		t.Fatalf("expected >=4MiB image to fall back to file path reference, got %+v", blocks[3])
	}
}

func TestCodexAdapterCapabilitiesHonest(t *testing.T) {
	caps := NewCodexAdapter(CodexConfig{}).Capabilities()
	if caps.ForkSession {
		t.Fatal("expected Codex Capabilities().ForkSession to be false until wired")
	}
	if caps.RollbackTurn {
		t.Fatal("expected Codex Capabilities().RollbackTurn to be false until wired")
	}
	if !caps.ResumeSession {
		t.Fatal("expected Codex Capabilities().ResumeSession to be true")
	}
}

func TestEnrichedPATHPreservesBaseAndAppendsStandardDirs(t *testing.T) {
	t.Setenv("NOVA_SKIP_SHELL_PATH", "1")
	home := filepath.Join(string(os.PathSeparator), "tmp", "nova-test-home")
	got := enrichedPATH("/custom/first:/usr/bin:/bin", home)
	parts := filepath.SplitList(got)
	if len(parts) < 5 {
		t.Fatalf("expected enriched PATH entries, got %q", got)
	}
	if parts[0] != "/custom/first" || parts[1] != "/usr/bin" || parts[2] != "/bin" {
		t.Fatalf("expected caller PATH preserved first, got %v", parts[:3])
	}
	wantDirs := []string{
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, ".bun", "bin"),
		"/opt/homebrew/bin",
		"/opt/homebrew/opt/node@24/bin",
		"/usr/local/bin",
	}
	seen := make(map[string]int, len(parts))
	for _, p := range parts {
		seen[p]++
		if seen[p] > 1 {
			t.Fatalf("duplicate PATH entry %q in %q", p, got)
		}
	}
	for _, want := range wantDirs {
		if seen[want] == 0 {
			t.Fatalf("expected %q in enriched PATH %q", want, got)
		}
	}
}

type countingProbeAdapter struct {
	id         string
	delay      time.Duration
	probeCalls atomic.Int32
}

func (a *countingProbeAdapter) DriverID() string { return a.id }
func (a *countingProbeAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true}
}
func (a *countingProbeAdapter) Probe(ctx context.Context) (protocol.ProviderInfo, error) {
	a.probeCalls.Add(1)
	select {
	case <-time.After(a.delay):
	case <-ctx.Done():
		return protocol.ProviderInfo{}, ctx.Err()
	}
	return protocol.ProviderInfo{
		ID:            a.id,
		Name:          "Counting " + a.id,
		Available:     true,
		Authenticated: true,
		DefaultModel:  a.id + "-default",
		Models: []protocol.ModelInfo{
			{ID: a.id + "-default", ProviderID: a.id, Name: "Default", Enabled: true},
		},
	}, nil
}
func (a *countingProbeAdapter) Models(ctx context.Context) ([]protocol.ModelInfo, error) {
	info, err := a.Probe(ctx)
	return info.Models, err
}
func (a *countingProbeAdapter) StartSession(context.Context, SessionRequest, *TurnControl) (Session, error) {
	return nil, ErrUnsupported
}

func TestRegistryRefreshSingleflightCoalescesConcurrentProbes(t *testing.T) {
	adapter := &countingProbeAdapter{id: "slow", delay: 80 * time.Millisecond}
	reg := NewRegistry(adapter)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	counts := make(chan int, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			providers, err := reg.Refresh(ctx)
			if err != nil {
				errs <- err
				return
			}
			if len(providers) != 1 {
				errs <- fmt.Errorf("expected 1 provider, got %d", len(providers))
				return
			}
			counts <- len(providers[0].Models)
		}()
	}
	wg.Wait()
	close(errs)
	close(counts)
	for err := range errs {
		t.Fatalf("concurrent Refresh failed: %v", err)
	}
	for n := range counts {
		if n != 1 {
			t.Fatalf("expected 1 model per caller, got %d", n)
		}
	}
	if got := adapter.probeCalls.Load(); got != 1 {
		t.Fatalf("expected concurrent Refresh calls to coalesce into 1 Probe call, got %d", got)
	}
}

func TestLiveLocalCLIProbe(t *testing.T) {
	if os.Getenv("NOVA_LIVE_CLI_PROBE") != "1" {
		t.Skip("set NOVA_LIVE_CLI_PROBE=1 to run read-only live probe against installed local CLIs")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	reg := NewDefaultRegistry()
	providers, err := reg.Refresh(ctx)
	if err != nil {
		t.Fatalf("Registry.Refresh: %v", err)
	}
	for _, pr := range providers {
		t.Logf("provider=%s available=%v authenticated=%v version=%q defaultModel=%q models=%d err=%q",
			pr.ID, pr.Available, pr.Authenticated, pr.Version, pr.DefaultModel, len(pr.Models), pr.Error)
		for _, m := range pr.Models {
			t.Logf("  [%s] id=%s name=%q family=%s ctx=%d effort=%v cost=%.2f/%.2f tags=%v",
				pr.ID, m.ID, m.Name, m.Family, m.ContextWindow, m.SupportsEffort, m.InputCostPer1M, m.OutputCostPer1M, m.Tags)
		}
	}
	allModels, err := reg.Models(ctx, "")
	if err != nil {
		t.Fatalf("Registry.Models: %v", err)
	}
	t.Logf("total live models via Registry.Models: %d", len(allModels))
}

func waitEvent(t *testing.T, ch <-chan AgentEvent, kind AgentEventKind, timeout time.Duration) AgentEvent {
	t.Helper()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("events channel closed while waiting for %s", kind)
			}
			if ev.Kind == kind {
				return ev
			}
		case <-timer.C:
			t.Fatalf("timed out after %v waiting for event %s", timeout, kind)
		}
	}
}

func TestProvider_ClaudeAndCodexMCPArgInjection(t *testing.T) {
	tmp := t.TempDir()

	// 1. Codex: verify req.CodexMCPArgs (-c mcp_servers.*) are passed BEFORE "app-server".
	codexArgsLog := filepath.Join(tmp, "codex_args.txt")
	fakeCodex := filepath.Join(tmp, "fake-codex")
	codexScript := `#!/bin/sh
printf '%s\n' "$@" > "$ARGS_LOG"
while IFS= read -r line; do
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":1,"result":{"userAgent":"codex-test"}}\n'
      ;;
    *'"method":"thread/start"'*)
      printf '{"jsonrpc":"2.0","id":2,"result":{"thread":{"id":"codex_thr_mcp"}}}\n'
      ;;
  esac
done
`
	testscript.Write(t, fakeCodex, codexScript)

	codexAdapter := NewCodexAdapter(CodexConfig{
		BinaryPath: fakeCodex,
		Env:        map[string]string{"ARGS_LOG": codexArgsLog},
	})
	codexSess, err := codexAdapter.StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_codex_mcp",
		CodexMCPArgs: []string{
			"-c", `mcp_servers.nova.command="/usr/local/bin/nova"`,
			"-c", `mcp_servers.nova.args=["mcp", "--thread", "thr_codex_mcp"]`,
			"-c", `mcp_servers.docs.url="https://docs.example.com/mcp"`,
		},
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("CodexAdapter.StartSession: %v", err)
	}
	_ = codexSess.Close()

	codexRaw, err := os.ReadFile(codexArgsLog)
	if err != nil {
		t.Fatalf("read codex args log: %v", err)
	}
	codexLines := strings.Split(strings.TrimSpace(string(codexRaw)), "\n")
	appServerIdx := -1
	novaCmdIdx := -1
	docsURLIdx := -1
	for i, arg := range codexLines {
		if arg == "app-server" {
			appServerIdx = i
		}
		if strings.HasPrefix(arg, "mcp_servers.nova.command=") {
			novaCmdIdx = i
		}
		if strings.HasPrefix(arg, "mcp_servers.docs.url=") {
			docsURLIdx = i
		}
	}
	if appServerIdx < 0 || novaCmdIdx < 0 || docsURLIdx < 0 {
		t.Fatalf("missing expected Codex MCP args or app-server in %v", codexLines)
	}
	if novaCmdIdx >= appServerIdx || docsURLIdx >= appServerIdx {
		t.Fatalf("expected Codex -c mcp_servers.* args BEFORE app-server, got %v", codexLines)
	}

	// 2. Claude: verify --mcp-config <path> is passed WITHOUT --strict-mcp-config.
	claudeArgsLog := filepath.Join(tmp, "claude_args.txt")
	fakeClaude := filepath.Join(tmp, "fake-claude")
	claudeScript := `#!/bin/sh
printf '%s\n' "$@" > "$ARGS_LOG"
printf '{"type":"system","subtype":"init","session_id":"claude_sess_mcp","model":"claude-sonnet-4-6"}\n'
cat >/dev/null
`
	testscript.Write(t, fakeClaude, claudeScript)
	mcpJSONPath := filepath.Join(tmp, "mcp.json")
	if err := os.WriteFile(mcpJSONPath, []byte(`{"mcpServers":{"nova":{"command":"nova","args":["mcp"]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	claudeAdapter := NewClaudeAdapter(ClaudeConfig{
		BinaryPath: fakeClaude,
		Env:        map[string]string{"ARGS_LOG": claudeArgsLog},
	})
	claudeSess, err := claudeAdapter.StartSession(context.Background(), SessionRequest{
		ThreadID:      "thr_claude_mcp",
		MCPConfigPath: mcpJSONPath,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("ClaudeAdapter.StartSession: %v", err)
	}
	_ = waitEvent(t, claudeSess.Events(), EventSessionStarted, 3*time.Second)
	_ = claudeSess.Close()

	claudeRaw, err := os.ReadFile(claudeArgsLog)
	if err != nil {
		t.Fatalf("read claude args log: %v", err)
	}
	claudeLines := strings.Split(strings.TrimSpace(string(claudeRaw)), "\n")
	foundMCPConfig := false
	for i, arg := range claudeLines {
		if arg == "--strict-mcp-config" {
			t.Fatalf("Claude StartSession must NOT pass --strict-mcp-config, got %v", claudeLines)
		}
		if arg == "--mcp-config" && i+1 < len(claudeLines) && claudeLines[i+1] == mcpJSONPath {
			foundMCPConfig = true
		}
	}
	if !foundMCPConfig {
		t.Fatalf("expected --mcp-config %q in Claude args, got %v", mcpJSONPath, claudeLines)
	}
}

func TestCodexClaudeAndACPSkillHarnessDelivery(t *testing.T) {
	tmp := t.TempDir()
	skillRoot := filepath.Join(tmp, "run-skills", "abc123")
	skillFile := filepath.Join(skillRoot, "skills", "deploy", "SKILL.md")
	skillsPayload := SessionSkills{
		Root: skillRoot,
		List: []SessionSkill{{
			Name:        "deploy",
			Description: "Ship staging",
			Path:        skillFile,
		}},
	}

	// 1. Claude passes --plugin-dir <skillRoot>.
	claudeArgsLog := filepath.Join(tmp, "claude_skill_args.txt")
	fakeClaude := filepath.Join(tmp, "fake-claude-skill")
	testscript.Write(t, fakeClaude, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGS_LOG\"\nprintf '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"claude_sess_skill\",\"model\":\"claude-sonnet-4-6\"}\\n'\ncat >/dev/null\n")
	claudeSess, err := NewClaudeAdapter(ClaudeConfig{
		BinaryPath: fakeClaude,
		Env:        map[string]string{"ARGS_LOG": claudeArgsLog},
	}).StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_claude_skills",
		Skills:   skillsPayload,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("Claude StartSession: %v", err)
	}
	_ = waitEvent(t, claudeSess.Events(), EventSessionStarted, 3*time.Second)
	_ = claudeSess.Close()
	rawArgs, err := os.ReadFile(claudeArgsLog)
	if err != nil {
		t.Fatal(err)
	}
	argLines := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	foundPluginDir := false
	for i, arg := range argLines {
		if arg == "--plugin-dir" && i+1 < len(argLines) && argLines[i+1] == skillRoot {
			foundPluginDir = true
			break
		}
	}
	if !foundPluginDir {
		t.Fatalf("expected --plugin-dir %q in Claude args, got %v", skillRoot, argLines)
	}

	// 2. Codex sends skills/extraRoots/set before thread/start with <root>/skills.
	codexMethodsLog := filepath.Join(tmp, "codex_methods.log")
	fakeCodex := filepath.Join(tmp, "fake-codex-skill")
	codexScript := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$METHODS_LOG"
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":1,"result":{"userAgent":"codex-test"}}\n'
      ;;
    *'"method":"skills/extraRoots/set"'*)
      printf '{"jsonrpc":"2.0","id":2,"result":{}}\n'
      ;;
    *'"method":"thread/start"'*)
      printf '{"jsonrpc":"2.0","id":3,"result":{"thread":{"id":"codex_thr_skill"}}}\n'
      ;;
  esac
done
`
	testscript.Write(t, fakeCodex, codexScript)
	codexSess, err := NewCodexAdapter(CodexConfig{
		BinaryPath: fakeCodex,
		Env:        map[string]string{"METHODS_LOG": codexMethodsLog},
	}).StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_codex_skills",
		Skills:   skillsPayload,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("Codex StartSession: %v", err)
	}
	_ = waitEvent(t, codexSess.Events(), EventSessionStarted, 3*time.Second)
	_ = codexSess.Close()
	codexLogBytes, err := os.ReadFile(codexMethodsLog)
	if err != nil {
		t.Fatal(err)
	}
	codexLog := string(codexLogBytes)
	wantRoot := filepath.Join(skillRoot, "skills")
	extraIdx := strings.Index(codexLog, `"method":"skills/extraRoots/set"`)
	startIdx := strings.Index(codexLog, `"method":"thread/start"`)
	if extraIdx < 0 || startIdx < 0 || extraIdx > startIdx {
		t.Fatalf("expected skills/extraRoots/set before thread/start, got:\n%s", codexLog)
	}
	if !strings.Contains(codexLog, wantRoot) {
		t.Fatalf("expected extraRoots %q in Codex RPC log, got:\n%s", wantRoot, codexLog)
	}

	// 3. Codex falls back to <glitched-nova-skills> in developerInstructions if skills/extraRoots/set returns -32601.
	codexFallbackLog := filepath.Join(tmp, "codex_fallback.log")
	fakeCodexOld := filepath.Join(tmp, "fake-codex-old")
	codexOldScript := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$METHODS_LOG"
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"jsonrpc":"2.0","id":1,"result":{"userAgent":"codex-old"}}\n'
      ;;
    *'"method":"skills/extraRoots/set"'*)
      printf '{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Method not found"}}\n'
      ;;
    *'"method":"thread/start"'*)
      printf '{"jsonrpc":"2.0","id":3,"result":{"thread":{"id":"codex_thr_old"}}}\n'
      ;;
  esac
done
`
	testscript.Write(t, fakeCodexOld, codexOldScript)
	codexOldSess, err := NewCodexAdapter(CodexConfig{
		BinaryPath: fakeCodexOld,
		Env:        map[string]string{"METHODS_LOG": codexFallbackLog},
	}).StartSession(context.Background(), SessionRequest{
		ThreadID: "thr_codex_skills_fallback",
		Skills:   skillsPayload,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("Codex fallback StartSession should not fail on -32601: %v", err)
	}
	_ = waitEvent(t, codexOldSess.Events(), EventSessionStarted, 3*time.Second)
	_ = codexOldSess.Close()
	fbLogBytes, err := os.ReadFile(codexFallbackLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(fbLogBytes), "glitched-nova-skills") || !strings.Contains(string(fbLogBytes), skillFile) {
		t.Fatalf("expected <glitched-nova-skills> fallback in developerInstructions, got:\n%s", string(fbLogBytes))
	}
}

func TestClaudePermissionFlagsAndControlRoundtrip(t *testing.T) {
	tmp := t.TempDir()
	argsLog := filepath.Join(tmp, "claude_perm_args.txt")
	stdinLog := filepath.Join(tmp, "claude_perm_stdin.jsonl")
	fakeClaude := filepath.Join(tmp, "fake-claude-perm")

	script := `#!/bin/sh
printf '%s\n' "$@" > "$ARGS_LOG"
printf '{"type":"system","subtype":"init","session_id":"claude_perm_sess","model":"claude-sonnet-4-6"}\n'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$STDIN_LOG"
  case "$line" in
    *'"subtype":"initialize"'*)
      req_id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$req_id"
      ;;
    *'"run_perm_flow"'*)
      # 1. AskUserQuestion
      printf '{"type":"control_request","request_id":"req_ask","request":{"subtype":"can_use_tool","tool_name":"AskUserQuestion","tool_use_id":"tu_ask","input":{"questions":[{"header":"Choice","question":"Pick DB?","options":[{"label":"SQLite","description":"Local"},{"label":"Postgres","description":"Server"}],"multiSelect":false}]}}}\n'
      ;;
    *'"request_id":"req_ask"'*)
      # 2. Bash tool call #1 (user clicks Always allow)
      printf '{"type":"control_request","request_id":"req_bash_1","request":{"subtype":"can_use_tool","tool_name":"Bash","display_name":"Bash","tool_use_id":"tu_b1","input":{"command":"echo first"},"description":"Run first command"}}\n'
      ;;
    *'"request_id":"req_bash_1"'*'{"behavior":"allow","destination":"session","rules":[{"toolName":"Bash"}],"type":"addRules"}'*)
      # 3. Told that Bash is allowed in this session, Claude Code only asks where a
      # rule says so.
      printf '{"type":"control_request","request_id":"req_bash_rule","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"tu_b3","input":{"command":"git push"},"decision_reason_type":"rule"}}\n'
      ;;
    *'"request_id":"req_bash_1"'*)
      # Not told so, it asks about the next command too.
      printf '{"type":"control_request","request_id":"req_bash_2","request":{"subtype":"can_use_tool","tool_name":"Bash","tool_use_id":"tu_b2","input":{"command":"echo second"}}}\n'
      ;;
    *'"request_id":"req_bash_rule"'*)
      # 4. Write tool call (user clicks Later -> must be DENIED, never allowed)
      printf '{"type":"control_request","request_id":"req_write","request":{"subtype":"can_use_tool","tool_name":"Write","tool_use_id":"tu_w1","input":{"file_path":"/tmp/a.txt"}}}\n'
      ;;
    *'"request_id":"req_write"'*)
      # 5. ExitPlanMode (user allows -> must send setMode updatedPermissions)
      printf '{"type":"control_request","request_id":"req_exit_plan","request":{"subtype":"can_use_tool","tool_name":"ExitPlanMode","tool_use_id":"tu_ep","input":{"plan":"Do X"}}}\n'
      ;;
    *'"request_id":"req_exit_plan"'*)
      printf '{"type":"result","subtype":"success","is_error":false,"result":"done"}\n'
      ;;
  esac
done
`
	testscript.Write(t, fakeClaude, script)

	// Verify FullAccess launches with --print, --permission-prompt-tool stdio, --permission-mode bypassPermissions, --allow-dangerously-skip-permissions.
	adapter := NewClaudeAdapter(ClaudeConfig{
		BinaryPath: fakeClaude,
		Env:        map[string]string{"ARGS_LOG": argsLog, "STDIN_LOG": stdinLog},
	})
	fullSess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID:       "thr_full",
		PermissionMode: protocol.PermissionFullAccess,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("StartSession(FullAccess): %v", err)
	}
	_ = waitEvent(t, fullSess.Events(), EventSessionStarted, 3*time.Second)
	_ = fullSess.Close()

	fullArgsRaw, _ := os.ReadFile(argsLog)
	fullArgs := strings.Split(strings.TrimSpace(string(fullArgsRaw)), "\n")
	assertArgPair := func(args []string, flag, val string) {
		t.Helper()
		for i, a := range args {
			if a == flag {
				if val == "" {
					return
				}
				if i+1 < len(args) && args[i+1] == val {
					return
				}
			}
		}
		t.Fatalf("expected %s %s in args %v", flag, val, args)
	}
	assertArgPair(fullArgs, "--print", "")
	assertArgPair(fullArgs, "--permission-prompt-tool", "stdio")
	assertArgPair(fullArgs, "--permission-mode", "bypassPermissions")
	assertArgPair(fullArgs, "--allow-dangerously-skip-permissions", "")

	// Now test Supervised interactive flow: AskUserQuestion, Always allow (+ a rule that still asks), Later -> deny, ExitPlanMode.
	_ = os.Remove(stdinLog)
	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID:       "thr_perm",
		PermissionMode: protocol.PermissionSupervised,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("StartSession(Supervised): %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	supArgsRaw, _ := os.ReadFile(argsLog)
	supArgs := strings.Split(strings.TrimSpace(string(supArgsRaw)), "\n")
	assertArgPair(supArgs, "--permission-prompt-tool", "stdio")
	assertArgPair(supArgs, "--permission-mode", "default")

	if err := sess.SendTurn(context.Background(), TurnInput{Text: "run_perm_flow"}); err != nil {
		t.Fatalf("SendTurn: %v", err)
	}

	var seenIDs []string
	deadline := time.After(5 * time.Second)
	done := false
	for !done {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("events closed early; seen=%v", seenIDs)
			}
			switch ev.Kind {
			case EventRuntimeRequest:
				req := ev.RuntimeRequest.Request
				seenIDs = append(seenIDs, req.ID)
				switch req.ID {
				case "req_ask":
					if req.Kind != protocol.RequestKindClarify || len(req.Questions) != 1 || req.Questions[0].Prompt != "Pick DB?" {
						t.Fatalf("unexpected AskUserQuestion request: %+v", req)
					}
					if err := sess.RespondRequest(context.Background(), req.ID, map[string]any{
						"decision": "submit",
						"answers":  map[string][]string{req.Questions[0].ID: {req.Questions[0].Options[0].ID}},
					}); err != nil {
						t.Fatalf("RespondRequest(req_ask): %v", err)
					}
				case "req_bash_1":
					if req.Kind != protocol.RequestKindPermission || req.Command != "echo first" {
						t.Fatalf("unexpected req_bash_1: %+v", req)
					}
					if err := sess.RespondRequest(context.Background(), req.ID, map[string]any{
						"decision":    "always",
						"rulePattern": "Bash",
					}); err != nil {
						t.Fatalf("RespondRequest(req_bash_1): %v", err)
					}
				case "req_bash_2":
					t.Fatal("Claude Code wasn't told that Bash is allowed for the session, so the user is asked again")
				case "req_bash_rule":
					if err := sess.RespondRequest(context.Background(), req.ID, map[string]any{"decision": "deny"}); err != nil {
						t.Fatalf("RespondRequest(req_bash_rule): %v", err)
					}
				case "req_write":
					if req.TargetPath != "/tmp/a.txt" {
						t.Fatalf("unexpected req_write: %+v", req)
					}
					if err := sess.RespondRequest(context.Background(), req.ID, map[string]any{
						"decision": "later",
					}); err != nil {
						t.Fatalf("RespondRequest(req_write): %v", err)
					}
				case "req_exit_plan":
					if req.Title != "Approve plan" {
						t.Fatalf("unexpected req_exit_plan: %+v", req)
					}
					if err := sess.RespondRequest(context.Background(), req.ID, map[string]any{
						"decision":  "allow",
						"afterPlan": "supervised", // which the engine always says
					}); err != nil {
						t.Fatalf("RespondRequest(req_exit_plan): %v", err)
					}
				}
			case EventTurnCompleted:
				done = true
			}
		case <-deadline:
			t.Fatalf("timed out waiting for permission flow; seen=%v", seenIDs)
		}
	}

	rawStdin, err := os.ReadFile(stdinLog)
	if err != nil {
		t.Fatalf("read stdinLog: %v", err)
	}
	resByID := map[string]map[string]any{}
	sawInit := false
	for _, line := range strings.Split(strings.TrimSpace(string(rawStdin)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["type"] == "control_request" {
			if r, _ := m["request"].(map[string]any); r["subtype"] == "initialize" {
				sawInit = true
			}
		}
		if m["type"] == "control_response" {
			inner, _ := m["response"].(map[string]any)
			rid, _ := inner["request_id"].(string)
			body, _ := inner["response"].(map[string]any)
			resByID[rid] = body
		}
	}
	if !sawInit {
		t.Fatalf("expected initialize control_request sent on StartSession")
	}
	// Check req_ask translated option ID -> label and question ID -> prompt text.
	askBody := resByID["req_ask"]
	if askBody["behavior"] != "allow" {
		t.Fatalf("expected req_ask allow, got %+v", askBody)
	}
	askUpd, _ := askBody["updatedInput"].(map[string]any)
	askAns, _ := askUpd["answers"].(map[string]any)
	if askAns["Pick DB?"] != "SQLite" {
		t.Fatalf("expected AskUserQuestion answers keyed by prompt with label 'SQLite', got %+v", askAns)
	}
	// Check req_bash_1 sent valid addRules updatedPermissions.
	b1 := resByID["req_bash_1"]
	if b1["behavior"] != "allow" {
		t.Fatalf("expected req_bash_1 allow, got %+v", b1)
	}
	perms, _ := b1["updatedPermissions"].([]any)
	if len(perms) != 1 {
		t.Fatalf("expected 1 updatedPermissions rule on always allow, got %+v", b1)
	}
	// Check that the user was asked, and denied it, where a rule asks after "Always allow".
	if b := resByID["req_bash_rule"]; !slices.Contains(seenIDs, "req_bash_rule") || b["behavior"] != "deny" {
		t.Fatalf("the user wasn't asked for the rule: seen %v, answered %+v", seenIDs, b)
	}
	// Check req_write ("later") was DENIED, never allowed.
	if w := resByID["req_write"]; w["behavior"] != "deny" {
		t.Fatalf("expected req_write ('later') to send behavior=deny, got %+v", w)
	}
	// Check req_exit_plan sent setMode updatedPermissions.
	ep := resByID["req_exit_plan"]
	if ep["behavior"] != "allow" {
		t.Fatalf("expected req_exit_plan allow, got %+v", ep)
	}
	epPerms, _ := ep["updatedPermissions"].([]any)
	if len(epPerms) != 1 {
		t.Fatalf("expected setMode updatedPermissions on ExitPlanMode, got %+v", ep)
	}
}

func TestCodexApprovalAndInputSchemas(t *testing.T) {
	// 1. Verify all 4 permission modes map cleanly.
	cases := []struct {
		mode    protocol.PermissionMode
		wantPol string
		wantSbx string
	}{
		{protocol.PermissionSupervised, "untrusted", "workspace-write"},
		{protocol.PermissionAutoEdit, "on-request", "workspace-write"},
		{protocol.PermissionFullAccess, "never", "danger-full-access"},
		{protocol.PermissionPlan, "on-request", "read-only"},
	}
	for _, tc := range cases {
		pol, sbx := codexApprovalAndSandbox(tc.mode)
		if pol != tc.wantPol || sbx != tc.wantSbx {
			t.Fatalf("codexApprovalAndSandbox(%s) = (%q, %q), want (%q, %q)", tc.mode, pol, sbx, tc.wantPol, tc.wantSbx)
		}
	}

	// 2. Drive a fake codex app-server exercising thread/resume approvalPolicy+sandbox,
	// item/tool/requestUserInput, item/permissions/requestApproval, execCommandApproval, and mcpServer/elicitation/request.
	tmp := t.TempDir()
	rpcLog := filepath.Join(tmp, "codex_rpc_in.jsonl")
	fakeCodex := filepath.Join(tmp, "fake-codex-perm")
	script := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$RPC_LOG"
  case "$line" in
    *'"method":"initialize"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"userAgent":"codex-test"}}\n' "$id"
      ;;
    *'"method":"thread/resume"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"thread":{"id":"thr_resumed","model":"gpt-5.4","cwd":"."}}}\n' "$id"
      ;;
    *'"method":"turn/start"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
      printf '{"jsonrpc":"2.0","id":%s,"result":{"turn":{"id":"turn_1"}}}\n' "$id"
      printf '{"jsonrpc":"2.0","id":101,"method":"item/tool/requestUserInput","params":{"itemId":"i1","turnId":"turn_1","threadId":"thr_resumed","isBlocking":true,"questions":[{"id":"q_env","header":"Env","question":"Target?","options":[{"label":"Staging","description":"Test"},{"label":"Prod","description":"Live"}]}]}}\n'
      ;;
    *'"id":101'*'"result"'*)
      printf '{"jsonrpc":"2.0","id":102,"method":"item/permissions/requestApproval","params":{"itemId":"i2","reason":"Fetch docs","permissions":{"network":{"enabled":true}}}}\n'
      ;;
    *'"id":102'*'"result"'*)
      printf '{"jsonrpc":"2.0","id":103,"method":"execCommandApproval","params":{"callId":"c3","command":["ls","-la"]}}\n'
      ;;
    *'"id":103'*'"result"'*)
      printf '{"jsonrpc":"2.0","id":104,"method":"mcpServer/elicitation/request","params":{"serverName":"github","mode":"form","message":"Pick branch","requestedSchema":{"properties":{"branch":{"title":"Branch","type":"string","enum":["main","dev"]}}}}}\n'
      ;;
    *'"id":104'*'"result"'*)
      printf '{"jsonrpc":"2.0","method":"turn/completed","params":{"turn":{"id":"turn_1","status":"completed"}}}\n'
      ;;
  esac
done
`
	testscript.Write(t, fakeCodex, script)

	adapter := NewCodexAdapter(CodexConfig{
		BinaryPath: fakeCodex,
		Env:        map[string]string{"RPC_LOG": rpcLog},
	})
	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID:          "thr_1",
		ProviderSessionID: "thr_resumed",
		PermissionMode:    protocol.PermissionPlan,
	}, NewTurnControl(context.Background()))
	if err != nil {
		t.Fatalf("Codex StartSession(resume): %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	if err := sess.SendTurn(context.Background(), TurnInput{Text: "go"}); err != nil {
		t.Fatalf("Codex SendTurn: %v", err)
	}

	deadline := time.After(5 * time.Second)
	done := false
	for !done {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("codex events closed early")
			}
			switch ev.Kind {
			case EventRuntimeRequest:
				req := ev.RuntimeRequest.Request
				switch req.ID {
				case "codex_req_101":
					if req.Kind != protocol.RequestKindClarify || len(req.Questions) != 1 {
						t.Fatalf("unexpected codex_req_101: %+v", req)
					}
					_ = sess.RespondRequest(context.Background(), req.ID, map[string]any{
						"decision": "submit",
						"answers":  map[string][]string{"q_env": {req.Questions[0].Options[0].ID}},
					})
				case "codex_req_102":
					if !strings.Contains(req.Description, "network access") {
						t.Fatalf("expected network access summary in codex_req_102, got %+v", req)
					}
					_ = sess.RespondRequest(context.Background(), req.ID, map[string]any{"decision": "always"})
				case "codex_req_103":
					_ = sess.RespondRequest(context.Background(), req.ID, map[string]any{"decision": "allow"})
				case "codex_req_104":
					if req.Kind != protocol.RequestKindClarify || len(req.Questions) != 1 {
						t.Fatalf("unexpected codex_req_104 elicitation: %+v", req)
					}
					_ = sess.RespondRequest(context.Background(), req.ID, map[string]any{
						"decision": "submit",
						"answers":  map[string][]string{"branch": {req.Questions[0].Options[1].ID}},
					})
				}
			case EventTurnCompleted:
				done = true
			}
		case <-deadline:
			t.Fatalf("timeout waiting for codex schema test")
		}
	}

	rawRPC, err := os.ReadFile(rpcLog)
	if err != nil {
		t.Fatalf("read rpcLog: %v", err)
	}
	resByID := map[float64]map[string]any{}
	var resumeParams map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(rawRPC)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if m["method"] == "thread/resume" {
			resumeParams, _ = m["params"].(map[string]any)
		}
		if idf, ok := m["id"].(float64); ok && m["result"] != nil {
			resByID[idf], _ = m["result"].(map[string]any)
		}
	}
	if resumeParams["approvalPolicy"] != "on-request" || resumeParams["sandbox"] != "read-only" {
		t.Fatalf("expected thread/resume to pass approvalPolicy=on-request sandbox=read-only, got %+v", resumeParams)
	}
	// 101: ToolRequestUserInputResponse -> {"answers": {"q_env": {"answers": ["Staging"]}}}
	r101 := resByID[101]
	a101, _ := r101["answers"].(map[string]any)
	qEnv, _ := a101["q_env"].(map[string]any)
	qEnvVals, _ := qEnv["answers"].([]any)
	if len(qEnvVals) != 1 || qEnvVals[0] != "Staging" {
		t.Fatalf("unexpected ToolRequestUserInputResponse: %+v", r101)
	}
	// 102: PermissionsRequestApprovalResponse -> {"permissions": {"network":{"enabled":true}}, "scope": "session"}
	r102 := resByID[102]
	if r102["scope"] != "session" || r102["permissions"] == nil {
		t.Fatalf("unexpected PermissionsRequestApprovalResponse: %+v", r102)
	}
	// 103: Legacy ExecCommandApprovalResponse -> {"decision": "approved"}
	if r103 := resByID[103]; r103["decision"] != "approved" {
		t.Fatalf("expected legacy execCommandApproval decision=approved, got %+v", r103)
	}
	// 104: McpServerElicitationRequestResponse -> {"action": "accept", "content": {"branch": "dev"}}
	r104 := resByID[104]
	c104, _ := r104["content"].(map[string]any)
	if r104["action"] != "accept" || c104["branch"] != "dev" {
		t.Fatalf("unexpected McpServerElicitationRequestResponse: %+v", r104)
	}
}

// TestLiveClaudeStdioPermissionRoundtrip runs a REAL end-to-end permission prompt
// roundtrip against the locally installed `claude` CLI when NOVA_LIVE_CLAUDE_PERM_TEST=1.
func TestLiveClaudeStdioPermissionRoundtrip(t *testing.T) {
	if os.Getenv("NOVA_LIVE_CLAUDE_PERM_TEST") != "1" {
		t.Skip("set NOVA_LIVE_CLAUDE_PERM_TEST=1 to run live Claude CLI permission roundtrip")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	adapter := NewClaudeAdapter(ClaudeConfig{
		ExtraArgs: []string{
			"--strict-mcp-config",
			"--mcp-config", `{"mcpServers":{}}`,
			"--settings", `{"disableAllHooks":true}`,
			"--no-session-persistence",
		},
	})
	sess, err := adapter.StartSession(ctx, SessionRequest{
		ThreadID:       "thr_live_perm",
		RunID:          "run_live_perm",
		PermissionMode: protocol.PermissionSupervised,
	}, NewTurnControl(ctx))
	if err != nil {
		t.Fatalf("StartSession(live claude): %v", err)
	}
	defer sess.Close()

	probeFile := filepath.Join(os.TempDir(), fmt.Sprintf("nova_live_perm_%d", time.Now().UnixNano()))
	prompt := fmt.Sprintf("Use the Bash tool right now to run: touch %s && echo NOVA_PERM_OK && rm -f %s . Reply with the exact output.", probeFile, probeFile)
	if err := sess.SendTurn(ctx, TurnInput{Text: prompt}); err != nil {
		t.Fatalf("SendTurn(live claude): %v", err)
	}

	var gotPermReq bool
	var gotPermTool string
	var gotText strings.Builder
	var gotCmdOut strings.Builder
	var turnDone bool

	for !turnDone {
		select {
		case ev, ok := <-sess.Events():
			if !ok {
				t.Fatalf("live claude events closed prematurely")
			}
			switch ev.Kind {
			case EventRuntimeRequest:
				req := ev.RuntimeRequest.Request
				if req.Status == protocol.RequestStatusPending {
					gotPermReq = true
					gotPermTool = req.ToolName
					t.Logf("LIVE EventRuntimeRequest: id=%s kind=%s tool=%s title=%q cmd=%q", req.ID, req.Kind, req.ToolName, req.Title, req.Command)
					if err := sess.RespondRequest(ctx, req.ID, map[string]any{"decision": "allow"}); err != nil {
						t.Fatalf("RespondRequest(live claude): %v", err)
					}
				}
			case EventTextDelta:
				gotText.WriteString(ev.TextDelta.Delta)
			case EventCommandOutputChunk:
				gotCmdOut.WriteString(ev.CommandOutputChunk.Chunk)
			case EventTurnCompleted:
				if ev.TurnCompleted.Outcome != "settled" {
					t.Fatalf("live claude turn failed: %+v", ev.TurnCompleted)
				}
				turnDone = true
			}
		case <-ctx.Done():
			t.Fatalf("live claude test timed out (gotPermReq=%v text=%q)", gotPermReq, gotText.String())
		}
	}

	if !gotPermReq {
		t.Fatalf("expected live Claude CLI to emit a real EventRuntimeRequest (can_use_tool), got none; text=%q", gotText.String())
	}
	if !strings.Contains(gotText.String(), "NOVA_PERM_OK") && !strings.Contains(gotCmdOut.String(), "NOVA_PERM_OK") {
		t.Fatalf("expected NOVA_PERM_OK in response or command output; tool=%q text=%q cmdOut=%q", gotPermTool, gotText.String(), gotCmdOut.String())
	}
	t.Logf("LIVE ROUNDTRIP PASSED: tool=%s text=%q cmdOut=%q", gotPermTool, gotText.String(), gotCmdOut.String())
}

type countingCacheAdapter struct {
	id         string
	mu         sync.Mutex
	probeCount int
	models     []protocol.ModelInfo
	defModel   string
}

func (a *countingCacheAdapter) DriverID() string { return a.id }

func (a *countingCacheAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true}
}

func (a *countingCacheAdapter) Probe(_ context.Context) (protocol.ProviderInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.probeCount++
	models := make([]protocol.ModelInfo, len(a.models))
	copy(models, a.models)
	now := time.Now().UTC()
	return protocol.ProviderInfo{
		ID:            a.id,
		Name:          "Test " + a.id,
		Available:     true,
		Authenticated: true,
		DefaultModel:  a.defModel,
		Capabilities:  a.Capabilities(),
		Models:        models,
		CheckedAt:     &now,
	}, nil
}

func (a *countingCacheAdapter) Models(_ context.Context) ([]protocol.ModelInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	models := make([]protocol.ModelInfo, len(a.models))
	copy(models, a.models)
	return models, nil
}

func (a *countingCacheAdapter) StartSession(_ context.Context, _ SessionRequest, _ *TurnControl) (Session, error) {
	return nil, ErrUnsupported
}

func (a *countingCacheAdapter) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.probeCount
}

func TestRegistryDiskCachePersistenceAndRefresh(t *testing.T) {
	ctx := context.Background()
	cachePath := filepath.Join(t.TempDir(), "provider-models-cache.json")

	// Missing cache file is ignored gracefully.
	cold := NewRegistry(&countingCacheAdapter{id: "claude"})
	cold.SetCachePath(cachePath)
	if cold.LoadCache() {
		t.Fatal("expected LoadCache() == false when cache file does not exist")
	}

	// 1. Refresh writes cache file with 0600 permissions.
	ad1 := &countingCacheAdapter{
		id:       "claude",
		defModel: "claude-sonnet-4-6",
		models: []protocol.ModelInfo{
			{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Sonnet 4.6", Enabled: true},
		},
	}
	reg1 := NewRegistry(ad1)
	reg1.SetCachePath(cachePath)
	provs, err := reg1.Refresh(ctx)
	if err != nil {
		t.Fatalf("reg1.Refresh: %v", err)
	}
	if ad1.count() != 1 || len(provs) != 1 || len(provs[0].Models) != 1 {
		t.Fatalf("unexpected reg1.Refresh result: count=%d provs=%+v", ad1.count(), provs)
	}
	fi, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat cache file: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("cache file perm = %#o, want 0600", perm)
	}

	// Inject an unregistered provider into the cache file to verify LoadCache skips unknown IDs.
	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache file: %v", err)
	}
	var cf providerCacheFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		t.Fatalf("unmarshal cache file: %v", err)
	}
	cf.Providers = append(cf.Providers, protocol.ProviderInfo{
		ID:        "unregistered-driver",
		Name:      "Unregistered",
		Available: true,
		Models:    []protocol.ModelInfo{{ID: "ghost-1", ProviderID: "unregistered-driver", Name: "Ghost"}},
	})
	patched, _ := json.Marshal(cf)
	if err := os.WriteFile(cachePath, patched, 0o600); err != nil {
		t.Fatalf("write patched cache: %v", err)
	}

	// 2. Fresh Registry loads from disk and serves Providers(ctx) WITHOUT calling Probe(),
	// while preserving model flag overrides and skipping unregistered providers.
	ad2 := &countingCacheAdapter{
		id:       "claude",
		defModel: "claude-opus-5-0",
		models: []protocol.ModelInfo{
			{ID: "claude-opus-5-0", ProviderID: "claude", Name: "Opus 5.0", Enabled: true},
			{ID: "claude-sonnet-4-6", ProviderID: "claude", Name: "Sonnet 4.6", Enabled: true},
		},
	}
	reg2 := NewRegistry(ad2)
	reg2.SetCachePath(cachePath)
	favTrue := true
	if err := reg2.SetModelFlags("claude", "claude-sonnet-4-6", nil, &favTrue); err != nil {
		t.Fatalf("SetModelFlags: %v", err)
	}
	if !reg2.LoadCache() {
		t.Fatal("expected reg2.LoadCache() == true")
	}

	cachedProvs, err := reg2.Providers(ctx)
	if err != nil {
		t.Fatalf("reg2.Providers: %v", err)
	}
	if ad2.count() != 0 {
		t.Fatalf("expected 0 Probe() calls after LoadCache(), got %d", ad2.count())
	}
	if len(cachedProvs) != 1 || cachedProvs[0].ID != "claude" {
		t.Fatalf("expected only registered claude provider, got %+v", cachedProvs)
	}
	if len(cachedProvs[0].Models) != 1 || cachedProvs[0].Models[0].ID != "claude-sonnet-4-6" || !cachedProvs[0].Models[0].Favorite {
		t.Fatalf("expected cached model with preserved favorite flag, got %+v", cachedProvs[0].Models)
	}

	// 3. Explicit Refresh(ctx) probes live and updates cache on disk.
	refreshed, err := reg2.Refresh(ctx)
	if err != nil {
		t.Fatalf("reg2.Refresh: %v", err)
	}
	if ad2.count() != 1 || len(refreshed) != 1 || len(refreshed[0].Models) != 2 {
		t.Fatalf("expected live refresh with 2 models, count=%d refreshed=%+v", ad2.count(), refreshed)
	}

	// Verify updated cache on disk loads into reg3 without probing.
	ad3 := &countingCacheAdapter{id: "claude"}
	reg3 := NewRegistry(ad3)
	reg3.SetCachePath(cachePath)
	if !reg3.LoadCache() {
		t.Fatal("expected reg3.LoadCache() == true")
	}
	reloaded, err := reg3.Providers(ctx)
	if err != nil {
		t.Fatalf("reg3.Providers: %v", err)
	}
	if ad3.count() != 0 || len(reloaded) != 1 || len(reloaded[0].Models) != 2 || reloaded[0].DefaultModel != "claude-opus-5-0" {
		t.Fatalf("expected reloaded cache with 2 models and default claude-opus-5-0, count=%d reloaded=%+v", ad3.count(), reloaded)
	}

	// 4. Corrupt cache file is ignored gracefully.
	corruptPath := filepath.Join(t.TempDir(), "corrupt-cache.json")
	if err := os.WriteFile(corruptPath, []byte("{not-valid-json"), 0o600); err != nil {
		t.Fatalf("write corrupt cache: %v", err)
	}
	regCorrupt := NewRegistry(&countingCacheAdapter{id: "claude"})
	regCorrupt.SetCachePath(corruptPath)
	if regCorrupt.LoadCache() {
		t.Fatal("expected LoadCache() == false for corrupt JSON file")
	}
}

func runHelperClaudePromptPred(_ []string) {
	logPath := os.Getenv("HELPER_CONTROL_LOG")
	appendLog := func(line string) {
		if logPath == "" {
			return
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}
	writeLine := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
	}

	writeLine(map[string]any{
		"type":       "system",
		"subtype":    "init",
		"session_id": "claude_ps_sess",
		"model":      "claude-sonnet-4-6",
		"cwd":        ".",
	})

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var in map[string]any
		if err := json.Unmarshal([]byte(line), &in); err != nil {
			continue
		}
		switch in["type"] {
		case "control_request":
			appendLog(line)
			reqID, _ := in["request_id"].(string)
			writeLine(map[string]any{
				"type": "control_response",
				"response": map[string]any{
					"subtype":    "success",
					"request_id": reqID,
					"response":   map[string]any{},
				},
			})
		case "user":
			prompt := extractHelperUserText(in)
			switch prompt {
			case "ok_turn":
				writeLine(map[string]any{
					"type": "stream_event",
					"event": map[string]any{
						"type":  "content_block_delta",
						"index": 0,
						"delta": map[string]any{"type": "text_delta", "text": "Done."},
					},
				})
				writeLine(map[string]any{
					"type":    "result",
					"subtype": "success",
					"is_error": false,
				})
				writeLine(map[string]any{
					"type":       "prompt_suggestion",
					"suggestion": "  \"Run the unit tests\"\n",
				})
			case "paused_turn":
				writeLine(map[string]any{
					"type":    "result",
					"subtype": "success",
					"is_error": false,
				})
				writeLine(map[string]any{
					"type":       "prompt_suggestion",
					"suggestion": "Should be ignored while paused",
				})
			case "error_turn":
				writeLine(map[string]any{
					"type":     "result",
					"subtype":  "error_during_execution",
					"is_error": true,
					"error":    "boom",
				})
				writeLine(map[string]any{
					"type":       "prompt_suggestion",
					"suggestion": "Should be dropped after error",
				})
			}
		}
	}
}

func runHelperCodexPromptPred(_ []string) {
	logPath := os.Getenv("HELPER_SAMPLE_LOG")
	sampleMode := os.Getenv("HELPER_SAMPLE_MODE")
	appendLog := func(line string) {
		if logPath == "" {
			return
		}
		f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return
		}
		_, _ = f.WriteString(line + "\n")
		_ = f.Close()
	}

	var writeMu sync.Mutex
	writeLine := func(v any) {
		b, _ := json.Marshal(v)
		writeMu.Lock()
		fmt.Println(string(b))
		writeMu.Unlock()
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	turnCounter := 0

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeLine(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"serverInfo": map[string]any{"name": "codex"}}})
		case "thread/start":
			writeLine(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"thread": map[string]any{"id": "codex_thr_ps", "model": "gpt-5.4", "cwd": "."}}})
		case "turn/start":
			turnCounter++
			tid := fmt.Sprintf("codex_turn_%d", turnCounter)
			writeLine(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"turn": map[string]any{"id": tid}}})
			writeLine(map[string]any{"jsonrpc": "2.0", "method": "turn/started", "params": map[string]any{"turn": map[string]any{"id": tid}}})
			writeLine(map[string]any{"jsonrpc": "2.0", "method": "item/agentMessage/delta", "params": map[string]any{"itemId": "msg_1", "delta": "All set."}})
			writeLine(map[string]any{"jsonrpc": "2.0", "method": "turn/completed", "params": map[string]any{"turn": map[string]any{"id": tid, "status": "completed"}}})
		case "thread/sample":
			appendLog(line)
			idCopy := append(json.RawMessage(nil), req.ID...)
			switch sampleMode {
			case "unsupported":
				writeLine(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"error":   map[string]any{"code": -32601, "message": "Method not found"},
				})
			case "slow":
				go func() {
					time.Sleep(300 * time.Millisecond)
					writeLine(map[string]any{
						"jsonrpc": "2.0",
						"id":      idCopy,
						"result":  map[string]any{"text": "Stale slow prediction"},
					})
				}()
			default:
				writeLine(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"result":  map[string]any{"text": "Suggested prompt: “Open a draft PR”"},
				})
			}
		}
	}
}

func TestSanitizePromptSuggestion(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "trim and collapse whitespace", in: "  Run\tgo test\n./...  ", want: "Run go test ./..."},
		{name: "straight double quotes", in: `"Run the tests"`, want: "Run the tests"},
		{name: "straight single quotes", in: `'Check git diff'`, want: "Check git diff"},
		{name: "curly double quotes", in: "\u201cOpen a PR\u201d", want: "Open a PR"},
		{name: "curly single quotes", in: "\u2018Deploy to staging\u2019", want: "Deploy to staging"},
		{name: "backticks", in: "`go test ./...`", want: "go test ./..."},
		{name: "triple backticks", in: "```git status```", want: "git status"},
		{name: "preserves internal quotes", in: `Compare "alpha" and "beta"`, want: `Compare "alpha" and "beta"`},
		{name: "strip User prefix", in: "User: Fix the flaky test", want: "Fix the flaky test"},
		{name: "strip Next prompt prefix and quotes", in: `Next prompt: "Add a regression test"`, want: "Add a regression test"},
		{name: "strip Suggested prompt prefix", in: "Suggested prompt: Refactor handler", want: "Refactor handler"},
		{name: "strip dash bullet", in: "- Commit these changes", want: "Commit these changes"},
		{name: "strip star bullet", in: "* Push the branch", want: "Push the branch"},
		{name: "drop empty", in: "   \n\t ", want: ""},
		{name: "drop empty quotes", in: `""`, want: ""},
		{name: "drop over 180 runes", in: strings.Repeat("a", 181), want: ""},
		{name: "allow exactly 180 runes", in: strings.Repeat("a", 180), want: strings.Repeat("a", 180)},
		{name: "drop delegated task", in: "Delegated task: run tests", want: ""},
		{name: "drop agent report", in: "[Agent report from worker-1] done", want: ""},
		{name: "drop crew notification", in: "[Crew notification] build failed", want: ""},
		{name: "drop captain prefix", in: "[Captain] status update", want: ""},
		{name: "drop captainreactor", in: "CaptainReactor waking thread", want: ""},
		{name: "drop none", in: "None.", want: ""},
		{name: "drop n/a", in: "N/A", want: ""},
		{name: "drop no suggestion", in: "No suggestion available", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizePromptSuggestion(tc.in); got != tc.want {
				t.Fatalf("SanitizePromptSuggestion(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestClaudePromptSuggestionsProtocol(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "claude-ctrl.jsonl")
	adapter := NewClaudeAdapter(ClaudeConfig{
		BinaryPath:        os.Args[0],
		ExtraArgs:         []string{"-test.run=TestHelperProcess", "--"},
		ProbeTimeout:      3 * time.Second,
		HeartbeatInterval: time.Hour,
		Env: map[string]string{
			"GO_WANT_HELPER_PROCESS": "1",
			"HELPER_MODE":            "claude-prompt-pred",
			"HELPER_CONTROL_LOG":     logPath,
			"CLAUDE_CONFIG_DIR":      t.TempDir(),
		},
	})
	if !adapter.Capabilities().PromptSuggestions {
		t.Fatalf("expected ClaudeAdapter.Capabilities().PromptSuggestions == true")
	}

	ctrl := NewTurnControl(context.Background())
	sess, err := adapter.StartSession(context.Background(), SessionRequest{
		ThreadID:          "thr_claude_ps",
		PromptSuggestions: true,
	}, ctrl)
	if err != nil {
		t.Fatalf("StartSession: %v", err)
	}
	defer sess.Close()
	_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

	// 1. Settled turn emits sanitized EventPromptSuggestion with the turn's RunID.
	if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_ps_1", Text: "ok_turn"}); err != nil {
		t.Fatalf("SendTurn ok_turn: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	sugEv := waitEvent(t, sess.Events(), EventPromptSuggestion, 3*time.Second)
	if sugEv.PromptSuggestion == nil || sugEv.PromptSuggestion.Text != "Run the unit tests" || sugEv.PromptSuggestion.RunID != "run_ps_1" {
		t.Fatalf("unexpected Claude prompt suggestion event: %+v", sugEv.PromptSuggestion)
	}

	// 2. Live pause sends set_prompt_suggestions_paused(paused=true) and suppresses incoming suggestions.
	psCtrl, ok := sess.(PromptSuggestionController)
	if !ok {
		t.Fatalf("expected claudeSession to implement PromptSuggestionController")
	}
	psCtrl.SetPromptSuggestionsEnabled(false)
	if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_ps_2", Text: "paused_turn"}); err != nil {
		t.Fatalf("SendTurn paused_turn: %v", err)
	}
	_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	select {
	case ev := <-sess.Events():
		if ev.Kind == EventPromptSuggestion {
			t.Fatalf("expected no EventPromptSuggestion while paused, got %+v", ev.PromptSuggestion)
		}
	case <-time.After(150 * time.Millisecond):
	}

	// 3. Re-enable sends set_prompt_suggestions_paused(paused=false); errored turns still drop suggestions.
	psCtrl.SetPromptSuggestionsEnabled(true)
	if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_ps_3", Text: "error_turn"}); err != nil {
		t.Fatalf("SendTurn error_turn: %v", err)
	}
	errDone := waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
	if errDone.TurnCompleted.Outcome != "error" {
		t.Fatalf("expected error outcome, got %+v", errDone.TurnCompleted)
	}
	select {
	case ev := <-sess.Events():
		if ev.Kind == EventPromptSuggestion {
			t.Fatalf("expected no EventPromptSuggestion after errored turn, got %+v", ev.PromptSuggestion)
		}
	case <-time.After(150 * time.Millisecond):
	}

	// Verify control_request wire frames written to Claude stdin.
	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read control log: %v", err)
	}
	logStr := string(rawLog)
	if !strings.Contains(logStr, `"subtype":"initialize"`) || !strings.Contains(logStr, `"promptSuggestions":true`) {
		t.Fatalf("expected initialize control_request with promptSuggestions:true, got:\n%s", logStr)
	}
	if !strings.Contains(logStr, `"subtype":"set_prompt_suggestions_paused"`) || !strings.Contains(logStr, `"paused":true`) || !strings.Contains(logStr, `"paused":false`) {
		t.Fatalf("expected set_prompt_suggestions_paused true & false control_requests, got:\n%s", logStr)
	}
}

func TestCodexPromptSuggestionsThreadSample(t *testing.T) {
	makeAdapter := func(t *testing.T, logPath, sampleMode string) *CodexAdapter {
		t.Helper()
		return NewCodexAdapter(CodexConfig{
			BinaryPath:        os.Args[0],
			ExtraArgs:         []string{"-test.run=TestHelperProcess", "--"},
			ProbeTimeout:      3 * time.Second,
			HeartbeatInterval: time.Hour,
			Env: map[string]string{
				"GO_WANT_HELPER_PROCESS": "1",
				"HELPER_MODE":            "codex-prompt-pred",
				"HELPER_SAMPLE_LOG":      logPath,
				"HELPER_SAMPLE_MODE":     sampleMode,
				"CODEX_HOME":             t.TempDir(),
			},
		})
	}

	t.Run("standard thread", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "codex-sample.jsonl")
		adapter := makeAdapter(t, logPath, "")
		if !adapter.Capabilities().PromptSuggestions {
			t.Fatalf("expected CodexAdapter.Capabilities().PromptSuggestions == true")
		}
		sess, err := adapter.StartSession(context.Background(), SessionRequest{
			ThreadID:          "thr_codex_ps",
			PromptSuggestions: true,
			IsCaptain:         false,
		}, NewTurnControl(context.Background()))
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		defer sess.Close()
		_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

		if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_cx_1", Text: "implement feature"}); err != nil {
			t.Fatalf("SendTurn: %v", err)
		}
		_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
		sugEv := waitEvent(t, sess.Events(), EventPromptSuggestion, 3*time.Second)
		if sugEv.PromptSuggestion == nil || sugEv.PromptSuggestion.Text != "Open a draft PR" || sugEv.PromptSuggestion.RunID != "run_cx_1" {
			t.Fatalf("unexpected Codex prompt suggestion: %+v", sugEv.PromptSuggestion)
		}

		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read sample log: %v", err)
		}
		var frame struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &frame); err != nil {
			t.Fatalf("unmarshal sample frame: %v", err)
		}
		if frame.Method != "thread/sample" ||
			frame.Params["threadId"] != "codex_thr_ps" ||
			frame.Params["expectedTurnId"] != "codex_turn_1" ||
			frame.Params["effort"] != "low" ||
			frame.Params["prompt"] != PromptSuggestionUserPrompt {
			t.Fatalf("unexpected thread/sample params: %+v", frame)
		}
	})

	t.Run("captain uses captain prompt", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "codex-captain-sample.jsonl")
		adapter := makeAdapter(t, logPath, "")
		sess, err := adapter.StartSession(context.Background(), SessionRequest{
			ThreadID:          "cap_codex_ps",
			PromptSuggestions: true,
			IsCaptain:         true,
		}, NewTurnControl(context.Background()))
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		defer sess.Close()
		_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

		if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_cap_1", Text: "status"}); err != nil {
			t.Fatalf("SendTurn: %v", err)
		}
		_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
		_ = waitEvent(t, sess.Events(), EventPromptSuggestion, 3*time.Second)

		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("read sample log: %v", err)
		}
		var frame struct {
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &frame); err != nil {
			t.Fatalf("unmarshal sample frame: %v", err)
		}
		if frame.Params["prompt"] != PromptSuggestionCaptainPrompt {
			t.Fatalf("expected PromptSuggestionCaptainPrompt, got %q", frame.Params["prompt"])
		}
	})

	t.Run("cancel in-flight sample on next turn", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "codex-slow-sample.jsonl")
		adapter := makeAdapter(t, logPath, "slow")
		sess, err := adapter.StartSession(context.Background(), SessionRequest{
			ThreadID:          "thr_codex_cancel",
			PromptSuggestions: true,
		}, NewTurnControl(context.Background()))
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		defer sess.Close()
		_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

		if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_1", Text: "turn 1"}); err != nil {
			t.Fatalf("SendTurn 1: %v", err)
		}
		_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

		// Immediately disable and start turn 2 while turn 1's slow sample is in flight.
		sess.(PromptSuggestionController).SetPromptSuggestionsEnabled(false)
		if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_2", Text: "turn 2"}); err != nil {
			t.Fatalf("SendTurn 2: %v", err)
		}
		_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

		deadline := time.After(450 * time.Millisecond)
		for {
			select {
			case ev := <-sess.Events():
				if ev.Kind == EventPromptSuggestion {
					t.Fatalf("expected stale sample to be canceled, got %+v", ev.PromptSuggestion)
				}
			case <-deadline:
				return
			}
		}
	})

	t.Run("unsupported thread/sample fails silently", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "codex-unsupported.jsonl")
		adapter := makeAdapter(t, logPath, "unsupported")
		sess, err := adapter.StartSession(context.Background(), SessionRequest{
			ThreadID:          "thr_codex_old",
			PromptSuggestions: true,
		}, NewTurnControl(context.Background()))
		if err != nil {
			t.Fatalf("StartSession: %v", err)
		}
		defer sess.Close()
		_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

		if err := sess.SendTurn(context.Background(), TurnInput{RunID: "run_old_1", Text: "hello"}); err != nil {
			t.Fatalf("SendTurn: %v", err)
		}
		_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)

		select {
		case ev := <-sess.Events():
			if ev.Kind == EventError || ev.Kind == EventPromptSuggestion {
				t.Fatalf("expected silent drop on unsupported thread/sample, got %+v", ev)
			}
		case <-time.After(150 * time.Millisecond):
		}
	})
}

func writeSteerTestPNG(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "steer.png")
	if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// waitTextDeltaContaining returns the first text delta containing marker.
func waitTextDeltaContaining(t *testing.T, ch <-chan AgentEvent, marker string) string {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("events closed waiting for delta %q", marker)
			}
			if ev.Kind == EventTextDelta && strings.Contains(ev.TextDelta.Delta, marker) {
				return ev.TextDelta.Delta
			}
		case <-deadline:
			t.Fatalf("timed out waiting for delta %q", marker)
		}
	}
}

func TestClaudeAdapterSteerCarriesImages(t *testing.T) {
	for _, tc := range []struct{ name, text string }{{"text", "see screenshot"}, {"image only", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			imgPath := writeSteerTestPNG(t)
			ctrl := NewTurnControl(context.Background())
			sess, err := helperClaudeAdapter(t).StartSession(context.Background(), SessionRequest{ThreadID: "thr_steer_img", RunID: "run_steer_img"}, ctrl)
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}
			defer sess.Close()
			_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

			if err := sess.SendTurn(context.Background(), TurnInput{Text: "steerable_turn"}); err != nil {
				t.Fatalf("SendTurn: %v", err)
			}
			_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
			if err := sess.Steer(context.Background(), "steer_img", tc.text, []TurnAttachment{
				{ID: "a1", Filename: "steer.png", MimeType: "image/png", Path: imgPath},
			}); err != nil {
				t.Fatalf("Steer: %v", err)
			}

			delta := waitTextDeltaContaining(t, sess.Events(), "steer_content:")
			var blocks []struct {
				Type   string `json:"type"`
				Text   string `json:"text"`
				Source struct {
					Type      string `json:"type"`
					MediaType string `json:"media_type"`
					Data      string `json:"data"`
				} `json:"source"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(delta, "steer_content:")), &blocks); err != nil {
				t.Fatalf("unmarshal steer content: %v (raw=%q)", err, delta)
			}
			if tc.text != "" {
				if len(blocks) != 2 || blocks[0].Type != "text" || blocks[0].Text != tc.text {
					t.Fatalf("unexpected steer content blocks: %+v", blocks)
				}
				blocks = blocks[1:]
			}
			if len(blocks) != 1 {
				t.Fatalf("expected exactly one image block, got %+v", blocks)
			}
			if blocks[0].Type != "image" || blocks[0].Source.Type != "base64" || blocks[0].Source.MediaType != "image/png" || blocks[0].Source.Data == "" {
				t.Fatalf("expected inline base64 image block, got %+v", blocks[0])
			}
			_ = waitEvent(t, sess.Events(), EventTurnCompleted, 3*time.Second)
		})
	}
}

func TestCodexAdapterSteerCarriesImages(t *testing.T) {
	for _, tc := range []struct{ name, text string }{{"text", "see screenshot"}, {"image only", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			imgPath := writeSteerTestPNG(t)
			ctrl := NewTurnControl(context.Background())
			sess, err := helperCodexAdapter(t, "").StartSession(context.Background(), SessionRequest{ThreadID: "thr_codex_steer_img", RunID: "run_codex_steer_img"}, ctrl)
			if err != nil {
				t.Fatalf("StartSession: %v", err)
			}
			defer sess.Close()
			_ = waitEvent(t, sess.Events(), EventSessionStarted, 3*time.Second)

			if err := sess.SendTurn(context.Background(), TurnInput{Text: "steerable_turn"}); err != nil {
				t.Fatalf("SendTurn: %v", err)
			}
			_ = waitEvent(t, sess.Events(), EventTextDelta, 3*time.Second)
			if err := sess.Steer(context.Background(), "st_codex_img", tc.text, []TurnAttachment{
				{ID: "a1", Filename: "steer.png", MimeType: "image/png", Path: imgPath},
			}); err != nil {
				t.Fatalf("Steer: %v", err)
			}

			delta := waitTextDeltaContaining(t, sess.Events(), "|steer_input:")
			var inputs []map[string]any
			if err := json.Unmarshal([]byte(delta[strings.Index(delta, "|steer_input:")+len("|steer_input:"):]), &inputs); err != nil {
				t.Fatalf("unmarshal steer input: %v (raw=%q)", err, delta)
			}
			if tc.text != "" {
				if len(inputs) != 2 || inputs[0]["type"] != "text" || inputs[0]["text"] != tc.text {
					t.Fatalf("unexpected steer inputs: %+v", inputs)
				}
				inputs = inputs[1:]
			}
			if len(inputs) != 1 || inputs[0]["type"] != "localImage" || inputs[0]["path"] != imgPath {
				t.Fatalf("expected a single localImage steer input for %s, got %+v", imgPath, inputs)
			}
		})
	}
}

func TestBuildCommandEnvScrubsDaemonTokens(t *testing.T) {
	t.Setenv("NOVA_REMOTE_TOKEN", "dummy-remote-val")
	t.Setenv("NOVA_HUB_TOKEN", "dummy-hub-val")
	t.Setenv("NOVA_SKIP_SHELL_PATH", "1")
	t.Setenv("NOVA_TEST_KEEP", "keep-val")

	env := buildCommandEnv(map[string]string{"NOVA_AGENT_TOKEN": "scoped-agent-tok"})
	got := make(map[string]string, len(env))
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			got[k] = v
		}
	}
	for _, blocked := range []string{"NOVA_REMOTE_TOKEN", "NOVA_HUB_TOKEN"} {
		if _, present := got[blocked]; present {
			t.Fatalf("expected %s to be scrubbed from buildCommandEnv", blocked)
		}
	}
	if got["PATH"] == "" {
		t.Fatalf("expected PATH to remain in buildCommandEnv")
	}
	if got["NOVA_TEST_KEEP"] != "keep-val" {
		t.Fatalf("expected NOVA_TEST_KEEP=keep-val, got %q", got["NOVA_TEST_KEEP"])
	}
	if got["NOVA_AGENT_TOKEN"] != "scoped-agent-tok" {
		t.Fatalf("expected explicit layer NOVA_AGENT_TOKEN to be preserved, got %q", got["NOVA_AGENT_TOKEN"])
	}
}

func TestCodexStopsOneBackgroundTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, err := helperCodexAdapter(t, "codex").StartSession(ctx, SessionRequest{ThreadID: "local"}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SendTurn(ctx, TurnInput{Text: "background"}); err != nil {
		t.Fatal(err)
	}
	work := waitEvent(t, s.Events(), EventBackgroundWork, 5*time.Second).BackgroundWork
	if len(work) != 2 || work[0].Name != "make test" || work[1].Name != "npm run dev" || work[1].StopID == "" {
		t.Fatalf("got terminals %+v", work)
	}
	stop := s.(BackgroundStopper).StopBackground
	if err := stop(ctx, work[1].StopID); err != nil {
		t.Fatal(err)
	}
	left := waitEvent(t, s.Events(), EventBackgroundWork, 5*time.Second).BackgroundWork
	if len(left) != 1 || left[0] != work[0] {
		t.Fatalf("after stopping the server: %+v", left)
	}
	if err := stop(ctx, work[1].StopID); err != nil {
		t.Fatalf("already ended: %v", err)
	}
	if err := stop(ctx, work[0].StopID); err == nil {
		t.Fatal("the agent refused to stop the tests")
	}
}

func TestCodexRetriesAndRechecksBackgroundTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s, err := helperCodexAdapter(t, "codex").StartSession(ctx, SessionRequest{ThreadID: "local"}, NewTurnControl(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SendTurn(ctx, TurnInput{Text: "reuse terminal"}); err != nil {
		t.Fatal(err)
	}
	// The first list failed before any terminals were known. The agent
	// reuses process 42 with a new item ID just after answering the retry.
	first := waitEvent(t, s.Events(), EventBackgroundWork, 5*time.Second).BackgroundWork
	if len(first) != 2 || first[1].StopID == "" {
		t.Fatalf("after retry: %+v", first)
	}
	if err := s.(BackgroundStopper).StopBackground(ctx, first[1].StopID); err != nil {
		t.Fatal(err)
	}
	next := waitEvent(t, s.Events(), EventBackgroundWork, 5*time.Second).BackgroundWork
	if len(next) != 2 || next[0] != first[0] || next[1].StopID == first[1].StopID || next[1].Name != first[1].Name {
		t.Fatalf("old stop affected the replacement: %+v -> %+v", first, next)
	}
}
