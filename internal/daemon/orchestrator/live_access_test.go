package orchestrator

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestPlanDeliveryOrdersAccessSaves(t *testing.T) {
	ctx := t.Context()
	e, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionPlan, AccessBeforePlan: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, e, st, th.ID)
	// Hold precisely the lock AnswerRequest keeps until the agent answers.
	_, release, err := e.lockRequest(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	ask := protocol.PermissionSupervised
	change := protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &ask}
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = e.SaveThreadSettings(wait, change)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("access was saved during plan delivery: %v", err)
	}
	if _, err := e.SaveThreadSettings(ctx, change); err != nil {
		t.Fatal(err)
	}
	as := e.session(th.ID)
	e.allowPlan(ctx, as, req, "", func(after protocol.PermissionMode) error {
		if after != ask {
			t.Fatalf("stale plan grant %s", after)
		}
		if possible, calls := e.LivePermissionModes(th); possible != ask || calls != protocol.PermissionPlan {
			t.Fatalf("before confirmation: possible %s, calls %s", possible, calls)
		}
		as.access.Confirm(ask)
		if _, live := e.LivePermissionModes(th); live != ask {
			t.Fatalf("confirmed access: %s", live)
		}
		e.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventPermissionMode, PermissionMode: ask})
		if !e.canSteer(th.ID, nil) {
			t.Fatal("early mode report stopped the turn")
		}
		return provider.ErrRequestNotFound
	})
	if !as.access.State().Stopping || !as.ctrl.StopRequested() {
		t.Fatal("the undelivered plan left the session usable")
	}
}

func TestPlanCannotUseNextTurnRaise(t *testing.T) {
	ctx := t.Context()
	e, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, e, st, th.ID)
	full := protocol.PermissionFullAccess
	if _, err := e.SaveThreadSettings(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	e.deliverRequestResolution(ctx, th.ID, req.ID, protocol.RuntimeRequestResolution{Decision: "allow"})
	if got := mock.Sessions()[0].RecordedResolutions(); len(got) != 1 || got[0].Resolution["afterPlan"] != string(protocol.PermissionSupervised) {
		t.Fatalf("plan consumed a raise: %+v", got)
	}
}

func TestProviderModeEscapeStopsSteering(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	// Drive events by hand so the pump cannot remove the stopping process
	// before we check what the app sees while it exits.
	th.ActiveRunID = "run"
	ctrl := provider.NewTurnControl(ctx)
	as := &activeSession{
		threadID: th.ID, activeRunID: th.ActiveRunID, providerID: th.ProviderID,
		session: &provider.MockSession{}, ctrl: ctrl, access: provider.NewSessionAccess(th.PermissionMode, ctrl),
	}
	e := &Engine{
		store: st, hub: NewEventPubSub(0), nowFn: time.Now, registry: provider.NewRegistry(provider.NewMockAdapter()),
		sessions: map[string]*activeSession{th.ID: as},
	}
	defer e.hub.Close()
	e.turnModes.Store(th.ActiveRunID, as.access)
	as.access.Report(protocol.PermissionPlan)
	// The process confirms Plan then reports Auto-edit before the engine
	// receives either event. The stale Plan event must not hide a breach.
	if begun, live := e.LivePermissionModes(th); begun != protocol.PermissionPlan || live != begun || !e.canSteer(th.ID, nil) {
		t.Fatalf("confirmed change: %q, %q", begun, live)
	}
	as.access.Report(protocol.PermissionAutoEdit)
	if _, live := e.LivePermissionModes(th); live != protocol.PermissionAutoEdit || e.canSteer(th.ID, nil) || !ctrl.StopRequested() {
		t.Fatalf("before event delivery: %q", live)
	}
	e.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventPermissionMode, PermissionMode: protocol.PermissionPlan})
	e.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventPermissionMode, PermissionMode: protocol.PermissionAutoEdit})
	if begun, live := e.LivePermissionModes(th); begun != protocol.PermissionPlan || live != protocol.PermissionAutoEdit || e.canSteer(th.ID, nil) {
		t.Fatalf("escape: %q, %q", begun, live)
	}
	th.ActiveRunID = "" // A held follow-up has no run row yet.
	if begun, live := e.LivePermissionModes(th); begun != protocol.PermissionPlan || live != protocol.PermissionAutoEdit {
		t.Fatalf("follow-up lost the ceiling: %q, %q", begun, live)
	}
}

func TestLoweringMessageWaitsEvenAfterConfirmation(t *testing.T) {
	e := newQueueEnv(t, openTestStore(t), runsOn)
	e.start()
	msg := e.send(protocol.MessageSendParams{Text: "read only", PermissionMode: protocol.PermissionPlan})
	if msg == nil {
		t.Fatal("a lowering message must be queued")
	}
	e.eng.session(e.thread).access.Confirm(protocol.PermissionPlan)
	// A concurrent drain finds a busy turn with exactly the right access.
	// It must still leave the message for its own turn.
	defer e.eng.threadLocks.Lock(e.thread)()
	e.eng.sendQueuedLocked(t.Context(), "", *msg)
	left, err := e.st.ListQueuedMessages(t.Context(), e.thread)
	if err != nil || len(left) != 1 || left[0].ID != msg.ID {
		t.Fatalf("automatic drain steered a lowering message: %+v, %v", left, err)
	}
}

func TestAccessStopDrainsProviderTurnWithoutARun(t *testing.T) {
	ctx, st, eng, as, th, _ := settledFirstRun(t)
	eng.handleProviderEvent(ctx, as, providerTurnStart())
	res, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "read only", PermissionMode: protocol.PermissionPlan})
	if err != nil || res.Queued == nil {
		t.Fatalf("follow-up did not hold the lowering message: %+v, %v", res, err)
	}
	// The provider leaves Plan before its first output opens a run.
	as.access.Report(protocol.PermissionPlan)
	as.access.Report(protocol.PermissionFullAccess)
	waitPumpDone(t, as)
	waitUntil(t, 5*time.Second, func() bool {
		left, err := st.ListQueuedMessages(ctx, th.ID)
		return err == nil && len(left) == 0 && runCount(t, ctx, st, th.ID) == 2
	}, "access stop left the queue behind a follow-up")
}

func TestRunStartReportsLiveAccess(t *testing.T) {
	for _, notification := range []bool{false, true} {
		ctx, st, eng, th := newSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true})
		const mode = protocol.PermissionAutoEdit
		if _, err := st.UpdatePreferences(ctx, []byte(`{"defaultPermissions":"auto_edit"}`)); err != nil {
			t.Fatal(err)
		}
		sub := eng.Hub().Subscribe(EventFilter{ThreadID: th.ID})
		defer sub.Close()
		var err error
		if notification {
			_, err = eng.sendWithoutUserMessage(ctx, th.ID, "wake", nil, "auto", queuedMessageModeNotification)
		} else {
			_, err = eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "hello"})
		}
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.After(5 * time.Second)
		for {
			select {
			case event := <-sub.Events():
				if event.Delta == nil || event.Delta.Kind != protocol.DeltaRunStart {
					continue
				}
				if start := event.Delta.RunStart; start == nil || start.LivePermissionMode != mode {
					t.Fatalf("notification %t: start %+v", notification, start)
				}
			case <-deadline:
				t.Fatal("no run start")
			}
			break
		}
	}
}

func TestUnappliedPermissionIsDismissed(t *testing.T) {
	ctx, st, eng, th := startSteerSplitThread(t, provider.MockTurnScript{WaitUntilStopped: true})
	waitUntil(t, 5*time.Second, func() bool { return eng.hasLiveSession(th.ID) }, "no agent")
	// The card reached the app, but the agent cannot take the approval.
	req := protocol.RuntimeRequest{ID: "unavailable", Kind: protocol.RequestKindPermission, ToolName: "Edit", Title: "Edit file"}
	eng.handleAgentRequest(ctx, sessionFor(t, eng, th.ID), req, time.Now())
	got, used, err := eng.AnswerRequest(ctx, "", protocol.RequestResolveParams{ID: req.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "always"}})
	if err != nil || used || got.Status != protocol.RequestStatusDismissed {
		t.Fatalf("answer used %t, status %s, err %v", used, got.Status, err)
	}
	saved, err := st.GetRuntimeRequest(ctx, req.ID)
	if err != nil || saved.Status != protocol.RequestStatusDismissed || saved.Resolution == nil || saved.Resolution.Decision != "dismiss" {
		t.Fatalf("stored %+v, err %v", saved, err)
	}
}

func TestPlanPickAboveRunningAccessIsRefused(t *testing.T) {
	ctx := t.Context()
	e, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, e, st, th.ID)
	full := protocol.PermissionFullAccess
	if _, err := e.SaveThreadSettings(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	_, answered, err := e.AnswerRequest(ctx, "", pickedPlan(req.ID, full))
	var why *protocol.RPCError
	if answered || !errors.As(err, &why) || why.Code != protocol.ErrCodePrecondition || why.Message == "" {
		t.Fatalf("answered %t, error %v", answered, err)
	}
	if got, err := st.GetRuntimeRequest(ctx, req.ID); err != nil || got.Status != protocol.RequestStatusPending || len(mock.Sessions()[0].RecordedResolutions()) != 0 {
		t.Fatalf("plan changed despite refusal: %s, %v", got.Status, err)
	}
	mock.Sessions()[0].SetPlanAccessProblem(full, "Unavailable in this session.")
	if got := planAccessProblem(e.session(th.ID), full); got != "Unavailable in this session." {
		t.Fatalf("the turn limit hid the agent's reason: %q", got)
	}
}

func TestPlanPickDoesNotAnnounceLowerAccessUntilDelivered(t *testing.T) {
	const full, ask = protocol.PermissionFullAccess, protocol.PermissionSupervised
	ctx := t.Context()
	e, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: full})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, e, st, th.ID)
	th.ActiveRunID = req.RunID
	e.allowPlan(ctx, e.session(th.ID), req, ask, func(after protocol.PermissionMode) error {
		begun, running := e.LivePermissionModes(th)
		if after != ask || begun != full || running != ask {
			t.Fatalf("during delivery: answer %q, upper bound %q, agent limit %q", after, begun, running)
		}
		return nil
	})
	if begun, running := e.LivePermissionModes(th); begun != ask || running != ask {
		t.Fatalf("confirmed: %q, %q", begun, running)
	}
}

func TestPlanPickNoLongerAvailableAtDelivery(t *testing.T) {
	ctx := t.Context()
	e, st, mock := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionAutoEdit})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, e, st, th.ID)
	// The card was accepted, but the agent reported a lower mode before delivery.
	e.session(th.ID).access.Report(protocol.PermissionSupervised)
	e.handleProviderEvent(ctx, e.session(th.ID), provider.AgentEvent{Kind: provider.EventPermissionMode, PermissionMode: protocol.PermissionSupervised})
	e.deliverRequestResolution(ctx, th.ID, req.ID, pickedPlan(req.ID, protocol.PermissionAutoEdit).Resolution)
	waitUntil(t, 5*time.Second, func() bool { return !e.HasActiveRun(th.ID) }, "agent still waiting for the answered plan")
	if len(mock.Sessions()[0].RecordedResolutions()) != 0 || planOf(t, st, th.ID).Problem == "" {
		t.Error("expected a refusal with a reason, without releasing the plan")
	}
}
