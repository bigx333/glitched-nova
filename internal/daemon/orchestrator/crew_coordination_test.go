package orchestrator

import (
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestCaptainCrewMCPApprovalScope(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(ctx)
	if _, err := st.UpsertMCPServer(ctx, protocol.MCPServer{Name: "external", Scope: "global", Transport: protocol.MCPTransportStdio, Command: "external", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	captain := protocol.Thread{ID: "thr_captain", Kind: protocol.ThreadKindCaptain}
	_, ordinary, normalHash := eng.prepareMCPConfig(ctx, captain, false)
	_, crew, crewHash := eng.prepareMCPConfig(ctx, captain, true)
	if normalHash == crewHash || strings.Contains(strings.Join(ordinary, " "), "approval_mode") {
		t.Fatal("crew permissions escaped or a previous session can be reused")
	}
	for _, name := range []string{"crew_list", "crew_spawn", "message_agent", "thread_get", "crew_wait", "crew_read", "tool_search", "todos_get", "todos_set"} {
		if !slices.Contains(crew, "mcp_servers.nova.tools."+name+`.approval_mode="approve"`) {
			t.Errorf("missing %s", name)
		}
	}
	for _, arg := range crew {
		if strings.Contains(arg, "approval_mode") && (!strings.HasPrefix(arg, "mcp_servers.nova.tools.") || strings.Contains(arg, "tool_call.") || strings.Contains(arg, "sandbox_exec.")) {
			t.Errorf("overbroad approval: %s", arg)
		}
	}
}
