package server_test

import (
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The access that the user picked for a plan reaches the agent on another
// machine with the answer. A machine that is too old to know of it gets no
// answer, and the plan goes on waiting.
func TestAPlanOnAnotherMachineTakesThePickedAccess(t *testing.T) {
	t.Parallel()
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	link := newSilentLink(t)
	h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link, provider.MockTurnScript{TextChunks: []string{"done"}, Requests: []provider.MockRequestScript{{
		ID: "plan", ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Title: "Approve plan",
		ToolName: protocol.ToolExitPlan, Description: "Do X", RawInput: true, OnceOnly: true,
	}}})
	ctx := t.Context()
	for _, mode := range []protocol.PermissionMode{ask, plan} {
		if _, err := h.cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &mode}); err != nil {
			t.Fatal(err)
		}
	}
	h.send(protocol.MessageSendParams{Text: "plan it"})
	waitUntil(t, "the plan", func() bool { return len(h.open()) == 1 })
	h.agent.Sessions()[0].SetPlanAccessProblem(full, "Not here.")
	card := h.open()[0]
	one, err := h.cli.RequestGet(ctx, card.ID)
	if err != nil || one.FullAccessProblem != "Not here." || card.FullAccessProblem != one.FullAccessProblem {
		t.Errorf("the card says %q with the chat, %+v by itself, %v", card.FullAccessProblem, one, err)
	}
	if list, err := h.cli.RequestList(ctx, protocol.RequestListParams{ThreadID: h.thread}); err != nil || len(list.Requests) != 1 || list.Requests[0].FullAccessProblem != "Not here." {
		t.Errorf("the list says %+v, %v", list, err)
	}
	if th, err := h.cli.ThreadGet(ctx, h.thread); err != nil || th.AccessAfterPlan != ask {
		t.Errorf("the thread goes back to %+v, %v", th, err)
	}
	if hosts, err := h.cli.HostList(ctx, protocol.HostListParams{}); err != nil || slices.ContainsFunc(hosts.Hosts, func(host protocol.Host) bool {
		return !slices.Contains(host.Capabilities, protocol.CapabilityPlanAccess)
	}) {
		t.Errorf("a machine doesn't say that it takes an access: %+v, %v", hosts, err)
	}

	pick := func(access protocol.PermissionMode) (*protocol.RequestResolveResult, error) {
		return h.cli.RequestResolve(ctx, protocol.RequestResolveParams{ID: card.ID, ThreadID: h.thread, HostID: h.hostID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: access}})
	}
	_, err = pick(full)
	wantRefusal(t, "what the agent can't have", err, protocol.ErrCodePrecondition, "Not here.")
	h.agent.Sessions()[0].SetPlanAccessProblem(full, "")

	link.noPlans.Store(true)
	_, err = pick(full)
	wantRefusal(t, "an older machine", err, protocol.ErrCodeUnsupported, "older version")
	link.noPlans.Store(false)
	if len(h.resolutions()) != 0 || len(h.open()) != 1 {
		t.Fatalf("the agent got %+v", h.resolutions())
	}

	if res, err := pick(full); err != nil || !res.Answered || res.Resolution.Access != full {
		t.Fatalf("answer: %+v, %v", res, err)
	}
	waitUntil(t, "the answer", func() bool { return len(h.resolutions()) == 1 })
	if got := h.resolutions()[0].Resolution["afterPlan"]; got != string(full) {
		t.Errorf("the agent got %v", got)
	}
	h.awaitTurnEnd()
	if th, err := h.cli.ThreadGet(ctx, h.thread); err != nil || th.PermissionMode != full || strings.TrimSpace(string(th.AccessAfterPlan)) != "" {
		t.Errorf("the thread has %+v, %v", th, err)
	}
}
