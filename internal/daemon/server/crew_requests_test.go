package server_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// Only the user answers what a crew thread asks. The first answer counts, and
// it reaches the crew thread's session alone.
func TestOnlyTheUserAnswersCrewRequests(t *testing.T) {
	mock := provider.NewMockAdapter(provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "may-paint", Kind: protocol.RequestKindPermission, Title: "Allow Bash", ToolName: "Bash", Command: "uptime; date"}}})
	f := newCrewFixture(t, 2, mock)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	vm := f.vms[0]

	pending := func() bool {
		res, err := f.app.RequestList(ctx, protocol.RequestListParams{Status: protocol.RequestStatusPending})
		return err == nil && slices.ContainsFunc(res.Requests, func(r protocol.RuntimeRequest) bool {
			return r.ID == "may-paint" && r.ThreadID == painter.ID
		})
	}
	eventually(t, 20*time.Second, pending, "the app never saw the crew thread's request")

	allow := protocol.RequestResolveParams{ID: "may-paint", Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}
	for who, agent := range map[string]*client.Client{
		"the Captain":     f.agent(t, f.captain.ID),
		"the crew thread": newAgentClient(t, vm, painter.ID),
		"an agent beside": newConnectedClient(t, vm, vm.Tokens().Agent, protocol.ScopeAgent),
	} {
		_, err := agent.RequestResolve(ctx, allow)
		wantRefusal(t, who+" answers", err, protocol.ErrCodeForbidden)
		_, err = agent.RequestDismiss(ctx, "may-paint")
		wantRefusal(t, who+" dismisses", err, protocol.ErrCodeForbidden)
	}
	if !pending() {
		t.Fatal("an agent closed the request")
	}

	always := protocol.RequestResolveParams{ID: "may-paint", Resolution: protocol.RuntimeRequestResolution{Decision: "always", RulePattern: "Bash"}}
	first, err := f.app.RequestResolve(ctx, always)
	if err != nil || first.AlreadyAnswered {
		t.Fatalf("first answer = %+v, %v", first, err)
	}
	second, err := f.app.RequestResolve(ctx, protocol.RequestResolveParams{ID: "may-paint", Resolution: protocol.RuntimeRequestResolution{Decision: "deny"}})
	if err != nil || !second.AlreadyAnswered || second.Resolution == nil || second.Resolution.Decision != "always" {
		t.Errorf("second answer = %+v, %v; want to hear that the first one counts", second, err)
	}
	eventually(t, 10*time.Second, func() bool {
		s := mock.Sessions()
		return len(s) == 1 && len(s[0].RecordedResolutions()) == 1 && s[0].RecordedResolutions()[0].Resolution["decision"] == "always"
	}, "the answer didn't reach the crew thread's session once")
	msgs, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: f.captain.ID})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(msgs); strings.Contains(string(raw), "may-paint") {
		t.Errorf("the Captain's thread has the request: %s", raw)
	}
}

// Nor does the hub answer for an agent whose sandbox passes the call on.
func TestHubPassesNoAnswersOn(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	painter := f.start(t, crewParams("Painter"))
	for _, method := range []string{protocol.MethodRequestResolve, protocol.MethodRequestDismiss} {
		if protocol.RequiredScope(method) != protocol.ScopeFull {
			t.Errorf("an agent may call %s", method)
		}
		err := f.vms[0].CallHubAs(t.Context(), *f.kirk, method, map[string]any{"id": "x", "threadId": painter.ID})
		wantRefusal(t, "the hub does "+method+" for a sandbox", err, protocol.ErrCodeForbidden, "isn't available to sandboxes")
	}
}
