package mcp_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// On a crew VM the Captain's thread doesn't exist. Messages to it wait there for
// the hub.
func TestMessageAgentReachesCaptainElsewhere(t *testing.T) {
	ctx := t.Context()
	srv, dir := startTestDaemon(t)
	th, err := srv.Store().CreateCrewThread(ctx, "thr_crew", protocol.ThreadCreateParams{Title: "Painter", ProviderID: provider.MockDriverID, ModelID: "mock-fast"},
		store.CrewCaptain{CaptainID: "thr_captain", Title: "Apollo"})
	if err != nil {
		t.Fatal(err)
	}
	h := newServerHarness(t, mcp.Config{DataDir: dir, ThreadID: th.ID, Client: connectAgentClient(t, srv, th.ID)})
	res, rpc := h.callTool("message_agent", map[string]any{"text": "The paint is dry", "state": "final"})
	if rpc.Error != nil || res.IsError {
		t.Fatalf("message_agent = %+v, %+v", rpc.Error, res)
	}
	waiting, err := srv.Store().UnsentCrewReports(ctx)
	if err != nil || len(waiting) != 1 || waiting[0].TargetID != "thr_captain" || waiting[0].ThreadID != th.ID || !strings.Contains(string(waiting[0].Payload), "The paint is dry") {
		t.Fatalf("waiting for the hub = %+v, %v", waiting, err)
	}
	res, _ = h.callTool("message_agent", map[string]any{"text": "Which colour?", "state": "needs_you"})
	raw, _ := json.Marshal(res)
	id := regexp.MustCompile(`rep_[0-9a-f-]+`).FindString(string(raw))
	if id == "" {
		t.Fatalf("a question has no reportId: %s", raw)
	}
	if res, _ = h.callTool("message_agent", map[string]any{"text": "Red it is", "settles": []string{id}}); res.IsError {
		t.Fatalf("settling it = %+v", res)
	}
	if waiting, err = srv.Store().UnsentCrewReports(ctx); err != nil || len(waiting) != 3 ||
		!strings.Contains(string(waiting[1].Payload), `"reportId":"`+id+`"`) || !strings.Contains(string(waiting[2].Payload), `"settles":["`+id+`"]`) {
		t.Fatalf("waiting for the hub = %+v, %v", waiting, err)
	}
	if _, rpc = h.callTool("message_agent", map[string]any{"text": "Red it is", "settles": []string{"msg:1"}}); rpc.Error == nil || !strings.Contains(rpc.Error.Message, "reportId") {
		t.Errorf("an ID that isn't a question's gives %+v", rpc.Error)
	}
	res, _ = h.callTool("message_agent", map[string]any{"to": "thr_other", "text": "Psst"})
	if !res.IsError {
		t.Error("crew could write to a thread that isn't here")
	}
}
