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
