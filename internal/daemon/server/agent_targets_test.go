package server_test

import (
	"errors"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func createOn(t *testing.T, srv *server.Server, p protocol.ThreadCreateParams) protocol.Thread {
	t.Helper()
	p.Title, p.ProviderID, p.ModelID = "Thread", provider.MockDriverID, "mock-fast"
	th, err := srv.Store().CreateThread(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func agentCall(t *testing.T, srv *server.Server, own, method string, params any) (check, carryOut func() error) {
	t.Helper()
	raw, err := protocol.MarshalParams(params)
	if err != nil {
		t.Fatal(err)
	}
	return srv.ResolveTargets(t.Context(), own, protocol.Request{Method: method, Params: raw})
}

// A message to an unknown thread is no question for the user, even if one with
// its ID is here by the time the call is refused.
func TestAnUnknownThreadIsNoQuestionForTheUser(t *testing.T) {
	e := newAgentAccessEnv(t)
	own := e.thread(t, protocol.PermissionSupervised)
	check, _ := agentCall(t, e.srv, own.ID, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: "thr_late", Text: "Hi", MayAskUser: true})
	createOn(t, e.srv, protocol.ThreadCreateParams{ID: "thr_late", PermissionMode: protocol.PermissionFullAccess})
	if err := check(); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the message = %v", err)
	}
}

// A thread whose parent was found on another machine doesn't end up under a copy of
// that parent that is here by now.
func TestAgentStartsNothingUnderACopy(t *testing.T) {
	for _, kind := range []protocol.ThreadKind{protocol.ThreadKindSubagent, protocol.ThreadKindThread} {
		t.Run(string(kind), func(t *testing.T) {
			ctx := t.Context()
			e, peer := newAgentAccessEnv(t), startTestServer(t)
			connectTo(t, e.srv, peer)
			own := e.thread(t, protocol.PermissionFullAccess)
			up := createOn(t, peer, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionFullAccess})
			check, carryOut := agentCall(t, e.srv, own.ID, protocol.MethodThreadCreate, protocol.ThreadCreateParams{ParentThreadID: up.ID, Title: "New", Kind: kind, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			wantOK(t, "the check", check())
			createOn(t, e.srv, protocol.ThreadCreateParams{ID: up.ID, PermissionMode: protocol.PermissionFullAccess})
			if err := carryOut(); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the start = %v", err)
			}
			if children, err := e.srv.Store().ListThreadChildren(ctx, up.ID); err != nil || len(children) != 0 {
				t.Errorf("the copy has the children %+v, %v", children, err)
			}
		})
	}
}

// The subagent that was checked is the one that starts, whatever has its name by
// then.
func TestAgentStartsTheSubagentThatWasChecked(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	own := e.thread(t, protocol.PermissionSupervised)
	draft := func(title string) protocol.Thread {
		t.Helper()
		res, err := e.user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: own.ID, Title: title, Prompt: "Help", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		return res.Thread
	}
	helper, other := draft("Helper"), draft("Other")
	path := helper.Subagent.Path
	check, carryOut := agentCall(t, e.srv, own.ID, protocol.MethodSubagentStart, map[string]any{"parentThreadId": own.ID, "threadId": path, "placement": protocol.SubagentPlacementShared})
	wantOK(t, "the check", check())
	for _, change := range [][2]string{{helper.ID, path + "-before"}, {other.ID, path}} {
		if _, err := e.srv.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE subagent_states SET path = ? WHERE thread_id = ?`, Args: []any{change[1], change[0]}}}); err != nil {
			t.Fatal(err)
		}
	}
	wantOK(t, "the start", carryOut())
	for id, draft := range map[string]bool{helper.ID: false, other.ID: true} {
		th, err := e.srv.Store().GetThread(ctx, id)
		if err != nil || (th.Subagent.Status == protocol.SubagentStatusDraft) != draft {
			t.Errorf("%s = %+v, %v", th.Title, th.Subagent, err)
		}
	}
	_, err := newAgentClient(t, e.srv, own.ID).SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: own.ID, Ref: "nobody", Prompt: "Help"})
	wantRefusal(t, "a change of an unknown draft", err, protocol.ErrCodeNotFound, "nobody")
}

// A VM knows only its own threads, and only the hub can bring what its crew sends
// to the others.
func TestCrewOnAVMReachesCrewElsewhere(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	byPainter := newAgentClient(t, f.vms[1], painter.ID)
	started, err := byPainter.CaptainCrewStart(ctx, crewParams("Mate"))
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, "crew_Mate", protocol.LaunchDone)
	mate := started.Thread.ID
	for who, id := range map[string]string{"its Captain": f.kirk.ID, "crew that it started": mate} {
		_, err := byPainter.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Hi", MayAskUser: true})
		wantOK(t, "a message to "+who, err)
	}
	_, err = newAgentClient(t, f.vms[2], mate).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: painter.ID, State: "final", Summary: "Mixed the red"})
	wantOK(t, "a report to the one that started it", err)
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, painter.ID, "Mixed the red") == 1 }, "the painter wasn't told")
	child, err := byPainter.ThreadCreate(ctx, protocol.ThreadCreateParams{ParentThreadID: painter.ID, CaptainID: f.kirk.ID, Title: "Child", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil || child.ParentThreadID != painter.ID {
		t.Errorf("a child of it in the crew = %+v, %v", child, err)
	}
	_, err = byPainter.MessageSend(ctx, protocol.MessageSendParams{ThreadID: "thr_nobody", Text: "Hi", MayAskUser: true})
	wantRefusal(t, "a message to nobody", err, protocol.ErrCodeNotFound, "thr_nobody")
}
