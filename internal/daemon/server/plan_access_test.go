package server_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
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
// for the outcome and records it, unless the user has chosen anew since.
func TestTheHubLearnsOfAnAccessWhoseReplyWasLost(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for _, c := range []struct {
		name          string
		had           protocol.PermissionMode // The hub's record.
		onHub, there  protocol.PermissionMode // What they have before the hub asks, if that changes.
		silent, never bool                    // The connection doesn't break. The answer never arrived.
		gone          bool                    // The thread there, by then.
		want          protocol.PermissionMode
	}{
		{name: "confirmed", had: plan, want: full},
		{name: "without a choice before", want: full},
		{name: "on a silent connection", had: plan, silent: true, want: full},
		{name: "another choice since", had: plan, onHub: ask, want: ask},
		{name: "the same choice again", had: plan, onHub: plan, there: plan, want: plan},
		{name: "the answer never arrived", had: plan, never: true, want: plan},
		{name: "the thread is gone", had: plan, gone: true, want: plan},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			hub, peer, link := startTestServer(t), startTestServer(t, provider.NewMockAdapter(planTurn())), newSilentLink(t)
			asked := make(chan struct{}, 1)
			hub.AtStepForTest(func(step string) {
				if step == "access asked" {
					asked <- struct{}{}
				}
			})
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
			if err := hub.Store().SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: host.ID, PermissionMode: c.had, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: th.ID, Kind: protocol.ThreadKindCaptain}}}); err != nil {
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

			link.silent.Store(c.silent)
			link.loseReply.Store(true)
			patience, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if _, err := user.RequestResolve(patience, protocol.RequestResolveParams{ID: cards[0].ID, ThreadID: th.ID, HostID: host.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: full}}); err == nil {
				t.Fatal("the reply wasn't lost")
			}
			if now, err := peer.Store().GetThread(ctx, th.ID); err != nil || now.PermissionMode != full {
				t.Fatalf("the thread there has %q, %v", now.PermissionMode, err)
			}
			if r, err := hub.Store().RemoteCaptain(ctx, th.ID); err != nil || r.PermissionMode != c.had {
				t.Errorf("without the reply, the hub has %q, %v", r.PermissionMode, err)
			}
			if c.onHub != "" {
				if err := hub.Store().SetRemoteCaptainMode(ctx, th.ID, c.onHub); err != nil {
					t.Fatal(err)
				}
			}
			if c.there != "" {
				if _, err := peer.Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &c.there}); err != nil {
					t.Fatal(err)
				}
			}
			if c.never {
				if _, err := peer.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE runtime_requests SET status = 'pending' WHERE id = ?`, Args: []any{cards[0].ID}}}); err != nil {
					t.Fatal(err)
				}
			}
			if c.gone {
				if err := peer.Store().DeleteThread(ctx, th.ID); err != nil {
					t.Fatal(err)
				}
			}
			link.silent.Store(false)
			link.breakAll()
			link.down.Store(false)
			select {
			case <-asked:
			case <-time.After(20 * time.Second):
				t.Fatal("the hub didn't ask")
			}
			if r, err := hub.Store().RemoteCaptain(ctx, th.ID); err != nil || r.PermissionMode != c.want {
				t.Errorf("the hub has %q, want %q, %v", r.PermissionMode, c.want, err)
			}
		})
	}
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

// The user answers a plan while its machine sleeps and chooses an access too. What they
// did last counts, on the machine and in the hub's record of a Captain.
func TestTheLastOfAPlanAnswerAndAnAccessChoiceCounts(t *testing.T) {
	const plan, ask, edit, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	for _, c := range []struct {
		name        string
		picked      protocol.PermissionMode // With the plan. Empty is a plain yes.
		chosen      protocol.PermissionMode // Empty leaves plan mode.
		choiceFirst bool
		notCaptain  bool
		problem     string // Why the agent can't have full access.
		refused     string
		want        protocol.PermissionMode
	}{
		{name: "lower", picked: full, chosen: ask, want: ask},
		{name: "lower, not a Captain", picked: full, chosen: ask, notCaptain: true, want: ask},
		{name: "higher", picked: ask, chosen: full, want: full},
		{name: "after a plain yes", chosen: ask, want: ask},
		{name: "plan mode", picked: full, chosen: plan, refused: "You chose plan mode after this answer", want: plan},
		{name: "plan mode after a plain yes", chosen: plan, refused: "You chose plan mode after this answer", want: plan},
		{name: "more than the agent can have", picked: ask, chosen: full, problem: "Not here.", refused: "can't be carried out with it. Not here.", want: full},
		{name: "out of plan mode", picked: full, notCaptain: true, want: edit},
		{name: "the answer is newer", picked: full, chosen: ask, choiceFirst: true, want: full},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat, planTurn())
			ctx := t.Context()
			for _, mode := range []protocol.PermissionMode{edit, plan} {
				if _, err := h.cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &mode}); err != nil {
					t.Fatal(err)
				}
			}
			hub := h.hub.Store()
			if !c.notCaptain {
				if err := hub.SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: h.hostID, PermissionMode: plan, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: h.thread, Kind: protocol.ThreadKindCaptain}}}); err != nil {
					t.Fatal(err)
				}
			}
			before, err := h.peer.Store().GetThread(ctx, h.thread)
			if err != nil {
				t.Fatal(err)
			}
			card := h.askAndSleep()
			h.agent.Sessions()[0].SetPlanAccessProblem(full, c.problem)

			change := protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &c.chosen}
			if c.chosen == "" {
				change = protocol.ThreadUpdateParams{ID: h.thread, LeavePlan: &before.PlanEntry}
			}
			arrived, changed := make(chan struct{}, 1), make(chan error, 1)
			h.hub.AtStepForTest(func(step string) {
				if step == "access chosen" {
					arrived <- struct{}{}
				}
			})
			choose := func() {
				go func() {
					_, err := h.cli.ThreadUpdate(ctx, change)
					changed <- err
				}()
				<-arrived
			}
			answer := func() {
				h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow", Access: c.picked})
			}
			if c.choiceFirst {
				choose()
				answer()
			} else {
				answer()
				choose()
			}
			h.awaitWake()
			h.wake()
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			if c.refused != "" {
				waitUntil(t, "the refusal", func() bool {
					q := h.waiting()
					return len(q) == 1 && strings.Contains(q[0].Error, c.refused)
				})
				if got := h.resolutions(); len(got) != 0 {
					t.Errorf("the agent got %+v", got)
				}
				if r, err := h.peer.Store().GetRuntimeRequest(ctx, card.ID); err != nil || r.Status != protocol.RequestStatusPending {
					t.Errorf("the plan doesn't wait any more: %+v, %v", r, err)
				}
			} else {
				waitUntil(t, "the answer", func() bool { return len(h.waiting()) == 0 && len(h.resolutions()) == 1 })
				if got := h.resolutions()[0].Resolution["afterPlan"]; got != string(c.want) {
					t.Errorf("the agent got %v, want %q", got, c.want)
				}
			}
			if th, err := h.peer.Store().GetThread(ctx, h.thread); err != nil || th.PermissionMode != c.want {
				t.Errorf("the thread has %q, want %q, %v", th.PermissionMode, c.want, err)
			}
			if r, err := hub.RemoteCaptain(ctx, h.thread); !c.notCaptain && (err != nil || r.PermissionMode != c.want) {
				t.Errorf("the hub has %q, want %q, %v", r.PermissionMode, c.want, err)
			}
		})
	}
}

// The user's change of the access doesn't reach the machine. The older yes to the plan
// doesn't count then, and the plan waits until the user has chosen again.
func TestAPlanWaitsIfANewerAccessChoiceDidNotArrive(t *testing.T) {
	const plan, ask, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionFullAccess
	for name, picked := range map[string]protocol.PermissionMode{"picked": full, "a plain yes": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat, planTurn())
			ctx := t.Context()
			choose := func(mode protocol.PermissionMode) error {
				_, err := h.cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: h.thread, PermissionMode: &mode})
				return err
			}
			for _, mode := range []protocol.PermissionMode{full, plan} {
				if err := choose(mode); err != nil {
					t.Fatal(err)
				}
			}
			card := h.askAndSleep()
			arrived, changed := make(chan struct{}, 8), make(chan error, 1)
			h.hub.AtStepForTest(func(step string) {
				if step == "access chosen" {
					arrived <- struct{}{}
				}
			})
			h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow", Access: picked})
			h.awaitWake()
			go func() { changed <- choose(ask) }()
			<-arrived
			h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
			select {
			case err := <-changed:
				if err == nil {
					t.Fatal("the change arrived")
				}
			case <-h.box.starting: // It had the machine woken once more.
				h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
				if err := <-changed; err == nil {
					t.Fatal("the change arrived")
				}
			}
			waitUntil(t, "the failed wake", func() bool { q := h.waiting(); return len(q) == 1 && q[0].Error != "" })

			h.retry(h.waiting()[0].ID)
			h.awaitWake()
			h.wake()
			waitUntil(t, "the refusal", func() bool {
				q := h.waiting()
				return len(q) == 1 && strings.Contains(q[0].Error, "it isn't known whether the change arrived")
			})
			if got := h.resolutions(); len(got) != 0 {
				t.Fatalf("the agent got %+v", got)
			}
			if err := choose(ask); err != nil {
				t.Fatal(err)
			}
			h.retry(h.waiting()[0].ID)
			waitUntil(t, "the answer", func() bool { return len(h.waiting()) == 0 && len(h.resolutions()) == 1 })
			if got := h.resolutions()[0].Resolution["afterPlan"]; got != string(ask) {
				t.Errorf("the agent got %v", got)
			}
			if th, err := h.peer.Store().GetThread(ctx, h.thread); err != nil || th.PermissionMode != ask {
				t.Errorf("the thread has %q, %v", th.PermissionMode, err)
			}
		})
	}
}
