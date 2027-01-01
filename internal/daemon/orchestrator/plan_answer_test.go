package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const planText = "## Do X\n\n1. Now"

func planTurn() provider.MockTurnScript {
	return provider.MockTurnScript{Requests: []provider.MockRequestScript{{
		ID: "plan", ToolCallID: "call-plan", Kind: protocol.RequestKindPermission, Title: "Approve plan",
		ToolName: protocol.ToolExitPlan, Description: planText, RawInput: true, OnceOnly: true,
	}}, TextChunks: []string{"done"}}
}

// openPlan returns the request of the plan that the agent of a thread handed in.
func openPlan(t *testing.T, eng *Engine, st *store.Store, threadID string) protocol.RuntimeRequest {
	t.Helper()
	if _, err := eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: threadID, Text: "plan it"}); err != nil {
		t.Fatal(err)
	}
	var reqs []protocol.RuntimeRequest
	waitUntil(t, 30*time.Second, func() bool {
		runs, _ := st.ListRuns(context.Background(), threadID) // Before the plan, which comes before its end.
		reqs, _ = st.ListRuntimeRequests(context.Background(), protocol.RequestListParams{ThreadID: threadID, Status: protocol.RequestStatusPending})
		if len(reqs) == 0 && len(runs) > 0 && runs[len(runs)-1].CompletedAt != nil {
			t.Fatalf("the run ended without a plan: %s %s", runs[len(runs)-1].Status, runs[len(runs)-1].Error)
		}
		return len(reqs) == 1
	}, "no plan came")
	return reqs[0]
}

func planOf(t *testing.T, st *store.Store, threadID string) protocol.PlanCall {
	t.Helper()
	items, err := st.ListTurnItems(context.Background(), threadID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if c, ok := it.PlanCall(); ok {
			return c
		}
	}
	return protocol.PlanCall{}
}

// An allowed plan ends plan mode for the thread and for the turn that runs,
// with the access from before, whatever the app says.
func TestAllowedPlanGivesBackTheAccessBefore(t *testing.T) {
	const none, plan, ask, edits, full = protocol.PermissionMode(""), protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	for name, c := range map[string]struct {
		created  protocol.PermissionMode
		before   protocol.PermissionMode   // that a thread created in plan mode names
		changes  []protocol.PermissionMode // before the turn
		during   protocol.PermissionMode   // picked while the plan waits
		defaults protocol.PermissionMode
		thread   protocol.PermissionMode // afterwards
		agent    protocol.PermissionMode
	}{
		"asked":                     {created: ask, changes: []protocol.PermissionMode{plan}, defaults: full, thread: ask, agent: ask},
		"accepted edits":            {created: edits, changes: []protocol.PermissionMode{plan}, defaults: ask, thread: edits, agent: edits},
		"full access":               {created: full, changes: []protocol.PermissionMode{plan}, defaults: ask, thread: full, agent: full},
		"followed the default":      {created: none, changes: []protocol.PermissionMode{plan}, defaults: edits, thread: none, agent: edits},
		"always in plan":            {created: plan, defaults: full, thread: ask, agent: ask},
		"planned from the start":    {created: plan, before: edits, defaults: full, thread: edits, agent: edits},
		"plan by default":           {created: none, defaults: plan, thread: ask, agent: ask},
		"lowered while it waits":    {created: full, changes: []protocol.PermissionMode{plan}, during: ask, defaults: full, thread: ask, agent: ask},
		"the agent's own plan mode": {created: edits, defaults: full, thread: edits, agent: edits},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			eng, st, mock := newMockEngine(t, planTurn(), provider.MockTurnScript{TextChunks: []string{"more"}})
			if _, err := st.UpdatePreferences(ctx, []byte(`{"defaultPermissions":"`+string(c.defaults)+`"}`)); err != nil {
				t.Fatal(err)
			}
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: c.created, AccessBeforePlan: c.before})
			if err != nil {
				t.Fatal(err)
			}
			pick := func(mode protocol.PermissionMode) {
				if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode}); err != nil {
					t.Fatal(err)
				}
			}
			for _, mode := range c.changes {
				pick(mode)
			}
			req := openPlan(t, eng, st, th.ID)
			if got := planOf(t, st, th.ID); got != (protocol.PlanCall{Plan: planText}) {
				t.Errorf("the chat has %+v before the answer", got)
			}
			if c.during != "" {
				pick(c.during)
			}
			if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].RecordedResolutions()) > 0 }, "the agent got no answer")
			if got := mock.Sessions()[0].RecordedResolutions(); len(got) != 1 || got[0].Resolution["afterPlan"] != string(c.agent) {
				t.Errorf("the agent got %+v, want %s", got, c.agent)
			}
			waitUntil(t, 5*time.Second, func() bool {
				now, _ := st.GetThread(ctx, th.ID)
				return now.PermissionMode != protocol.PermissionPlan && !(c.defaults == plan && now.PermissionMode == none)
			}, "plan mode didn't end")
			if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != c.thread || now.PlanEntry != "" {
				t.Errorf("the thread has %q (%q), want %q", now.PermissionMode, now.PlanEntry, c.thread)
			}
			if as := eng.liveSession(th.ID); as == nil || eng.hasMoreAccess(as) || as.access.State().Limit != c.agent {
				t.Errorf("the agent's session isn't at %s", c.agent)
			}
			waitUntil(t, 5*time.Second, func() bool {
				now, _ := st.GetThread(ctx, th.ID)
				return !eng.HasActiveRun(th.ID) && !eng.threadBusy(now)
			}, "the work didn't go on")
			if got := planOf(t, st, th.ID); got != (protocol.PlanCall{Plan: planText, Decision: "allow"}) {
				t.Errorf("the chat keeps %+v", got)
			}
			// The next message goes to the same agent.
			if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go on"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].SentTurns()) == 2 }, "the next message started another agent")
		})
	}
}

// The agent gets what the thread has as the answer is handed over, whatever was
// true when the user gave it.
func TestAllowedPlanGoesByTheAccessOfThatMoment(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	ask := protocol.PermissionSupervised
	if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &ask}); err != nil {
		t.Fatal(err)
	}
	eng.deliverRequestResolution(ctx, th.ID, req.ID, protocol.RuntimeRequestResolution{Decision: "allow"})
	if got := mock.Sessions()[0].RecordedResolutions(); len(got) != 1 || got[0].Resolution["afterPlan"] != string(ask) {
		t.Errorf("the agent got %+v", got)
	}
}

// What happens while the yes is on its way comes after it: the agent, which has
// the access of before, may not go on.
func TestTheTurnEndsIfItsAccessIsLoweredAsThePlanIsAllowed(t *testing.T) {
	ask := protocol.PermissionSupervised
	for name, c := range map[string]struct {
		meanwhile func(eng *Engine, st *store.Store, threadID string) error
		stops     bool
	}{
		"nothing": {func(*Engine, *store.Store, string) error { return nil }, false},
		"access": {func(_ *Engine, st *store.Store, threadID string) error {
			_, err := st.UpdateThread(context.Background(), protocol.ThreadUpdateParams{ID: threadID, PermissionMode: &ask})
			return err
		}, true},
		"default": {func(_ *Engine, st *store.Store, _ string) error {
			_, err := st.UpdatePreferences(context.Background(), []byte(`{"defaultPermissions":"supervised"}`))
			return err
		}, true},
		"stop": {func(eng *Engine, _ *store.Store, threadID string) error {
			eng.session(threadID).markStop(false)
			return nil
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			eng, st, mock := newMockEngine(t, planTurn())
			if _, err := st.UpdatePreferences(ctx, []byte(`{"defaultPermissions":"full_access"}`)); err != nil {
				t.Fatal(err)
			}
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			plan := protocol.PermissionPlan
			if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &plan}); err != nil {
				t.Fatal(err)
			}
			openPlan(t, eng, st, th.ID)
			eng.allowPlan(ctx, eng.session(th.ID), protocol.RuntimeRequest{}, "", func(after protocol.PermissionMode) error {
				if after != protocol.PermissionFullAccess {
					t.Errorf("the agent gets %s", after)
				}
				return c.meanwhile(eng, st, th.ID)
			})
			if got := mock.Sessions()[0].StopCount() > 0; got != c.stops {
				t.Errorf("stopped %v, want %v", got, c.stops)
			}
			if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode == plan || name == "access" && now.PermissionMode != ask {
				t.Errorf("the thread has %q", now.PermissionMode)
			}
		})
	}
}

// Once the agent is gone, a yes to its plan changes nothing.
func TestAPlanOfAnAgentThatIsGoneGivesNoAccess(t *testing.T) {
	ctx := t.Context()
	eng, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	if err := st.DismissRuntimeRequestAs(ctx, req.ID, store.AnswerLost); err != nil {
		t.Fatal(err)
	}
	if _, answered, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil || answered {
		t.Errorf("answered %v, %v", answered, err)
	}
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the thread has %s", now.PermissionMode)
	}
}

// A yes changes nothing if the agent was stopped. It can't make up a plan with
// another tool either.
func TestOnlyAWaitingPlanEndsPlanMode(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	for _, kind := range []protocol.RuntimeRequestKind{protocol.RequestKindPermission, protocol.RequestKindClarify} {
		if _, err := eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{ThreadID: th.ID, Kind: kind, Title: "Look", ToolName: protocol.ToolExitPlan}); err == nil {
			t.Error("an agent made up a plan")
		}
	}

	eng.session(th.ID).markStop(false) // The turn hasn't ended yet.
	if _, answered, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil || answered {
		t.Errorf("answered %v, %v", answered, err)
	}
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the thread has %s", now.PermissionMode)
	}
	if got := mock.Sessions()[0].RecordedResolutions(); len(got) != 0 {
		t.Errorf("the agent got %+v", got)
	}
}

// The agent may take its plan back just before the yes reaches it.
func TestAYesThatDoesNotArriveKeepsPlanMode(t *testing.T) {
	ctx := t.Context()
	eng, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionAutoEdit})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	as := eng.session(th.ID)
	as.mu.Lock()
	as.requestNames[req.ID] = "gone"
	as.mu.Unlock()
	if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // for the other one who may deliver it
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the thread has %s", now.PermissionMode)
	}
	if !as.access.State().Stopping || !as.ctrl.StopRequested() {
		t.Error("the undelivered plan left the session usable")
	}
}

func TestPlanToChangeStaysInPlanMode(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "deny", Note: "Skip 1"}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].RecordedResolutions()) > 0 }, "the agent got no answer")
	got := mock.Sessions()[0].RecordedResolutions()
	if len(got) != 1 || got[0].Resolution["note"] != "Skip 1" || got[0].Resolution["afterPlan"] != nil {
		t.Errorf("the agent got %+v", got)
	}
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the thread has %s", now.PermissionMode)
	}
	if got := planOf(t, st, th.ID); got != (protocol.PlanCall{Plan: planText, Decision: "deny", Note: "Skip 1"}) {
		t.Errorf("the chat keeps %+v", got)
	}
}

// A subagent in the folder of its parent only reads. Nobody is asked about its
// plan, and it is told to report it.
func TestPlanOfAReadOnlySubagentGivesNoAccess(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, planTurn())
	eng.EnableCaptainReactor().SetCoalesceWindow(time.Hour)
	root, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "root", ProviderID: provider.MockDriverID, ModelID: "mock-fast", WorktreePath: t.TempDir(), PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	child := sharedChild(t, eng, root.ID).Thread.ID
	waitUntil(t, 5*time.Second, func() bool {
		return len(mock.Sessions()) == 1 && len(mock.Sessions()[0].RecordedResolutions()) == 1
	}, "the subagent waits for an answer")
	if got := mock.Sessions()[0].RecordedResolutions()[0].Resolution; got["afterPlan"] != string(protocol.PermissionPlan) {
		t.Errorf("the subagent got %+v", got)
	}
	if reqs, _ := st.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: child}); len(reqs) != 0 {
		t.Errorf("the user is asked: %+v", reqs)
	}
	if th, _ := st.GetThread(ctx, child); th.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the subagent has %s", th.PermissionMode)
	}
}

// planCallAgain is what the agent tells of its call once more, with the
// arguments.
func planCallAgain(eng *Engine, threadID, itemID string, phase protocol.TurnItemPhase) {
	eng.handleProviderEvent(context.Background(), eng.session(threadID), provider.AgentEvent{Kind: provider.EventToolCallUpdate, ToolCallUpdate: &provider.ToolCallUpdateEvent{
		ItemID: itemID, ToolCallID: itemID, Kind: protocol.TurnItemToolCall, Phase: phase, ToolName: protocol.ToolExitPlan,
		InputJSON: `{"plan":"An older plan"}`, InputSummary: "An older plan",
	}})
}

// The arguments of a call and its plan are kept apart: neither replaces the
// other, for the apps that are open and for one that loads the chat later.
func TestPlanStaysAfterLaterUpdatesOfItsCall(t *testing.T) {
	ctx := t.Context()
	eng, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
	defer sub.Close()
	shown := func(when string, want protocol.PlanCall) {
		t.Helper()
		if got := planOf(t, st, th.ID); got != want {
			t.Errorf("%s the chat has %+v", when, got)
		}
		for deadline := time.After(5 * time.Second); ; {
			select {
			case ev := <-sub.Events():
				if ev.Delta == nil || ev.Delta.ToolActivity == nil || ev.Delta.ToolActivity.ItemID != "call-plan" {
					continue
				}
				live := ev.Delta.ToolActivity
				if got, _ := (protocol.TurnItem{ToolName: live.ToolName, Meta: live.Meta}).PlanCall(); got != want {
					t.Errorf("%s an open app gets %+v", when, got)
				}
				return
			case <-deadline:
				t.Fatalf("%s no update came", when)
			}
		}
	}
	planCallAgain(eng, th.ID, "call-plan", protocol.TurnPhaseRunning)
	shown("before the answer", protocol.PlanCall{Plan: planText})
	eng.planAnswered(ctx, eng.session(th.ID), req, protocol.RuntimeRequestResolution{Decision: "deny", Note: "Skip 1"})
	shown("with the answer", protocol.PlanCall{Plan: planText, Decision: "deny", Note: "Skip 1"})
	planCallAgain(eng, th.ID, "call-plan", protocol.TurnPhaseDone)
	shown("after the call", protocol.PlanCall{Plan: planText, Decision: "deny", Note: "Skip 1"})
	if input, err := st.ToolInput(ctx, th.ID, "call-plan"); err != nil || input != "" {
		t.Errorf("the plan is kept twice: %q, %v", input, err)
	}
}

// Nobody was asked about the plan of a subagent that only reads, so its call
// shows no answer.
func TestPlanNobodyWasAskedAboutHasNoAnswer(t *testing.T) {
	ctx := t.Context()
	eng, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	planCallAgain(eng, th.ID, "unasked", protocol.TurnPhaseRunning)
	req.ToolCallID = "unasked"
	eng.planAnswered(ctx, eng.session(th.ID), req, protocol.RuntimeRequestResolution{Decision: "allow"})
	planCallAgain(eng, th.ID, "unasked", protocol.TurnPhaseDone)
	item, err := st.GetTurnItem(ctx, "unasked")
	if err != nil {
		t.Fatal(err)
	}
	if plan, ok := item.PlanCall(); ok || len(item.Meta) > 0 {
		t.Errorf("the call shows %+v, meta %s", plan, item.Meta)
	}
}

// Claude Code has to know as it starts that it may get full access. One that
// doesn't, as access was raised while it planned, starts again for the next turn.
func TestFullAccessAfterAPlanGoesOnOnlyIfTheAgentKnewOfIt(t *testing.T) {
	for name, c := range map[string]struct {
		before string // the default access as the agent starts
		starts int
	}{"full before": {"full_access", 1}, "raised while it planned": {"supervised", 2}} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			eng, st, _ := newMockEngine(t)
			threadID := ""
			var starts []provider.SessionRequest // The turns are one after the other.
			agent := &startAdapter{MockAdapter: provider.NewMockAdapter(planTurn(), provider.MockTurnScript{TextChunks: []string{"next"}})}
			agent.starting = func(req provider.SessionRequest) { starts = append(starts, req) }
			eng.registry.Register(agent)
			access := func(mode string) {
				t.Helper()
				if _, err := st.UpdatePreferences(ctx, []byte(`{"defaultPermissions":"`+mode+`"}`)); err != nil {
					t.Fatal(err)
				}
			}
			ended := func(want int) bool {
				runs, _ := st.ListRuns(ctx, threadID)
				return len(slices.DeleteFunc(runs, func(r protocol.Run) bool { return r.Status != protocol.RunStatusCompleted })) == want
			}
			access(c.before)
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			threadID = th.ID
			plan := protocol.PermissionPlan
			if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &plan}); err != nil {
				t.Fatal(err)
			}
			req := openPlan(t, eng, st, th.ID)
			access("full_access")
			agent.SetScripts(provider.MockTurnScript{TextChunks: []string{"next"}}) // of a session that starts now
			if _, _, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return ended(1) }, "the planned work doesn't end")
			if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "next"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return ended(2) }, "the next turn doesn't end")
			if len(starts) != c.starts || !starts[len(starts)-1].MayHaveFull() || starts[0].FullAfterPlan != (c.starts == 1) {
				for _, req := range starts {
					t.Errorf("the agent started with %s, full after its plan: %v", req.PermissionMode, req.FullAfterPlan)
				}
			}
		})
	}
}

func pickedPlan(id string, access protocol.PermissionMode) protocol.RequestResolveParams {
	return protocol.RequestResolveParams{ID: id, Resolution: protocol.RuntimeRequestResolution{Decision: "allow", Access: access}}
}

// The access that was picked on the card is what the agent carries out the plan
// with, and what the thread has then, whatever it had or gets elsewhere meanwhile.
func TestAPlanIsCarriedOutWithThePickedAccess(t *testing.T) {
	const none, plan, ask, edits, full = protocol.PermissionMode(""), protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	for name, c := range map[string]struct {
		before, during, defaults, pick, thread protocol.PermissionMode
	}{
		"lower":                          {before: full, defaults: ask, pick: ask, thread: ask},
		"higher":                         {before: ask, defaults: ask, pick: full, thread: full},
		"the same":                       {before: edits, defaults: ask, pick: edits, thread: edits},
		"the default, which it follows":  {before: none, defaults: edits, pick: edits, thread: none},
		"not the default":                {before: none, defaults: full, pick: ask, thread: ask},
		"raised in another window":       {before: ask, during: full, defaults: ask, pick: ask, thread: ask},
		"lowered in another window":      {before: full, during: ask, defaults: ask, pick: edits, thread: edits},
		"in plan mode by default":        {before: none, defaults: plan, pick: full, thread: full},
		"changed to what was picked too": {before: ask, during: full, defaults: ask, pick: full, thread: full},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			eng, st, mock := newMockEngine(t, planTurn(), provider.MockTurnScript{TextChunks: []string{"more"}})
			if _, err := st.UpdatePreferences(ctx, []byte(`{"defaultPermissions":"`+string(c.defaults)+`"}`)); err != nil {
				t.Fatal(err)
			}
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: c.before})
			if err != nil {
				t.Fatal(err)
			}
			set := func(mode protocol.PermissionMode) {
				if _, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode}); err != nil {
					t.Fatal(err)
				}
			}
			if c.defaults != plan {
				set(plan)
			}
			req := openPlan(t, eng, st, th.ID)
			if c.during != "" {
				set(c.during)
			}
			if now, ok, err := eng.AnswerRequest(ctx, "yes", pickedPlan(req.ID, c.pick)); err != nil || !ok || now.AccessGiven != c.pick {
				t.Fatalf("answered %v, given %q, %v", ok, now.AccessGiven, err)
			}
			if now, ok, err := eng.AnswerRequest(ctx, "yes", pickedPlan(req.ID, c.pick)); err != nil || !ok || now.AccessGiven != "" {
				t.Errorf("sent again: answered %v, given %q, %v", ok, now.AccessGiven, err)
			}
			if got := mock.Sessions()[0].RecordedResolutions(); len(got) != 1 || got[0].Resolution["afterPlan"] != string(c.pick) {
				t.Errorf("the agent got %+v, want %s", got, c.pick)
			}
			if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != c.thread || now.PlanEntry != "" || now.AccessAfterPlan != "" {
				t.Errorf("the thread has %q (%q, then %q), want %q", now.PermissionMode, now.PlanEntry, now.AccessAfterPlan, c.thread)
			}
			if as := eng.liveSession(th.ID); as == nil || eng.hasMoreAccess(as) || as.access.State().Limit != c.pick || mock.Sessions()[0].StopCount() != 0 {
				t.Errorf("the agent's session isn't at %s, or was stopped", c.pick)
			}
			waitUntil(t, 5*time.Second, func() bool {
				now, _ := st.GetThread(ctx, th.ID)
				return !eng.HasActiveRun(th.ID) && !eng.threadBusy(now)
			}, "the work didn't go on")
			if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go on"}); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, func() bool { return len(mock.Sessions()[0].SentTurns()) == 2 }, "the next message started another agent")
		})
	}
}

// A change of the access while the picked one is on its way to the agent comes
// after the answer: the thread keeps it, and an agent that has more is stopped.
func TestAnAccessChangedAsAPickedOneIsHandedOverCounts(t *testing.T) {
	const plan, ask, edits, full = protocol.PermissionPlan, protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	for _, c := range []struct {
		later protocol.PermissionMode
		stops bool
	}{{ask, true}, {full, false}} {
		ctx := t.Context()
		eng, st, mock := newMockEngine(t, planTurn())
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: plan, AccessBeforePlan: ask})
		if err != nil {
			t.Fatal(err)
		}
		req := openPlan(t, eng, st, th.ID)
		as := eng.session(th.ID)
		eng.allowPlan(ctx, as, req, edits, func(after protocol.PermissionMode) error {
			if _, calls := eng.LivePermissionModes(th); calls != plan {
				t.Errorf("calls before confirmation have %s", calls)
			}
			as.access.Confirm(after)
			if _, picked := eng.LivePermissionModes(th); after != edits || picked != edits {
				t.Errorf("the agent gets %s, and its calls %s", after, picked)
			}
			_, err := st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &c.later})
			return err
		})
		if got := mock.Sessions()[0].StopCount() > 0; got != c.stops {
			t.Errorf("then %s: stopped %v", c.later, got)
		}
		if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != c.later {
			t.Errorf("then %s: the thread has %q", c.later, now.PermissionMode)
		}
	}
}

// What the agent can't have is refused before anything is answered: the plan
// goes on waiting, and can be carried out with another access.
func TestAPickedAccessThatTheAgentCannotHaveIsRefused(t *testing.T) {
	const ask, full = protocol.PermissionSupervised, protocol.PermissionFullAccess
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: ask})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	mock.Sessions()[0].SetPlanAccessProblem(full, "It was started without it.")
	if got := eng.WithPlanAccess(req)[0].FullAccessProblem; got != "It was started without it." {
		t.Errorf("the card says %q", got)
	}
	for _, p := range []protocol.RequestResolveParams{
		pickedPlan(req.ID, full),
		pickedPlan(req.ID, protocol.PermissionPlan),
		pickedPlan(req.ID, "everything"),
		{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "deny", Note: "no", Access: ask}},
	} {
		_, ok, err := eng.AnswerRequest(ctx, "", p)
		var why *protocol.RPCError
		if p.Resolution.Access == full && (!errors.As(err, &why) || why.Code != protocol.ErrCodePrecondition || !strings.Contains(why.Message, "It was started without it.")) {
			t.Errorf("full access: %v", err)
		} else if err == nil || ok {
			t.Errorf("%+v was taken", p.Resolution)
		}
	}
	if now, _ := st.GetRuntimeRequest(ctx, req.ID); now.Status != protocol.RequestStatusPending || len(mock.Sessions()[0].RecordedResolutions()) != 0 {
		t.Errorf("the plan is %s", now.Status)
	}
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan || now.AccessAfterPlan != ask {
		t.Errorf("the thread has %q, then %q", now.PermissionMode, now.AccessAfterPlan)
	}
	if _, ok, err := eng.AnswerRequest(ctx, "", pickedPlan(req.ID, ask)); err != nil || !ok {
		t.Errorf("another access: %v, %v", ok, err)
	}
	if got := eng.WithPlanAccess(protocol.RuntimeRequest{ThreadID: th.ID, Status: protocol.RequestStatusResolved, Kind: protocol.RequestKindPermission, ToolName: protocol.ToolExitPlan}); got[0].FullAccessProblem != "" {
		t.Error("an answered plan still names the problem")
	}
}

// A turn that began with Supervised can't get more, so the card offers none of it.
func TestAPlanOfASupervisedTurnOffersNoMore(t *testing.T) {
	const ask, edits, full = protocol.PermissionSupervised, protocol.PermissionAutoEdit, protocol.PermissionFullAccess
	ctx := t.Context()
	eng, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: ask})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	card := eng.WithPlanAccess(req)[0]
	for _, access := range []protocol.PermissionMode{ask, edits, full} {
		why := card.PlanAccessProblem(access)
		if (why == "") != (access == ask) {
			t.Errorf("the card says %q of %s", why, access)
		}
		if access == ask {
			continue
		}
		if _, ok, err := eng.AnswerRequest(ctx, "", pickedPlan(req.ID, access)); ok || err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: answered %v, %v, and the card says %q", access, ok, err, why)
		}
	}
	if _, ok, err := eng.AnswerRequest(ctx, "", pickedPlan(req.ID, ask)); err != nil || !ok {
		t.Errorf("supervised: %v, %v", ok, err)
	}
}

// A refused switch leaves no process waiting on the answered card.
func TestAPlanThatTheAgentRefusesSaysWhy(t *testing.T) {
	ctx := t.Context()
	retry := planTurn()
	retry.Requests[0].ID, retry.Requests[0].ToolCallID = "retry", "call-retry"
	eng, st, mock := newMockEngine(t, planTurn(), retry)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	as := eng.liveSession(th.ID)
	refusal := fmt.Errorf("%w: no such sandbox", provider.ErrUnsupported)
	mock.Sessions()[0].RefuseAnswers(refusal)
	if _, used, err := eng.AnswerRequest(ctx, "", pickedPlan(req.ID, protocol.PermissionFullAccess)); err != nil || used {
		t.Fatalf("refused plan used=%t, %v", used, err)
	}
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan || now.AccessAfterPlan != protocol.PermissionSupervised {
		t.Errorf("the thread has %q, then %q", now.PermissionMode, now.AccessAfterPlan)
	}
	if eng.liveSession(th.ID) != nil {
		t.Error("the agent is still waiting for its plan answer")
	}
	if got := planOf(t, st, th.ID); got != (protocol.PlanCall{Plan: planText, Decision: "allow", Problem: refusal.Error()}) {
		t.Errorf("the chat keeps %+v", got)
	}
	waitPumpDone(t, as)
	again := openPlan(t, eng, st, th.ID)
	if again.ID == req.ID || len(mock.Sessions()) != 2 {
		t.Fatal("the plan could not be submitted again on a fresh session")
	}
}

// An agent that doesn't confirm the picked access is stopped, as it still waits
// with a plan that was answered.
func TestAnAgentThatDoesNotConfirmThePickedAccessIsStopped(t *testing.T) {
	ctx := t.Context()
	eng, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, eng, st, th.ID)
	as := eng.liveSession(th.ID)
	mock.Sessions()[0].RefuseAnswers(provider.ErrPlanAccess)
	if now, used, err := eng.AnswerRequest(ctx, "", pickedPlan(req.ID, protocol.PermissionAutoEdit)); err != nil || used || now.AccessGiven != "" {
		t.Fatalf("undelivered plan used=%t, given %q, %v", used, now.AccessGiven, err)
	}
	if state := as.access.State(); !state.Stopping || state.Upper != protocol.PermissionAutoEdit || !as.ctrl.StopRequested() {
		t.Fatalf("unconfirmed change rolled back while the agent might have it: %+v", state)
	}
	waitUntil(t, 5*time.Second, func() bool {
		now, _ := st.GetThread(ctx, th.ID)
		return now.Status == protocol.ThreadStatusIdle && now.ActiveRunID == "" && !eng.HasActiveRun(th.ID)
	}, "the turn goes on")
	if eng.liveSession(th.ID) != nil {
		t.Error("the next message goes to the same process")
	}
	if now, _ := st.GetThread(ctx, th.ID); now.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the thread has %q", now.PermissionMode)
	}
	if got := planOf(t, st, th.ID).Problem; got != provider.ErrPlanAccess.Error() {
		t.Errorf("the card says %q", got)
	}
}
