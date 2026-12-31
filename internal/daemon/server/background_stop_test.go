package server_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

type backgroundAdapter struct {
	*provider.MockAdapter
}

func (a backgroundAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return nil, err
	}
	return backgroundSession{s.(*provider.MockSession)}, nil
}

type backgroundSession struct {
	*provider.MockSession
}

func (s backgroundSession) StopBackground(ctx context.Context, id string) error {
	if id == "suite" {
		s.Emit(provider.AgentEvent{Kind: provider.EventBackgroundWork, BackgroundWork: []provider.BackgroundWork{otherBackgroundTask}})
	}
	return nil
}

var otherBackgroundTask = provider.BackgroundWork{StopID: "build", Name: "build", Started: time.Now()}

func TestStopRemoteBackgroundTask(t *testing.T) {
	ctx := t.Context()
	agent := backgroundAdapter{provider.NewMockAdapter(provider.MockTurnScript{
		TextChunks: []string{"Running."},
		Background: []provider.BackgroundWork{{StopID: "suite", Name: "tests", Started: time.Now()}, otherBackgroundTask},
	})}
	f := newCrewFixture(t, 1, agent)
	close(f.adapter.gate)
	th := f.spawn(t, crewParams("Painter"))
	listed := func(n int) bool {
		got, err := f.app.ThreadGet(ctx, th.ID)
		return err == nil && got.Status == protocol.ThreadStatusBackground && len(got.Background) == n && got.Background[n-1].StopID == "build" && (n == 1 || got.Background[0].StopID == "suite")
	}
	eventually(t, 10*time.Second, func() bool { return listed(2) }, "hub did not relay the stop handle")
	p := protocol.ThreadStopBackgroundParams{ThreadID: th.ID, StopID: "suite"}
	if err := f.app.Call(ctx, protocol.MethodThreadStopBackground, p, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { return listed(1) }, "hub did not relay the stop or the updated list")
}

// An app that sends a stop again must not stop what began in between.
func TestRepeatedRemoteStopLeavesTheNextRun(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1, provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}))
	close(f.adapter.gate)
	th := f.spawn(t, crewParams("Painter"))
	running := func() string {
		got, err := f.vms[0].Store().GetThread(ctx, th.ID)
		if err != nil || got.Status != protocol.ThreadStatusWorking {
			return ""
		}
		return got.ActiveRunID
	}
	stop := func(commandID string) {
		t.Helper()
		if err := f.app.CallWithCommandID(ctx, protocol.MethodThreadStop, commandID, protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}, nil); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, 10*time.Second, func() bool { return running() != "" }, "the crew doesn't run")
	stop("same")
	if run := running(); run != "" {
		t.Fatalf("run %s goes on after the teardown", run)
	}
	if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "next"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { return running() != "" }, "the next run didn't start")
	next := running()
	stop("same")
	if got, err := f.vms[0].Store().GetRun(ctx, next); err != nil || got.CompletedAt != nil || got.Error != "" || running() != next {
		t.Errorf("the repeated stop left the next run %s (%q), %v", got.Status, got.Error, err)
	}
	stop("") // As between machines of which one doesn't know the ID.
	if got, err := f.vms[0].Store().GetRun(ctx, next); err != nil || got.Status != protocol.RunStatusInterrupted {
		t.Errorf("a stop without an ID left the run %s, %v", got.Status, err)
	}
}
