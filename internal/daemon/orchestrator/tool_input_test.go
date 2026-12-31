package orchestrator

import (
	"encoding/json"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/toolinput"
	"glitched-nova/internal/protocol"
)

// The hub keeps the arguments of a call with their secrets hidden, and lists
// have only a short form of them.
func TestToolInputIsKeptWithoutSecrets(t *testing.T) {
	b := startBlockThread(t, false, nil)
	const secret = "supersecretvalue123"
	if err := b.eng.Vault().Put(b.id, map[string]string{"TOKEN": secret}); err != nil {
		t.Fatal(err)
	}
	// The secret lies where the short form is cut, and where all of it is.
	for id, before := range map[string]int{"short": 90, "short2": 100, "long": 3000, "long2": 3060, "border": 4070} {
		raw, _ := json.Marshal(map[string]string{"message": strings.Repeat("x", before) + secret + strings.Repeat("y", 9000), "to": "thr_1"})
		call := provider.ToolCallUpdateEvent{ItemID: id, ToolCallID: id, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseRunning, ToolName: "mcp__x__send", InputJSON: string(raw), InputSummary: string(raw[:197]) + "..."}
		b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &call})
		done := call
		done.Phase, done.InputJSON, done.OutputPreview = protocol.TurnPhaseDone, "", "sent"
		b.eng.handleProviderEvent(b.ctx, b.as, provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &done})

		item, err := b.st.GetTurnItem(b.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		input := toolinput.FromMeta(item.Meta)
		if !strings.Contains(input, `"to":"thr_1"`) || len(input) > 4<<10 || !strings.Contains(item.InputSummary, `"to":"thr_1"`) {
			t.Errorf("%s: kept %d bytes, summary %s", id, len(input), item.InputSummary)
		}
		if strings.Contains(input+item.InputSummary, secret[:6]) {
			t.Errorf("%s: a part of the secret is kept", id)
		}
	}
	items, err := b.st.ListTurnItems(b.ctx, b.id, "")
	if err != nil || len(items) == 0 {
		t.Fatal(items, err)
	}
	for _, it := range items {
		if len(it.Meta) > 0 {
			t.Errorf("a list has all the arguments of %s", it.ID)
		}
	}
}
