package server_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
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
}

// An older app offers "Always allow" on a check that takes a yes for once only.
func TestAlwaysCountsOnceForACheck(t *testing.T) {
	mock := provider.NewMockAdapter(provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "check", Kind: protocol.RequestKindPermission, Title: "Allow Bash", ToolName: "Bash", Reason: "Can't read this command.", OnceOnly: true}}})
	f := newCrewFixture(t, 2, mock)
	close(f.adapter.gate)
	ctx := t.Context()
	f.spawn(t, crewParams("Painter"))
	eventually(t, 20*time.Second, func() bool {
		res, err := f.app.RequestList(ctx, protocol.RequestListParams{Status: protocol.RequestStatusPending})
		return err == nil && len(res.Requests) == 1 && res.Requests[0].OnceOnly && res.Requests[0].Reason == "Can't read this command."
	}, "the app never saw the check with its reason")
	res, err := f.app.RequestResolve(ctx, protocol.RequestResolveParams{ID: "check", Resolution: protocol.RuntimeRequestResolution{Decision: "always", RulePattern: "Bash"}})
	if err != nil || res.Resolution == nil || res.Resolution.Decision != "allow" || res.Resolution.RulePattern != "" {
		t.Fatalf("answer = %+v, %v", res, err)
	}
	eventually(t, 10*time.Second, func() bool {
		got := mock.Sessions()[0].RecordedResolutions()
		return len(got) == 1 && got[0].Resolution["decision"] == "allow"
	}, "the agent didn't get a single yes")
}

// Two machines may use the same request ID.
func TestAnswerReachesTheThreadThatAsks(t *testing.T) {
	ask := func() *provider.MockAdapter {
		return provider.NewMockAdapter(provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "same", Kind: protocol.RequestKindPermission, Title: "Allow?"}}})
	}
	one, two := ask(), ask()
	f := newCrewFixture(t, 2, one, two)
	close(f.adapter.gate)
	ctx := t.Context()
	first, second := f.spawn(t, crewParams("First")), f.spawn(t, crewParams("Second"))
	eventually(t, 20*time.Second, func() bool {
		res, err := f.app.RequestList(ctx, protocol.RequestListParams{Status: protocol.RequestStatusPending})
		return err == nil && len(res.Requests) == 2
	}, "the app never saw both requests")
	allow := protocol.RuntimeRequestResolution{Decision: "allow"}
	for what, p := range map[string]protocol.RequestResolveParams{
		"an older app's answer":        {ID: "same", Resolution: allow},
		"an answer to another machine": {ID: "same", ThreadID: first.ID, HostID: second.HostID, Resolution: allow},
		"an answer to the hub":         {ID: "same", ThreadID: first.ID, HostID: "local", Resolution: allow},
	} {
		_, err := f.app.RequestResolve(ctx, p)
		wantRefusal(t, what, err, protocol.ErrCodeConflict, "Nothing was answered")
	}
	_, err := f.app.RequestDismiss(ctx, "same")
	wantRefusal(t, "an older app's dismissal", err, protocol.ErrCodeConflict)
	_, err = f.app.RequestResolve(ctx, protocol.RequestResolveParams{ID: "same", ThreadID: f.captain.ID, Resolution: allow})
	wantRefusal(t, "an answer to a thread that didn't ask", err, protocol.ErrCodeNotFound)
	for _, th := range []protocol.Thread{first, second} {
		res, err := f.app.RequestResolve(ctx, protocol.RequestResolveParams{ID: "same", ThreadID: th.ID, HostID: th.HostID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Note: th.ID}})
		if err != nil || res.AlreadyAnswered || res.ThreadID != th.ID {
			t.Fatalf("answer to %s = %+v, %v", th.Title, res, err)
		}
	}
	for th, mock := range map[string]*provider.MockAdapter{first.ID: one, second.ID: two} {
		eventually(t, 10*time.Second, func() bool {
			got := mock.Sessions()[0].RecordedResolutions()
			return len(got) == 1 && got[0].Resolution["note"] == th
		}, "the answer didn't reach the thread that asked")
	}
}

// Hubs that also know each other's machines find one request more than once.
func TestAnswerByIDAloneAmongConnectedHubs(t *testing.T) {
	for name, follows := range map[string][][2]int{
		"one way":   {{0, 1}, {0, 2}, {1, 2}},
		"both ways": {{0, 1}, {1, 0}, {0, 2}, {1, 2}},
		"all ways":  {{0, 1}, {1, 0}, {0, 2}, {2, 0}, {1, 2}, {2, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			hubs := connectedHubs(t, ctx, 3, follows, (*server.Server).WSURL)
			there := newConnectedClient(t, hubs[2], hubs[2].Tokens().Full, protocol.ScopeFull)
			th, err := there.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "There", ProviderID: "mock"})
			if err != nil {
				t.Fatal(err)
			}
			// Either hub may be the one that has to find it over the other.
			for _, at := range []int{0, 1} {
				app := newConnectedClient(t, hubs[at], hubs[at].Tokens().Full, protocol.ScopeFull)
				ask := func() (req protocol.RuntimeRequest) {
					if err := there.Call(ctx, protocol.MethodRequestCreate, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindClarify, Title: "Which?"}, &req); err != nil {
						t.Fatal(err)
					}
					return req
				}
				req := ask()
				soon, stop := context.WithTimeout(ctx, 5*time.Second)
				defer stop()
				for i, late := range []bool{false, true} {
					res, err := app.RequestResolve(soon, protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "later"}})
					if err != nil || res.ThreadID != th.ID || res.AlreadyAnswered != late {
						t.Errorf("hub %d, answer %d = %+v, %v", at, i+1, res, err)
					}
				}
				if res, err := app.RequestResolve(soon, protocol.RequestResolveParams{ID: ask().ID, ThreadID: th.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "later"}}); err != nil || res.AlreadyAnswered {
					t.Errorf("hub %d, answer to the thread = %+v, %v", at, res, err)
				}
				if res, err := app.RequestDismiss(soon, ask().ID); err != nil || res.Status != protocol.RequestStatusDismissed {
					t.Errorf("hub %d, dismissal = %+v, %v", at, res, err)
				}
			}
		})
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
