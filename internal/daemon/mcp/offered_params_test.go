package mcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/protocol"
)

// Every parameter that a schema offers, aliases too, reaches the tool.
func TestToolsReadTheParametersTheyOffer(t *testing.T) {
	srv, dataDir := startTestDaemon(t)
	full := connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	agent := connectDaemonClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent)
	th, err := full.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Caller"})
	if err != nil {
		t.Fatal(err)
	}
	h := newServerHarness(t, mcp.Config{DataDir: dataDir, ThreadID: th.ID, Client: agent, ExposeAllTools: true})
	if _, resp := h.callTool("subagent_create", map[string]any{"title": "Child", "share_with": "thr_2"}); resp.Error == nil {
		t.Error("subagent_create ignores share_with without a Captain")
	}
	for _, args := range []map[string]any{{"worktree": "checkout"}, {"worktreeMode": "scratch"}} {
		args["title"] = "Child"
		if _, resp := h.callTool("subagent_create", args); resp.Error == nil || !strings.Contains(resp.Error.Message, "use placement 'shared' (read-only) or 'fresh'") {
			t.Errorf("subagent_create with %v without a Captain: %+v", args, resp.Error)
		}
		if res, resp := h.callTool("crew_spawn", args); resp.Error != nil || res.IsError {
			t.Errorf("crew_spawn with %v: %+v %+v", args, resp.Error, res)
		}
	}
	if res, resp := h.callTool("subagent_create", map[string]any{"title": "Child", "worktree": "worktree"}); resp.Error != nil || res.IsError {
		t.Errorf("subagent_create refuses a worktree: %+v %+v", resp.Error, res)
	}
	list := h.call("tools/list", nil)
	var tools struct {
		Tools []mcp.ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(list.Result, &tools); err != nil || len(tools.Tools) < 50 {
		t.Fatalf("%d tools, %v", len(tools.Tools), err)
	}
	for _, tool := range tools.Tools {
		var schema struct {
			Properties map[string]struct {
				Type  string
				Items struct {
					Properties map[string]struct{ Type string }
				}
			}
		}
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		for param, prop := range schema.Properties {
			switch tool.Name + "." + param {
			case "tool_call.arguments", "show_visual.spec": // Read by themselves later on.
				continue
			}
			for name, inner := range prop.Items.Properties {
				args := map[string]any{param: []any{map[string]any{name: wrongFor(inner.Type)}}}
				_, resp := h.callTool(tool.Name, args)
				if resp.Error == nil || !strings.Contains(resp.Error.Message, "cannot unmarshal") && !strings.Contains(resp.Error.Message, "must be a string or option object") {
					t.Errorf("%s ignores %s in its parameter %s: %+v", tool.Name, name, param, resp.Error)
				}
			}
			args := map[string]any{param: wrongFor(prop.Type)}
			if tool.Name == "crew_spawn" && param != "title" {
				args["title"] = "Needed to get to the parameters for subagents"
			}
			_, resp := h.callTool(tool.Name, args)
			if resp.Error == nil || !strings.Contains(resp.Error.Message, "cannot unmarshal") {
				t.Errorf("%s ignores its parameter %s: %+v", tool.Name, param, resp.Error)
			}
		}
	}
}

// wrongFor is a value of another type. Only a tool that reads the parameter
// minds it.
func wrongFor(typ string) any {
	switch typ {
	case "string":
		return map[string]any{}
	case "array", "object":
		return 5
	}
	return "x"
}
