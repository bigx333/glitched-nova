package server_test

import (
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func planTurn() provider.MockTurnScript {
	return provider.MockTurnScript{TextChunks: []string{"done"}, Requests: []provider.MockRequestScript{{
		ID: "plan", ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Title: "Approve plan",
		ToolName: protocol.ToolExitPlan, Description: "Do X", RawInput: true, OnceOnly: true,
	}}}
}

// The access that the user picked for a plan reaches the agent on another
// machine with the answer. A machine that is too old to know of it gets no
// answer, and the plan goes on waiting.
func TestAPlanOnAnotherMachineTakesThePickedAccess(t *testing.T) {
	t.Parallel()
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	link := newSilentLink(t)
	h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link, planTurn())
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

	hub := h.hub.Store()
	if err := hub.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: h.hostID, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: h.thread, Kind: protocol.ThreadKindCaptain, PermissionMode: plan}}}); err != nil {
		t.Fatal(err)
	}
	answer := func() (res protocol.RequestResolveResult, err error) {
		err = h.cli.CallWithCommandID(ctx, protocol.MethodRequestResolve, "yes", protocol.RequestResolveParams{ID: card.ID, ThreadID: h.thread, HostID: h.hostID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: full}}, &res)
		return res, err
	}
	if res, err := answer(); err != nil || !res.Answered || res.Resolution.Access != full {
		t.Fatalf("answer: %+v, %v", res, err)
	}
	if c, err := hub.RemoteCaptain(ctx, h.thread); err != nil || c.PermissionMode != full {
		t.Errorf("the hub has %q for the Captain, %v", c.PermissionMode, err)
	}
	waitUntil(t, "the answer", func() bool { return len(h.resolutions()) == 1 })
	if got := h.resolutions()[0].Resolution["afterPlan"]; got != string(full) {
		t.Errorf("the agent got %v", got)
	}
	h.awaitTurnEnd()
	if th, err := h.cli.ThreadGet(ctx, h.thread); err != nil || th.PermissionMode != full || strings.TrimSpace(string(th.AccessAfterPlan)) != "" {
		t.Errorf("the thread has %+v, %v", th, err)
	}

	// The same answer, sent again after the hub alone has lowered the access.
	if err := hub.SetRemoteCaptainMode(ctx, h.thread, ask); err != nil {
		t.Fatal(err)
	}
	if _, err := answer(); err != nil {
		t.Fatal(err)
	}
	if c, err := hub.RemoteCaptain(ctx, h.thread); err != nil || c.PermissionMode != ask {
		t.Errorf("after the old answer, the hub has %q for the Captain, %v", c.PermissionMode, err)
	}
}

// The machine gives a Captain the picked access, but its reply gets lost. The hub asks
// again and records it, unless the user has chosen anew since.
func TestTheHubLearnsOfAnAccessWhoseReplyWasLost(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for _, c := range []struct {
		name string
		then func(t *testing.T, h *sleepyHub) // Before the hub reaches the machine again.
		want protocol.PermissionMode
	}{
		{name: "confirmed", want: full},
		{name: "the hub's record has changed", want: ask, then: func(t *testing.T, h *sleepyHub) {
			if err := h.hub.Store().SetRemoteCaptainMode(t.Context(), h.thread, ask); err != nil {
				t.Error(err)
			}
		}},
		{name: "the thread has another", want: plan, then: func(t *testing.T, h *sleepyHub) {
			mode := plan
			if _, err := h.peer.Store().UpdateThread(t.Context(), protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &mode}); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			link := newSilentLink(t)
			h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link, planTurn())
			ctx := t.Context()
			mode, hub := plan, h.hub.Store()
			if _, err := h.cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &mode}); err != nil {
				t.Fatal(err)
			}
			h.send(protocol.MessageSendParams{Text: "plan it"})
			waitUntil(t, "the plan", func() bool { return len(h.open()) == 1 })
			card := h.open()[0]
			if err := hub.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: h.hostID, PermissionMode: plan, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: h.thread, Kind: protocol.ThreadKindCaptain}}}); err != nil {
				t.Fatal(err)
			}

			// The connection breaks once the machine has the answer.
			link.loseReply.Store(true)
			if _, err := h.cli.RequestResolve(ctx, protocol.RequestResolveParams{ID: card.ID, ThreadID: h.thread, HostID: h.hostID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: full}}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "the answer", func() bool { return len(h.resolutions()) == 1 })
			if r, err := hub.RemoteCaptain(ctx, h.thread); err != nil || r.PermissionMode != plan {
				t.Errorf("without the reply, the hub has %q, %v", r.PermissionMode, err)
			}
			waitUntil(t, "the access there", func() bool {
				th, err := h.peer.Store().GetThread(ctx, h.thread)
				return err == nil && th.PermissionMode == full
			})
			if c.then != nil {
				c.then(t, h)
			}
			link.down.Store(false)
			waitUntil(t, "the second try", func() bool { return len(h.waiting()) == 0 })
			if r, err := hub.RemoteCaptain(ctx, h.thread); err != nil || r.PermissionMode != c.want {
				t.Errorf("the hub has %q, want %q, %v", r.PermissionMode, c.want, err)
			}
			if n := len(h.resolutions()); n != 1 {
				t.Errorf("the agent got %d answers", n)
			}
		})
	}
}

// The same for a machine of the user's own, where nothing else waits for it.
func TestTheHubLearnsOfAnAccessFromAMachineThatIsNoSandbox(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const plan, full = protocol.PermissionPlan, protocol.PermissionFullAccess
	agent := provider.NewMockAdapter(planTurn())
	hub, peer, link := startTestServer(t), startTestServer(t, agent), newSilentLink(t)
	go link.serve(strings.TrimPrefix(peer.URL(), "http://"))
	user := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := user.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, HTTPURL: "http://" + link.Addr().String(), Token: peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: host.ID, Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: plan})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Store().SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: host.ID, PermissionMode: plan, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: th.ID, Kind: protocol.ThreadKindCaptain}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "plan it"}); err != nil {
		t.Fatal(err)
	}
	var cards []protocol.RuntimeRequest
	waitUntil(t, "the plan", func() bool {
		cards, err = peer.Store().ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
		return err == nil && len(cards) == 1
	})
	link.loseReply.Store(true)
	if _, err := user.RequestResolve(ctx, protocol.RequestResolveParams{ID: cards[0].ID, ThreadID: th.ID, HostID: host.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: full}}); err != nil {
		t.Fatal(err)
	}
	if r, err := hub.Store().RemoteCaptain(ctx, th.ID); err != nil || r.PermissionMode != plan {
		t.Errorf("without the reply, the hub has %q, %v", r.PermissionMode, err)
	}
	link.down.Store(false)
	waitUntil(t, "the access", func() bool {
		r, err := hub.Store().RemoteCaptain(ctx, th.ID)
		return err == nil && r.PermissionMode == full
	})
}

// An answer that waited for its machine and is refused there says why.
func TestAWaitingPlanAnswerThatIsRefusedSaysWhy(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, planTurn())
	card := h.askAndSleep()
	h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow", Access: protocol.PermissionFullAccess})
	h.awaitWake()
	h.agent.Sessions()[0].SetPlanAccessProblem(protocol.PermissionFullAccess, "Not here.")
	h.wake()
	waitUntil(t, "the refusal", func() bool { q := h.waiting(); return len(q) == 1 && strings.Contains(q[0].Error, "Not here.") })
	if got := h.resolutions(); len(got) != 0 {
		t.Errorf("the agent got %+v", got)
	}
}

// The calls of an agent that carries out a plan are held to the access that was
// picked for it, also once another window has given the thread more.
func TestTheCallsOfAPlannedTurnKeepToThePickedAccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	turn := planTurn()
	turn.WaitUntilStopped = true
	srv := startTestServer(t, provider.NewMockAdapter(turn))
	user := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "plan it"}); err != nil {
		t.Fatal(err)
	}
	var cards *protocol.RequestListResult
	waitUntil(t, "the plan", func() bool {
		cards, err = user.RequestList(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
		return err == nil && len(cards.Requests) == 1
	})
	if _, err := user.RequestResolve(ctx, protocol.RequestResolveParams{ID: cards.Requests[0].ID, ThreadID: th.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: protocol.PermissionSupervised}}); err != nil {
		t.Fatal(err)
	}
	full := protocol.PermissionFullAccess
	if _, err := user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	agent := newAgentClient(t, srv, th.ID)
	more := func() error {
		_, err := agent.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "More", ParentThreadID: th.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: full})
		return err
	}
	wantForbidden(t, "a thread with more", more())
	if _, err := user.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the raised access, after the turn", func() bool { return more() == nil })
}
