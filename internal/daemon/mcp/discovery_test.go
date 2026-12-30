package mcp_test

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

func TestMCP_DeferredDiscovery_EagerSetsEnvAndAutoDetect(t *testing.T) {
	wantCore := []string{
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
	wantCrew := []string{
		"tool_search",
		"tool_call",
		"todos_set",
		"clarify_questions",
		"message_agent",
		"thread_get",
		"reply_actions",
		"request_credentials",
		"thread_read_item",
		"show_visual",
		"html_preview",
		"html_render",
		"show_image",
	}
	wantCaptain := []string{
		"tool_search",
		"tool_call",
		"todos_get",
		"todos_set",
		"crew_list",
		"crew_spawn",
		"crew_read",
		"crew_wait",
		"clarify_questions",
		"message_agent",
		"captain_status",
		"thread_get",
		"reply_actions",
		"request_credentials",
		"thread_read_item",
		"show_visual",
		"html_preview",
		"html_render",
		"show_image",
	}

	listNames := func(t *testing.T, h *mcpHarness) []string {
		t.Helper()
		resp := h.call("tools/list", nil)
		if resp.Error != nil {
			t.Fatalf("tools/list error: %+v", resp.Error)
		}
		var out struct {
			Tools []mcp.ToolDefinition `json:"tools"`
		}
		if err := json.Unmarshal(resp.Result, &out); err != nil {
			t.Fatalf("decode tools/list: %v", err)
		}
		names := make([]string, 0, len(out.Tools))
		for _, tool := range out.Tools {
			names = append(names, tool.Name)
		}
		return names
	}

	t.Run("default_deferred_core_set", func(t *testing.T) {
		h := newServerHarness(t, mcp.Config{ThreadID: "thr_1", ProjectID: "proj_1"})
		got := listNames(t, h)
		if !reflect.DeepEqual(got, wantCore) {
			t.Fatalf("default tools/list = %v, want %v", got, wantCore)
		}
	})

	t.Run("captain_config_eager_set", func(t *testing.T) {
		h := newServerHarness(t, mcp.Config{
			ThreadID:   "thr_cap",
			ProjectID:  "proj_1",
			ThreadKind: protocol.ThreadKindCaptain,
		})
		got := listNames(t, h)
		if !reflect.DeepEqual(got, wantCaptain) {
			t.Fatalf("captain tools/list = %v, want %v", got, wantCaptain)
		}
	})

	t.Run("subagent_config_eager_set", func(t *testing.T) {
		h := newServerHarness(t, mcp.Config{
			ThreadID:   "thr_sub",
			ProjectID:  "proj_1",
			ThreadKind: protocol.ThreadKindSubagent,
		})
		got := listNames(t, h)
		if !reflect.DeepEqual(got, wantCrew) {
			t.Fatalf("subagent tools/list = %v, want %v", got, wantCrew)
		}
	})

	t.Run("env_NOVA_THREAD_KIND_captain", func(t *testing.T) {
		t.Setenv("NOVA_THREAD_KIND", "captain")
		h := newServerHarness(t, mcp.Config{ThreadID: "thr_env_cap", ProjectID: "proj_1"})
		got := listNames(t, h)
		if !reflect.DeepEqual(got, wantCaptain) {
			t.Fatalf("NOVA_THREAD_KIND=captain tools/list = %v, want %v", got, wantCaptain)
		}
	})

	t.Run("env_NOVA_MCP_EXPOSE_ALL", func(t *testing.T) {
		t.Setenv("NOVA_MCP_EXPOSE_ALL", "true")
		h := newServerHarness(t, mcp.Config{ThreadID: "thr_env_all", ProjectID: "proj_1"})
		got := listNames(t, h)
		if len(got) != 76 {
			t.Fatalf("NOVA_MCP_EXPOSE_ALL=true tools/list count = %d, want 76", len(got))
		}
		for _, name := range got {
			if strings.HasPrefix(name, "nova_") {
				t.Fatalf("unexpected redundant nova_ prefix on tool %q", name)
			}
		}
		if _, rpc := h.callTool("nova_memory_save", map[string]any{}); rpc.Error == nil {
			t.Fatalf("expected legacy nova_memory_save tool call to fail with unknown tool error")
		}
	})

	t.Run("live_daemon_autodetects_captain_and_direct_deferred_call_works", func(t *testing.T) {
		ctx := context.Background()
		srv, dataDir := startTestDaemon(t)
		fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
		agentClient := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

		proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
			Name:     "Discovery Project",
			Code:     "DISC",
			RootPath: t.TempDir(),
		})
		if err != nil {
			t.Fatalf("ProjectCreate: %v", err)
		}
		capThread := captaintest.OnHub(t, srv.Store(), protocol.CaptainCreateParams{
			Title:     "Auto-Detected Captain",
			ProjectID: proj.ID,
		})
		normalThread, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
			Title:     "Normal Worker Thread",
			ProjectID: proj.ID,
			Kind:      protocol.ThreadKindThread,
		})
		if err != nil {
			t.Fatalf("ThreadCreate: %v", err)
		}
		crewThread, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
			Title:     "Crew Worker Thread",
			ProjectID: proj.ID,
			Kind:      protocol.ThreadKindThread,
			CaptainID: capThread.ID,
		})
		if err != nil {
			t.Fatalf("ThreadCreate crew: %v", err)
		}

		// Captain thread with empty Config.ThreadKind auto-detects Captain via ThreadGet.
		capH := newServerHarness(t, mcp.Config{
			DataDir:   dataDir,
			ThreadID:  capThread.ID,
			ProjectID: proj.ID,
			Client:    agentClient,
		})
		if got := listNames(t, capH); !reflect.DeepEqual(got, wantCaptain) {
			t.Fatalf("live captain auto-detected tools/list = %v, want %v", got, wantCaptain)
		}

		// Crew thread auto-detects CaptainID via ThreadGet and exposes message_agent eagerly.
		crewH := newServerHarness(t, mcp.Config{
			DataDir:   dataDir,
			ThreadID:  crewThread.ID,
			ProjectID: proj.ID,
			Client:    agentClient,
		})
		if got := listNames(t, crewH); !reflect.DeepEqual(got, wantCrew) {
			t.Fatalf("live crew auto-detected tools/list = %v, want %v", got, wantCrew)
		}

		// Normal thread exposes only the 7 core tools, yet direct tools/call on a deferred tool still works!
		normH := newServerHarness(t, mcp.Config{
			DataDir:   dataDir,
			ThreadID:  normalThread.ID,
			ProjectID: proj.ID,
			Client:    agentClient,
		})
		if got := listNames(t, normH); !reflect.DeepEqual(got, wantCore) {
			t.Fatalf("live normal thread tools/list = %v, want %v", got, wantCore)
		}

		// Direct tools/call on deferred tool memory_list works in deferred mode.
		res, rpc := normH.callTool("memory_list", map[string]any{})
		if rpc.Error != nil {
			t.Fatalf("direct tools/call(memory_list) RPC error: %+v", rpc.Error)
		}
		memList := decodeToolJSON[protocol.MemoryListResult](t, res)
		if len(memList.Topics) != 0 {
			t.Fatalf("expected 0 memory topics initially, got %d", len(memList.Topics))
		}
	})
}

func TestMCP_ToolSearch_CategoriesRankingPaginationAndBudget(t *testing.T) {
	type searchEntry struct {
		Name                   string          `json:"name"`
		Description            string          `json:"description"`
		Categories             []string        `json:"categories"`
		Deferred               bool            `json:"deferred"`
		InputSchema            json.RawMessage `json:"inputSchema"`
		SchemaOmittedForBudget bool            `json:"schemaOmittedForBudget"`
	}
	type searchResp struct {
		Query               string        `json:"query"`
		Category            string        `json:"category"`
		TotalMatches        int           `json:"totalMatches"`
		Offset              int           `json:"offset"`
		Returned            int           `json:"returned"`
		HasMore             bool          `json:"hasMore"`
		NextOffset          int           `json:"nextOffset"`
		MaxChars            int           `json:"maxChars"`
		BudgetTruncated     bool          `json:"budgetTruncated"`
		AvailableCategories []string      `json:"availableCategories"`
		Tools               []searchEntry `json:"tools"`
	}

	h := newServerHarness(t, mcp.Config{ThreadID: "thr_search", ProjectID: "proj_search"})

	// 1. Every required category must match at least one tool.
	requiredCategories := []string{
		"captain", "crew", "subagent", "drive", "memory", "issues",
		"pulls", "automations", "sandbox", "hosts", "skills", "mcp",
		"git", "threads", "secrets", "visuals",
	}
	for _, cat := range requiredCategories {
		res, rpc := h.callTool("tool_search", map[string]any{
			"category":       cat,
			"include_schema": false,
			"limit":          50,
		})
		if rpc.Error != nil {
			t.Fatalf("tool_search(category=%s) RPC error: %+v", cat, rpc.Error)
		}
		got := decodeToolJSON[searchResp](t, res)
		if got.TotalMatches == 0 || len(got.Tools) == 0 {
			t.Errorf("category %q returned 0 tools; expected at least 1", cat)
		}
		for _, entry := range got.Tools {
			if len(entry.InputSchema) != 0 {
				t.Errorf("include_schema=false still included schema for %s", entry.Name)
			}
		}
	}

	// 2. Category alias normalization ("pr" -> "pulls", "credentials" -> "secrets", "html" -> "visuals").
	prRes, _ := h.callTool("tool_search", map[string]any{"category": "pr", "include_schema": false})
	prGot := decodeToolJSON[searchResp](t, prRes)
	if prGot.Category != "pulls" || prGot.TotalMatches < 5 {
		t.Fatalf("category alias 'pr' -> %+v, want category=pulls and >=5 matches", prGot)
	}

	// 3. Keyword search ranks exact name match first and returns valid Gemini-compliant inputSchema.
	exactRes, _ := h.callTool("tool_search", map[string]any{"query": "issue_create"})
	exactGot := decodeToolJSON[searchResp](t, exactRes)
	if exactGot.TotalMatches == 0 || exactGot.Tools[0].Name != "issue_create" {
		t.Fatalf("exact query returned %+v, want issue_create first", exactGot.Tools)
	}
	if !exactGot.Tools[0].Deferred {
		t.Fatalf("expected issue_create to be marked deferred=true")
	}
	var parsedSchema any
	if err := json.Unmarshal(exactGot.Tools[0].InputSchema, &parsedSchema); err != nil {
		t.Fatalf("unmarshal searched inputSchema: %v", err)
	}
	validateGeminiSchema(t, "searched.issue_create.parameters", parsedSchema, true)

	// 4. Multi-word query matches description + name tokens.
	mwRes, _ := h.callTool("tool_search", map[string]any{"query": "memory save"})
	mwGot := decodeToolJSON[searchResp](t, mwRes)
	if mwGot.TotalMatches == 0 || mwGot.Tools[0].Name != "memory_save" {
		t.Fatalf("multi-word query 'memory save' returned %+v, want memory_save first", mwGot.Tools)
	}

	// 5. deferred_only differs between normal thread (64 deferred) and Captain thread (57 deferred).
	normDefRes, _ := h.callTool("tool_search", map[string]any{
		"deferred_only":  true,
		"include_schema": false,
		"limit":          50,
		"max_chars":      24000,
	})
	normDef := decodeToolJSON[searchResp](t, normDefRes)
	if normDef.TotalMatches != 64 {
		t.Fatalf("normal thread deferred count = %d, want 64", normDef.TotalMatches)
	}

	capH := newServerHarness(t, mcp.Config{
		ThreadID:   "thr_cap_search",
		ProjectID:  "proj_search",
		ThreadKind: protocol.ThreadKindCaptain,
	})
	capDefRes, _ := capH.callTool("tool_search", map[string]any{
		"deferred_only":  true,
		"include_schema": false,
		"limit":          50,
		"max_chars":      24000,
	})
	capDef := decodeToolJSON[searchResp](t, capDefRes)
	if capDef.TotalMatches != 57 {
		t.Fatalf("captain thread deferred count = %d, want 57", capDef.TotalMatches)
	}

	// 6. Pagination with tight max_chars budget traverses full catalog cleanly with no duplicates.
	seen := make(map[string]bool)
	offset := 0
	pages := 0
	for {
		pages++
		if pages > 76 {
			t.Fatalf("pagination did not terminate after 76 pages (seen=%d)", len(seen))
		}
		res, rpc := h.callTool("tool_search", map[string]any{
			"offset":    offset,
			"limit":     10,
			"max_chars": 2000,
		})
		if rpc.Error != nil {
			t.Fatalf("page %d RPC error: %+v", pages, rpc.Error)
		}
		rawText := res.Content[0].Text
		if runeLen := utf8.RuneCountInString(rawText); runeLen > 2000 {
			t.Fatalf("page %d response len = %d runes, exceeded max_chars=2000", pages, runeLen)
		}
		page := decodeToolJSON[searchResp](t, res)
		if page.Returned == 0 {
			t.Fatalf("page %d returned 0 tools before end (offset=%d, total=%d)", pages, offset, page.TotalMatches)
		}
		for _, entry := range page.Tools {
			if seen[entry.Name] {
				t.Fatalf("duplicate tool %q during pagination", entry.Name)
			}
			seen[entry.Name] = true
		}
		if !page.HasMore {
			break
		}
		if page.NextOffset <= offset {
			t.Fatalf("nextOffset %d did not advance past offset %d", page.NextOffset, offset)
		}
		offset = page.NextOffset
	}
	if len(seen) != 76 {
		t.Fatalf("paginated search visited %d unique tools, want 76", len(seen))
	}

	// 7. Tiny max_chars=512 on a large schema tool still makes forward progress with schemaOmittedForBudget.
	tinyRes, _ := h.callTool("tool_search", map[string]any{
		"query":     "clarify_questions",
		"max_chars": 512,
	})
	tiny := decodeToolJSON[searchResp](t, tinyRes)
	if tiny.Returned != 1 || !tiny.BudgetTruncated || !tiny.Tools[0].SchemaOmittedForBudget {
		t.Fatalf("tiny budget response = %+v, want 1 tool with budgetTruncated + schemaOmittedForBudget", tiny)
	}

	// 8. Validation errors return JSONRPCInvalidParams.
	for _, badArgs := range []map[string]any{
		{"offset": -1},
		{"limit": 0},
		{"limit": 100},
		{"max_chars": 100},
		{"max_chars": 99999},
	} {
		_, rpc := h.callTool("tool_search", badArgs)
		if rpc.Error == nil || rpc.Error.Code != mcp.JSONRPCInvalidParams {
			t.Fatalf("expected invalid params for %+v, got %+v", badArgs, rpc.Error)
		}
	}
}

func TestMCP_ToolCall_DispatchArgumentsModesAndTruncation(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentClient := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "ToolCall Project",
		Code:     "TCAL",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:     "ToolCall Thread",
		ProjectID: proj.ID,
		Kind:      protocol.ThreadKindThread,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	h := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  th.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	})

	type callResp struct {
		Tool            string          `json:"tool"`
		Result          json.RawMessage `json:"result"`
		Truncated       bool            `json:"truncated"`
		TotalChars      int             `json:"totalChars"`
		ReturnedChars   int             `json:"returnedChars"`
		MaxOutputChars  int             `json:"maxOutputChars"`
		TruncatedResult string          `json:"truncatedResult"`
		Hint            string          `json:"hint"`
	}

	// 1. Invoke deferred memory_save via `arguments` JSON object.
	largeBody := strings.Repeat("日本語テスト🚀-alpha-beta-gamma-", 180)
	saveRes, rpc := h.callTool("tool_call", map[string]any{
		"name": "memory_save",
		"arguments": map[string]any{
			"title": "Large Memory Note",
			"body":  largeBody,
		},
	})
	if rpc.Error != nil {
		t.Fatalf("tool_call(memory_save) RPC error: %+v", rpc.Error)
	}
	saveOut := decodeToolJSON[callResp](t, saveRes)
	if saveOut.Tool != "memory_save" || saveOut.Truncated {
		t.Fatalf("unexpected saveOut: %+v", saveOut)
	}
	var savedMem protocol.MemoryTopic
	if err := json.Unmarshal(saveOut.Result, &savedMem); err != nil {
		t.Fatalf("unmarshal savedMem: %v", err)
	}
	if savedMem.ID == "" {
		t.Fatalf("expected non-empty memory ID, got %+v", savedMem)
	}

	// 2. Invoke deferred memory_list via `arguments_json` string (Gemini-safe mode).
	listRes, rpc := h.callTool("tool_call", map[string]any{
		"name":           "memory_list",
		"arguments_json": `{"query":"Large Memory"}`,
	})
	if rpc.Error != nil {
		t.Fatalf("tool_call(memory_list via arguments_json) RPC error: %+v", rpc.Error)
	}
	listOut := decodeToolJSON[callResp](t, listRes)
	var memList protocol.MemoryListResult
	if err := json.Unmarshal(listOut.Result, &memList); err != nil {
		t.Fatalf("unmarshal memList: %v", err)
	}
	if len(memList.Topics) != 1 || memList.Topics[0].ID != savedMem.ID {
		t.Fatalf("expected saved memory in memory_list, got %+v", memList.Topics)
	}

	// 3. Invoke deferred todos_get with omitted arguments.
	todosRes, rpc := h.callTool("tool_call", map[string]any{
		"name": "todos_get",
	})
	if rpc.Error != nil {
		t.Fatalf("tool_call(todos_get) RPC error: %+v", rpc.Error)
	}
	todosOut := decodeToolJSON[callResp](t, todosRes)
	if todosOut.Tool != "todos_get" || todosOut.Truncated {
		t.Fatalf("unexpected todosOut: %+v", todosOut)
	}

	// 4. Oversized output truncation preserves valid UTF-8, sets truncated=true, and returns an actionable hint.
	getRes, rpc := h.callTool("tool_call", map[string]any{
		"name":             "memory_get",
		"arguments":        map[string]any{"id": savedMem.ID},
		"max_output_chars": 600,
	})
	if rpc.Error != nil {
		t.Fatalf("tool_call(memory_get truncated) RPC error: %+v", rpc.Error)
	}
	getOut := decodeToolJSON[callResp](t, getRes)
	if !getOut.Truncated {
		t.Fatalf("expected truncated=true for large memory with max_output_chars=600, got %+v", getOut)
	}
	if getOut.TotalChars <= 600 || getOut.ReturnedChars <= 0 || getOut.ReturnedChars >= getOut.TotalChars {
		t.Fatalf("unexpected truncation counts: total=%d returned=%d", getOut.TotalChars, getOut.ReturnedChars)
	}
	if !utf8.ValidString(getOut.TruncatedResult) {
		t.Fatalf("truncatedResult is not valid UTF-8")
	}
	if strings.TrimSpace(getOut.Hint) == "" {
		t.Fatalf("expected non-empty truncation hint")
	}

	// 5. Validation & safety errors.
	for _, bad := range []map[string]any{
		{},
		{"name": "tool_call"},
		{"name": "nova_does_not_exist"},
		{"name": "memory_list", "arguments": map[string]any{"query": "a"}, "arguments_json": `{"query":"b"}`},
		{"name": "memory_list", "arguments_json": `["not","an","object"]`},
		{"name": "memory_list", "max_output_chars": 100},
	} {
		_, errRPC := h.callTool("tool_call", bad)
		if errRPC.Error == nil || errRPC.Error.Code != mcp.JSONRPCInvalidParams {
			t.Fatalf("expected JSONRPCInvalidParams for %+v, got %+v", bad, errRPC.Error)
		}
	}
}

func TestMCP_ThreadReadItem_MessagesTurnItemsAndRunePagination(t *testing.T) {
	ctx := context.Background()
	srv, dataDir := startTestDaemon(t)
	fullClient := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agentClient := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)

	proj, err := fullClient.ProjectCreate(ctx, protocol.ProjectCreateParams{
		Name:     "ItemReader Project",
		Code:     "READ",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("ProjectCreate: %v", err)
	}
	th, err := fullClient.ThreadCreate(ctx, protocol.ThreadCreateParams{
		Title:     "Handoff Thread",
		ProjectID: proj.ID,
		Kind:      protocol.ThreadKindThread,
	})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}

	// Seed a long multi-byte UTF-8 assistant message (ASCII + CJK + emojis) and a TurnItem.
	longText := strings.Repeat("Chunk-🚀-日本語-handoff-context-", 45) // > 1300 runes
	msg, err := srv.Store().CreateMessage(ctx, protocol.Message{
		ID:       "msg_handoff_long",
		ThreadID: th.ID,
		Role:     protocol.RoleAssistant,
		Status:   "complete",
		Text:     longText,
		ModelID:  "claude-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}

	turnItem, err := srv.Store().UpsertTurnItem(ctx, protocol.TurnItem{
		ID:            "ti_cmd_build",
		ThreadID:      th.ID,
		RunID:         "run_1",
		MessageID:     msg.ID,
		Kind:          protocol.TurnItemCommand,
		Phase:         protocol.TurnPhaseDone,
		ToolCallID:    "call_bash_42",
		ToolName:      "bash",
		Title:         "go test ./...",
		InputSummary:  "go test ./internal/daemon/mcp/...",
		OutputPreview: "ok glitched-nova/internal/daemon/mcp 1.23s\nALL PASSED 🎉",
	})
	if err != nil {
		t.Fatalf("UpsertTurnItem: %v", err)
	}

	h := newServerHarness(t, mcp.Config{
		DataDir:   dataDir,
		ThreadID:  th.ID,
		ProjectID: proj.ID,
		Client:    agentClient,
	})

	type readResp struct {
		ItemID        string `json:"itemId"`
		Kind          string `json:"kind"`
		Role          string `json:"role"`
		Title         string `json:"title"`
		TotalChars    int    `json:"totalChars"`
		TextOffset    int    `json:"textOffset"`
		ReturnedChars int    `json:"returnedChars"`
		HasMore       bool   `json:"hasMore"`
		NextOffset    int    `json:"nextOffset"`
		Text          string `json:"text"`
	}

	// 1. Paginate the full multi-byte message in 256-rune pages and verify exact reconstruction.
	wantTotalRunes := utf8.RuneCountInString(longText)
	var reconstructed strings.Builder
	offset := 0
	pageCount := 0
	for {
		pageCount++
		if pageCount > 20 {
			t.Fatalf("too many pages reading message")
		}
		res, rpc := h.callTool("thread_read_item", map[string]any{
			"item_id":     msg.ID,
			"text_offset": offset,
			"max_chars":   256,
		})
		if rpc.Error != nil {
			t.Fatalf("page %d RPC error: %+v", pageCount, rpc.Error)
		}
		page := decodeToolJSON[readResp](t, res)
		if page.ItemID != msg.ID || page.Kind != "message" || page.Role != "assistant" {
			t.Fatalf("unexpected metadata on page %d: %+v", pageCount, page)
		}
		if page.TotalChars != wantTotalRunes {
			t.Fatalf("totalChars = %d, want %d", page.TotalChars, wantTotalRunes)
		}
		if page.TextOffset != offset {
			t.Fatalf("textOffset = %d, want %d", page.TextOffset, offset)
		}
		if !utf8.ValidString(page.Text) {
			t.Fatalf("page %d text is not valid UTF-8", pageCount)
		}
		if gotRunes := utf8.RuneCountInString(page.Text); gotRunes != page.ReturnedChars {
			t.Fatalf("page %d rune count = %d, returnedChars = %d", pageCount, gotRunes, page.ReturnedChars)
		}
		reconstructed.WriteString(page.Text)
		if !page.HasMore {
			if page.NextOffset != wantTotalRunes {
				t.Fatalf("final nextOffset = %d, want %d", page.NextOffset, wantTotalRunes)
			}
			break
		}
		if page.NextOffset != offset+page.ReturnedChars {
			t.Fatalf("nextOffset = %d, want %d", page.NextOffset, offset+page.ReturnedChars)
		}
		offset = page.NextOffset
	}
	if reconstructed.String() != longText {
		t.Fatalf("reconstructed message text did not match original")
	}
	if pageCount < 4 {
		t.Fatalf("expected >=4 pages for %d-rune text at 256/page, got %d", wantTotalRunes, pageCount)
	}

	// 2. Offset past EOF returns empty text cleanly with hasMore=false.
	eofRes, _ := h.callTool("thread_read_item", map[string]any{
		"itemId":     msg.ID,
		"textOffset": wantTotalRunes + 50,
		"maxChars":   256,
	})
	eofOut := decodeToolJSON[readResp](t, eofRes)
	if eofOut.Text != "" || eofOut.ReturnedChars != 0 || eofOut.HasMore || eofOut.NextOffset != wantTotalRunes {
		t.Fatalf("unexpected EOF response: %+v", eofOut)
	}

	// 3. Read TurnItem by itemId AND by toolCallId.
	for _, lookupID := range []string{turnItem.ID, turnItem.ToolCallID} {
		tiRes, rpc := h.callTool("thread_read_item", map[string]any{
			"item_id": lookupID,
		})
		if rpc.Error != nil {
			t.Fatalf("read turnItem(%s) RPC error: %+v", lookupID, rpc.Error)
		}
		tiOut := decodeToolJSON[readResp](t, tiRes)
		if tiOut.ItemID != turnItem.ID || tiOut.Kind != "command" || tiOut.Role != "tool" || tiOut.Title != "go test ./..." {
			t.Fatalf("unexpected turnItem metadata for %s: %+v", lookupID, tiOut)
		}
		if !strings.Contains(tiOut.Text, "ALL PASSED 🎉") || !strings.Contains(tiOut.Text, "go test ./internal/daemon/mcp/...") {
			t.Fatalf("turnItem text missing input/output: %q", tiOut.Text)
		}
	}

	// 4. Not-found item returns isError=true; invalid params return JSONRPCInvalidParams.
	notFoundRes, notFoundRPC := h.callTool("thread_read_item", map[string]any{"item_id": "msg_missing"})
	if notFoundRPC.Error != nil {
		t.Fatalf("expected tool-level error for missing item, got RPC error: %+v", notFoundRPC.Error)
	}
	if !notFoundRes.IsError {
		t.Fatalf("expected isError=true for missing item")
	}

	for _, bad := range []map[string]any{
		{},
		{"item_id": "msg_1", "text_offset": -1},
		{"item_id": "msg_1", "max_chars": 100},
		{"item_id": "msg_1", "max_chars": 99999},
	} {
		_, errRPC := h.callTool("thread_read_item", bad)
		if errRPC.Error == nil || errRPC.Error.Code != mcp.JSONRPCInvalidParams {
			t.Fatalf("expected JSONRPCInvalidParams for %+v, got %+v", bad, errRPC.Error)
		}
	}
}

func TestMCP_HTMLRender_InlineFileAndSecurity(t *testing.T) {
	dataDir := t.TempDir()
	workspaceDir := t.TempDir()
	outsideDir := t.TempDir()

	// Create a valid HTML file inside workspace, a non-HTML file, an outside file, and an escaping symlink.
	inWorkspaceHTML := filepath.Join(workspaceDir, "charts", "metrics.html")
	if err := os.MkdirAll(filepath.Dir(inWorkspaceHTML), 0o755); err != nil {
		t.Fatalf("mkdir charts: %v", err)
	}
	fileHTMLBody := "<!doctype html><html><body><h1>Workspace Metrics</h1></body></html>"
	if err := os.WriteFile(inWorkspaceHTML, []byte(fileHTMLBody), 0o644); err != nil {
		t.Fatalf("write workspace html: %v", err)
	}

	secretFile := filepath.Join(workspaceDir, ".env")
	if err := os.WriteFile(secretFile, []byte("API_KEY=nope"), 0o644); err != nil {
		t.Fatalf("write .env: %v", err)
	}

	outsideHTML := filepath.Join(outsideDir, "escape.html")
	if err := os.WriteFile(outsideHTML, []byte("<html>outside</html>"), 0o644); err != nil {
		t.Fatalf("write outside html: %v", err)
	}
	symlinkEscape := filepath.Join(workspaceDir, "escape_link.html")
	if err := os.Symlink(outsideHTML, symlinkEscape); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Headless MCP server (Client == nil) must work cleanly.
	h := newServerHarness(t, mcp.Config{
		DataDir:      dataDir,
		WorkspaceDir: workspaceDir,
		ThreadID:     "thr_visual_1",
		ProjectID:    "proj_visual",
	})

	type htmlResp struct {
		ID           string `json:"id"`
		Title        string `json:"title"`
		Description  string `json:"description"`
		Height       int    `json:"height"`
		ArtifactPath string `json:"artifactPath"`
		FileURL      string `json:"fileUrl"`
		Bytes        int    `json:"bytes"`
		Kind         string `json:"kind"`
	}

	// 1. Inline HTML render.
	inlineDoc := "<!doctype html><html><body><svg width='100' height='100'></svg></body></html>"
	res, rpc := h.callTool("html_render", map[string]any{
		"title":       "Architecture Flow",
		"description": "Component dependency graph",
		"height":      480,
		"html":        inlineDoc,
	})
	if rpc.Error != nil {
		t.Fatalf("inline html_render RPC error: %+v", rpc.Error)
	}
	out := decodeToolJSON[htmlResp](t, res)
	if out.Kind != "html_visual" || out.ID == "" || out.Title != "Architecture Flow" || out.Description != "Component dependency graph" || out.Height != 480 {
		t.Fatalf("unexpected inline htmlResp: %+v", out)
	}
	if out.Bytes != len(inlineDoc) {
		t.Fatalf("bytes = %d, want %d", out.Bytes, len(inlineDoc))
	}
	expectedDir := filepath.Join(dataDir, "html-artifacts", "thr_visual_1")
	if !strings.HasPrefix(out.ArtifactPath, expectedDir) {
		t.Fatalf("artifactPath = %q, want prefix %q", out.ArtifactPath, expectedDir)
	}
	parsedURL, err := url.Parse(out.FileURL)
	if err != nil || parsedURL.Scheme != "file" {
		t.Fatalf("invalid fileUrl = %q (err=%v)", out.FileURL, err)
	}
	diskBytes, err := os.ReadFile(out.ArtifactPath)
	if err != nil {
		t.Fatalf("read persisted artifact: %v", err)
	}
	if string(diskBytes) != inlineDoc {
		t.Fatalf("persisted HTML mismatch: got %q, want %q", string(diskBytes), inlineDoc)
	}

	// 2. Relative workspace .html file render.
	relRes, rpc := h.callTool("html_render", map[string]any{
		"title": "Workspace Chart",
		"path":  "charts/metrics.html",
	})
	if rpc.Error != nil {
		t.Fatalf("relative path html_render RPC error: %+v", rpc.Error)
	}
	relOut := decodeToolJSON[htmlResp](t, relRes)
	if relOut.Kind != "html_visual" || relOut.Bytes != len(fileHTMLBody) {
		t.Fatalf("unexpected relOut: %+v", relOut)
	}
	relDisk, err := os.ReadFile(relOut.ArtifactPath)
	if err != nil || string(relDisk) != fileHTMLBody {
		t.Fatalf("persisted workspace HTML mismatch: err=%v got=%q", err, string(relDisk))
	}

	// 3. Security & validation rejections.
	oversized := strings.Repeat("a", 4*1024*1024+16)
	badCases := []struct {
		name string
		args map[string]any
	}{
		{"missing_title", map[string]any{"html": "<p>hi</p>"}},
		{"missing_html_and_path", map[string]any{"title": "Empty"}},
		{"both_html_and_path", map[string]any{"title": "Both", "html": "<p>hi</p>", "path": "charts/metrics.html"}},
		{"height_too_small", map[string]any{"title": "Small", "html": "<p>hi</p>", "height": 40}},
		{"height_too_large", map[string]any{"title": "Large", "html": "<p>hi</p>", "height": 2001}},
		{"oversized_inline_html", map[string]any{"title": "Huge", "html": oversized}},
		{"non_html_extension", map[string]any{"title": "Secret", "path": ".env"}},
		{"relative_traversal", map[string]any{"title": "Traversal", "path": "../escape.html"}},
		{"absolute_outside_workspace", map[string]any{"title": "Outside", "path": outsideHTML}},
		{"symlink_escape", map[string]any{"title": "Symlink", "path": "escape_link.html"}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, errRPC := h.callTool("html_render", tc.args)
			if errRPC.Error == nil || errRPC.Error.Code != mcp.JSONRPCInvalidParams {
				t.Fatalf("%s: expected JSONRPCInvalidParams, got %+v", tc.name, errRPC.Error)
			}
		})
	}
}
