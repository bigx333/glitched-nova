package server_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

type accessAdapter struct {
	*provider.MockAdapter
	asked chan protocol.PermissionMode
	reply chan error
}

type accessSession struct {
	provider.Session
	adapter *accessAdapter
	access  *provider.SessionAccess
}

func (a *accessAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	s, err := a.MockAdapter.StartSession(ctx, req, ctrl)
	return &accessSession{s, a, req.Access}, err
}

func (s *accessSession) LowerPermission(ctx context.Context, m protocol.PermissionMode) error {
	s.adapter.asked <- m
	select {
	case err := <-s.adapter.reply:
		if err == nil {
			s.access.Confirm(m)
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func newAccessAdapter() *accessAdapter {
	return &accessAdapter{provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}), make(chan protocol.PermissionMode, 2), make(chan error, 1)}
}

func TestRunningAccessWaitsForConfirmation(t *testing.T) {
	const full, ask = protocol.PermissionFullAccess, protocol.PermissionSupervised
	for _, tc := range []struct {
		name   string
		answer error
	}{
		{"confirmed", nil}, {"refused", provider.ErrUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			a := newAccessAdapter()
			srv := startTestServer(t, a)
			app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
			th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: full, InitialPrompt: "work"})
			if err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "turn didn't start")
			mode := ask
			done := make(chan error, 1)
			go func() {
				got, err := app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &mode})
				if err == nil && (got.PermissionMode != ask || (got.LivePermissionMode == ask) != (tc.answer == nil)) {
					t.Errorf("update: stored %q, live %q", got.PermissionMode, got.LivePermissionMode)
				}
				done <- err
			}()
			select {
			case m := <-a.asked:
				if m != ask {
					t.Fatalf("asked for %s", m)
				}
			case err := <-done:
				t.Fatalf("returned before the agent answered: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("no access request")
			}
			read, err := app.ThreadGet(ctx, th.ID)
			if err != nil || read.PermissionMode != ask || read.LivePermissionMode != full {
				t.Fatalf("while pending: %+v, %v", read, err)
			}
			a.reply <- tc.answer
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if tc.answer != nil {
				waitFor(t, func() bool {
					got, err := app.ThreadGet(ctx, th.ID)
					return err == nil && got.ActiveRunID == "" && got.PermissionMode == ask && got.LivePermissionMode == ""
				}, "a refused reduction left the agent working")
				return
			}
			list, err := app.ThreadList(ctx, protocol.ThreadListParams{})
			if err != nil || len(list.Threads) != 1 || list.Threads[0].LivePermissionMode != ask {
				t.Fatalf("list: %+v, %v", list, err)
			}
			r, err := app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "follow up"})
			if err != nil || r.Queued != nil {
				t.Fatalf("steer %+v, %v", r, err)
			}

			waitFor(t, func() bool { return len(a.Sessions()[0].RecordedSteers()) == 1 }, "confirmed session didn't get the steer")
			up := full
			if got, err := app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &up}); err != nil || got.LivePermissionMode != ask || len(a.asked) != 0 {
				t.Fatalf("raise: %+v, %v", got, err)
			}

			// A message itself can lower the thread before it is delivered.
			a.reply <- nil
			r, err = app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "read only", PermissionMode: protocol.PermissionPlan})
			if err != nil || r.Queued == nil || len(a.asked) != 1 || <-a.asked != protocol.PermissionPlan {
				t.Fatalf("lower with message: %+v, %v", r, err)
			}
		})
	}
}

func TestRunningAccessOfRemoteSubagent(t *testing.T) {
	ctx := t.Context()
	a := newAccessAdapter()
	hub, peer := startTestServer(t), startTestServer(t, a)
	app := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := app.HostAdd(ctx, protocol.HostAddParams{Name: "worker", Transport: protocol.HostTransportDirect, HTTPURL: peer.URL(), WSURL: peer.WSURL(), Token: peer.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	project, err := peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "there", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Parent", ProviderID: provider.MockDriverID, ModelID: "mock-sonnet", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := app.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, HostID: host.ID, ProjectID: project.ID, Title: "Task", Prompt: "inspect", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	id := draft.Thread.ID
	if _, err := app.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: id, Placement: protocol.SubagentPlacementFresh}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "remote turn didn't start")
	plan := protocol.PermissionPlan
	a.reply <- nil
	got, err := app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, PermissionMode: &plan})
	if err != nil || got.LivePermissionMode != plan || len(a.asked) != 1 {
		t.Fatalf("remote update: %+v, %v", got, err)
	}
}

func TestRunningAccessFollowsALowerDefault(t *testing.T) {
	ctx := t.Context()
	a := newAccessAdapter()
	srv := startTestServer(t, a)
	app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast", InitialPrompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "turn didn't start")
	a.reply <- nil
	if err := app.Call(ctx, protocol.MethodSettingsUpdate, protocol.SettingsUpdateParams{Patch: []byte(`{"defaultPermissions":"plan"}`)}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := app.ThreadGet(ctx, th.ID)
	if err != nil || got.PermissionMode != "" || got.LivePermissionMode != protocol.PermissionPlan || len(a.asked) != 1 {
		t.Fatalf("default update: %+v, %v", got, err)
	}
}

func TestRunningAccessLimitsTheCallingAgentAfterARaise(t *testing.T) {
	ctx := t.Context()
	a := newAccessAdapter()
	e := newAgentAccessEnvOn(t, startTestServer(t, a))
	th := e.thread(t, protocol.PermissionSupervised)
	if _, err := e.user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "work"}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "no turn")
	full := protocol.PermissionFullAccess
	if _, err := e.user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	agent := newAgentClient(t, e.srv, th.ID)
	create := protocol.ThreadCreateParams{ParentThreadID: th.ID, ProjectID: e.project.ID, Title: "next", ProviderID: provider.MockDriverID, ModelID: "mock-fast", WorktreeMode: "checkout", PermissionMode: full}
	_, err := agent.ThreadCreate(ctx, create)
	wantForbidden(t, "full access before the next turn", err)
	create.PermissionMode = protocol.PermissionSupervised
	_, err = agent.ThreadCreate(ctx, create)
	wantOK(t, "the calling run's own access", err)
}

func TestStopDuringMessageAccessChange(t *testing.T) {
	ctx := t.Context()
	a := newAccessAdapter()
	srv := startTestServer(t, a)
	app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess, InitialPrompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "turn didn't start")
	done := make(chan error, 1)
	go func() {
		_, err := app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "read only", PermissionMode: protocol.PermissionPlan})
		done <- err
	}()
	select {
	case <-a.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("no permission request")
	}
	stop, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	_, err = app.ThreadStop(stop, protocol.ThreadStopParams{ThreadID: th.ID})
	a.reply <- nil
	if err != nil {
		t.Fatal("Stop waited for access confirmation:", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error("already queued message was rejected:", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("send stuck after Stop")
	}
	waitFor(t, func() bool {
		got, err := app.ThreadGet(ctx, th.ID)
		return err == nil && got.ActiveRunID == ""
	}, "turn did not stop")
	if queue, err := srv.Store().ListQueuedMessages(ctx, th.ID); err != nil || len(queue) != 1 || queue[0].Text != "read only" {
		t.Fatalf("Stop must leave the message queued: %+v, %v", queue, err)
	}
	if len(a.Sessions()) != 1 || len(a.Sessions()[0].SentTurns()) != 1 || len(a.Sessions()[0].RecordedSteers()) != 0 {
		t.Fatal("message reached agent despite Stop")
	}
}

func TestMessageAccessWaitPreservesNewerChoice(t *testing.T) {
	ctx := t.Context()
	a := newAccessAdapter()
	srv := startTestServer(t, a)
	app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess, InitialPrompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "turn didn't start")
	done := make(chan error, 1)
	go func() {
		_, err := app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "read only", PermissionMode: protocol.PermissionPlan})
		done <- err
	}()
	select {
	case <-a.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("no mode request")
	}
	newer := protocol.PermissionAutoEdit
	if _, err := app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &newer}); err != nil {
		t.Fatal(err)
	}
	a.reply <- nil
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := app.ThreadGet(ctx, th.ID)
	if err != nil || got.PermissionMode != newer || got.LivePermissionMode != protocol.PermissionPlan {
		t.Fatalf("stored %q, live %q, err %v", got.PermissionMode, got.LivePermissionMode, err)
	}
	queue, err := srv.Store().ListQueuedMessages(ctx, th.ID)
	if err != nil || len(queue) != 1 || queue[0].Settings == nil || queue[0].Settings.PermissionMode != protocol.PermissionPlan || len(a.Sessions()[0].RecordedSteers()) != 0 {
		t.Fatalf("expected one queued Plan message: %+v, %v", queue, err)
	}
}

func TestLoweringMessageGetsItsOwnTurn(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply error
		raise bool
	}{
		{"confirmed", nil, false},
		{"stopped", provider.ErrUnsupported, false},
		{"approved plan raises access", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			a := newAccessAdapter()
			a.MockAdapter = provider.NewMockAdapter(planTurn())
			srv := startTestServer(t, a)
			app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
			th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess, InitialPrompt: "work"})
			if err != nil {
				t.Fatal(err)
			}
			var card protocol.RuntimeRequest
			waitFor(t, func() bool {
				requests, err := srv.Store().ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: th.ID, Status: protocol.RequestStatusPending})
				if err != nil || len(requests) != 1 {
					return false
				}
				card = requests[0]
				return true
			}, "no plan")
			a.reply <- tc.reply
			res, err := app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "read only", PermissionMode: protocol.PermissionPlan})
			if err != nil || res.Queued == nil || res.Queued.Text != "read only" {
				t.Fatalf("lowering message: %+v, %v", res, err)
			}
			if tc.reply == nil {
				answer := protocol.RuntimeRequestResolution{Decision: "deny"}
				if tc.raise {
					answer = protocol.RuntimeRequestResolution{Decision: "allow", Access: protocol.PermissionAutoEdit}
				}
				if _, err := app.RequestResolve(ctx, protocol.RequestResolveParams{ThreadID: th.ID, ID: card.ID, Resolution: answer}); err != nil {
					t.Fatal(err)
				}
			}
			var turns []provider.TurnInput
			var last *provider.MockSession
			waitFor(t, func() bool {
				turns = turns[:0]
				for _, s := range a.Sessions() {
					last = s
					turns = append(turns, s.SentTurns()...)
					if len(s.RecordedSteers()) != 0 {
						t.Fatal("lowering message steered")
					}
				}
				return len(turns) >= 2
			}, "queued message never started")
			if len(turns) != 2 || turns[1].Text != "read only" || turns[1].RunID == card.RunID || last.Request().Access.State().Upper != protocol.PermissionPlan {
				t.Fatalf("turns %+v, access %+v", turns, last.Request().Access.State())
			}
			if queue, err := srv.Store().ListQueuedMessages(ctx, th.ID); err != nil || len(queue) != 0 {
				t.Fatalf("queue after delivery: %+v, %v", queue, err)
			}
			if tc.raise {
				if got, err := app.ThreadGet(ctx, th.ID); err != nil || got.PermissionMode != protocol.PermissionAutoEdit {
					t.Fatalf("the plan did not keep its raise: %+v, %v", got, err)
				}
			}
		})
	}
}

// The running turn can end before the agent answers. Its process may still have
// the old access then, so the message gets another one.
func TestLoweringMessageDoesNotStartBeforeTheAnswer(t *testing.T) {
	ctx := t.Context()
	a := newAccessAdapter()
	srv := startTestServer(t, a)
	app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Busy", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess, InitialPrompt: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(a.Sessions()) == 1 && len(a.Sessions()[0].SentTurns()) == 1 }, "turn didn't start")
	first := a.Sessions()[0]
	done := make(chan error, 1)
	go func() {
		_, err := app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "read only", PermissionMode: protocol.PermissionPlan})
		done <- err
	}()
	select {
	case <-a.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("no mode request")
	}
	first.Emit(provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{Outcome: "settled"}})
	var second *provider.MockSession
	waitFor(t, func() bool {
		for _, s := range a.Sessions() {
			if turns := s.SentTurns(); s == first && len(turns) > 1 {
				t.Fatalf("the message went to a process that may have %s", s.Request().Access.State().Upper)
			} else if s != first && len(turns) == 1 && turns[0].Text == "read only" {
				second = s
			}
		}
		return second != nil
	}, "the message never started in a process of its own")
	if got := second.Request().Access.State(); got.Upper != protocol.PermissionPlan {
		t.Errorf("the message runs with %+v", got)
	}
	a.reply <- provider.ErrUnsupported // The old process ends, and only that.
	if err := <-done; err != nil {
		t.Error(err)
	}
	time.Sleep(200 * time.Millisecond)
	if len(second.SentTurns()) != 1 || second.Request().Access.State().Stopping {
		t.Error("the message's turn was sent again or stopped")
	}
}
