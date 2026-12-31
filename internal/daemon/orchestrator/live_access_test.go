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
	e.allowPlan(ctx, as, func(after protocol.PermissionMode) error {
		if after != ask {
			t.Fatalf("stale plan grant %s", after)
		}
		if _, live := e.LivePermissionModes(th); live != protocol.PermissionPlan {
			t.Fatalf("grant before delivery: %s", live)
		}
		return provider.ErrRequestNotFound
	})
	if _, live := e.LivePermissionModes(th); live != protocol.PermissionPlan {
		t.Fatalf("refused grant: %s", live)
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
	e, st, _ := newMockEngine(t, planTurn())
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "T", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	req := openPlan(t, e, st, th.ID)
	th.ActiveRunID = req.RunID
	as := e.session(th.ID)
	e.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventPermissionMode, PermissionMode: protocol.PermissionPlan})
	if begun, live := e.LivePermissionModes(th); begun != protocol.PermissionPlan || live != begun {
		t.Fatalf("confirmed change: %q, %q", begun, live)
	}
	e.handleProviderEvent(ctx, as, provider.AgentEvent{Kind: provider.EventPermissionMode, PermissionMode: protocol.PermissionFullAccess})
	if begun, live := e.LivePermissionModes(th); begun != protocol.PermissionPlan || live != protocol.PermissionFullAccess || e.canSteer(th.ID, nil) {
		t.Fatalf("escape: %q, %q", begun, live)
	}
	th.ActiveRunID = "" // A held follow-up has no run row yet.
	if begun, live := e.LivePermissionModes(th); begun != protocol.PermissionPlan || live != protocol.PermissionFullAccess {
		t.Fatalf("follow-up lost the ceiling: %q, %q", begun, live)
	}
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
