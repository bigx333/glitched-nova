package server_test

import (
	"errors"
	"slices"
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

// A new thread is only made on the machine where its parent was found. Another one
// can have a copy of that parent, with other access.
func TestAgentStartsAThreadWhereItsParentIs(t *testing.T) {
	ctx := t.Context()
	e, peer := newAgentAccessEnv(t), startTestServer(t)
	hosts, err := connectTo(t, e.srv, peer).HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatal(err)
	}
	hostID := hosts.Hosts[slices.IndexFunc(hosts.Hosts, func(h protocol.Host) bool { return h.Name == "peer" })].ID
	project, err := peer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "there", RootPath: initTempGitRepo(t), DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	own := e.thread(t, protocol.PermissionFullAccess)
	createOn(t, peer, protocol.ThreadCreateParams{ID: own.ID, PermissionMode: protocol.PermissionFullAccess})
	there := createOn(t, peer, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionSupervised})
	agent := newAgentClient(t, e.srv, own.ID)
	for _, to := range []protocol.ThreadCreateParams{{HostID: hostID}, {ProjectID: project.ID}} {
		to.Title, to.ProviderID, to.ModelID, to.PermissionMode = "New", provider.MockDriverID, "mock-fast", protocol.PermissionSupervised
		to.ParentThreadID = own.ID
		_, err := agent.ThreadCreate(ctx, to)
		wantRefusal(t, "a child on another machine", err, protocol.ErrCodeNotFound, own.ID)
		to.ParentThreadID = there.ID
		child, err := agent.ThreadCreate(ctx, to)
		if err != nil {
			t.Fatalf("a child on the machine of its parent: %v", err)
		}
		if th, err := peer.Store().GetThread(ctx, child.ID); err != nil || th.ParentThreadID != there.ID {
			t.Errorf("the child = %+v, %v", th, err)
		}
	}
	if children, err := peer.Store().ListThreadChildren(ctx, own.ID); err != nil || len(children) != 0 {
		t.Errorf("the copy has the children %+v, %v", children, err)
	}
}

// What crew sends to its Captain elsewhere doesn't go to a copy of that Captain
// that is here by now.
func TestCrewReachesNoCopyOfItsCaptain(t *testing.T) {
	ctx := t.Context()
	for method, params := range map[string]any{
		protocol.MethodMessageSend:  protocol.MessageSendParams{ThreadID: "thr_kirk", Text: "Hi"},
		protocol.MethodThreadNotify: protocol.ThreadNotifyParams{ThreadID: "thr_kirk", Summary: "Hi"},
		protocol.MethodThreadCreate: protocol.ThreadCreateParams{CaptainID: "thr_kirk", Title: "New", ProviderID: provider.MockDriverID, ModelID: "mock-fast"},
	} {
		t.Run(method, func(t *testing.T) {
			e := newAgentAccessEnv(t)
			own := e.thread(t, protocol.PermissionSupervised)
			if err := e.srv.Store().JoinCrew(ctx, own.ID, store.CrewCaptain{CaptainID: "thr_kirk", Title: "Kirk"}); err != nil {
				t.Fatal(err)
			}
			if p, ok := params.(protocol.ThreadCreateParams); ok {
				p.ParentThreadID = own.ID
				params = p
			}
			check, carryOut := agentCall(t, e.srv, own.ID, method, params)
			wantOK(t, "the check", check())
			createOn(t, e.srv, protocol.ThreadCreateParams{ID: "thr_kirk", PermissionMode: protocol.PermissionFullAccess})
			if err := carryOut(); (method == protocol.MethodMessageSend) != errors.Is(err, store.ErrNotFound) || method != protocol.MethodMessageSend && err != nil {
				t.Errorf("the call = %v", err)
			}
			msgs, err := e.srv.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: "thr_kirk"})
			if err != nil || len(msgs.Messages) != 0 || told(t, e.user, "thr_kirk", "Hi") != 0 {
				t.Errorf("the copy got %+v, %v", msgs, err)
			}
			if method == protocol.MethodThreadNotify { // It left the crew since.
				if _, err := e.srv.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM crew_captains`}}); err != nil {
					t.Fatal(err)
				}
				if err := carryOut(); !errors.Is(err, store.ErrNotFound) || told(t, e.user, "thr_kirk", "Hi") != 0 {
					t.Errorf("the call without a crew = %v", err)
				}
			}
			if method != protocol.MethodThreadCreate {
				return
			}
			children, err := e.srv.Store().ListThreadChildren(ctx, own.ID)
			if err != nil || len(children) != 1 {
				t.Fatalf("the children = %+v, %v", children, err)
			}
			if c, err := e.srv.Store().CrewCaptain(ctx, children[0].ID); err != nil || c.CaptainID != "thr_kirk" || c.Title != "Kirk" {
				t.Errorf("the Captain of the new thread = %+v, %v", c, err)
			}
		})
	}
}

// The Captain and the parent in the record of a crew thread are elsewhere, also if a
// copy of them is here. One that is here itself is in the crew.
func TestCrewKnowsACopyOfItsParent(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	st := e.srv.Store()
	own := e.thread(t, protocol.PermissionSupervised)
	crew := store.CrewCaptain{CaptainID: "thr_kirk", ParentThreadID: "thr_painter", Title: "Kirk"}
	if err := st.JoinCrew(ctx, own.ID, crew); err != nil {
		t.Fatal(err)
	}
	agent := newAgentClient(t, e.srv, own.ID)
	for _, id := range []string{crew.CaptainID, crew.ParentThreadID} {
		createOn(t, e.srv, protocol.ThreadCreateParams{ID: id, PermissionMode: protocol.PermissionFullAccess})
		_, err := agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Hi", MayAskUser: true})
		wantRefusal(t, "a message to a copy", err, protocol.ErrCodeNotFound, id)
		_, err = agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: id, Summary: "Hi"})
		wantOK(t, "a report for the hub to collect", err)
		if msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: id}); err != nil || len(msgs.Messages) != 0 || told(t, e.user, id, "Hi") != 0 {
			t.Errorf("the copy got %+v, %v", msgs, err)
		}
	}
	if reports, err := st.UnsentCrewReports(ctx); err != nil || len(reports) != 2 {
		t.Errorf("the hub can collect %+v, %v", reports, err)
	}
	if err := st.JoinCrew(ctx, crew.ParentThreadID, store.CrewCaptain{CaptainID: crew.CaptainID}); err != nil {
		t.Fatal(err)
	}
	_, err := agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: crew.ParentThreadID, Text: "Hi"})
	wantOK(t, "a message to the parent in the crew here", err)
}

// The hub reports to the parent of crew by its ID, so that is the caller, the Captain
// or one that is in the crew where it was found, wherever the new thread runs.
func TestCrewStartsUnderNoCopyOfCrew(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	own := createOn(t, f.hub, protocol.ThreadCreateParams{CaptainID: f.captain.ID, PermissionMode: protocol.PermissionFullAccess})
	stranger := createOn(t, f.hub, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionSupervised})
	agent := f.agent(t, own.ID)
	start := func(parentID, hostID string) (*protocol.Thread, error) {
		return agent.ThreadCreate(ctx, protocol.ThreadCreateParams{ParentThreadID: parentID, CaptainID: f.captain.ID, HostID: hostID, Kind: protocol.ThreadKindSubagent, Title: "New", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	}
	for name, id := range map[string]string{"the caller": own.ID, "the Captain": f.captain.ID, "crew": painter.ID} {
		th, err := start(id, painter.HostID)
		if err != nil {
			t.Fatalf("a child of %s: %v", name, err)
		}
		if link, err := f.hub.Store().CrewLink(ctx, th.ID); err != nil || link.ParentThreadID != id || link.CaptainID != f.captain.ID {
			t.Errorf("a child of %s = %+v, %v", name, link, err)
		}
	}
	createOn(t, f.hub, protocol.ThreadCreateParams{ID: painter.ID, PermissionMode: protocol.PermissionSupervised})
	for _, hostID := range []string{painter.HostID, ""} {
		_, err := start(stranger.ID, hostID)
		wantRefusal(t, "a child of a thread outside the crew on "+hostID, err, protocol.ErrCodeNotFound, stranger.ID)
	}
	// The crew thread itself counts, on its machine, and never the copy here.
	_, err := start(painter.ID, "")
	wantRefusal(t, "a child of a copy of crew", err, protocol.ErrCodeNotFound, painter.ID)
	th, err := start(painter.ID, painter.HostID)
	if err != nil {
		t.Fatalf("a child of crew that has a copy here: %v", err)
	}
	if _, err := f.vms[0].Store().GetThread(ctx, th.ID); err != nil {
		t.Errorf("it isn't on the machine of its parent: %v", err)
	}
}

// An agent directs no subagents of a thread on another host, whatever it may do.
func TestAgentDirectsNoSubagentsElsewhere(t *testing.T) {
	e, peer := newAgentAccessEnv(t), startTestServer(t)
	connectTo(t, e.srv, peer)
	own := e.thread(t, protocol.PermissionFullAccess)
	up := createOn(t, peer, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionFullAccess})
	for _, method := range []string{protocol.MethodSubagentDraft, protocol.MethodSubagentStart, protocol.MethodSubagentMessage} {
		check, _ := agentCall(t, e.srv, own.ID, method, map[string]any{"parentThreadId": up.ID, "ref": "helper", "prompt": "Help"})
		wantRefusal(t, method, check(), protocol.ErrCodeForbidden, "on another host")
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
	checkDraft, changeDraft := agentCall(t, e.srv, own.ID, protocol.MethodSubagentDraft, protocol.SubagentDraftParams{ParentThreadID: own.ID, Ref: path, Prompt: "Changed"})
	wantOK(t, "the check of the change", checkDraft())
	for _, change := range [][2]string{{helper.ID, path + "-before"}, {other.ID, path}} {
		if _, err := e.srv.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE subagent_states SET path = ? WHERE thread_id = ?`, Args: []any{change[1], change[0]}}}); err != nil {
			t.Fatal(err)
		}
	}
	wantOK(t, "the change", changeDraft())
	for id, prompt := range map[string]string{helper.ID: "Changed", other.ID: "Help"} {
		if th, err := e.srv.Store().GetThread(ctx, id); err != nil || th.Subagent.Prompt != prompt {
			t.Errorf("%s = %+v, %v", th.Title, th.Subagent, err)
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
	_, err = byPainter.MessageSend(ctx, protocol.MessageSendParams{ThreadID: mate, Text: "Hi", MayAskUser: true})
	wantOK(t, "a message to crew that it started", err)
	_, carryOut := agentCall(t, f.vms[1], painter.ID, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: mate, Text: "Mix the green"})
	createOn(t, f.vms[1], protocol.ThreadCreateParams{ID: mate, PermissionMode: protocol.PermissionFullAccess})
	wantOK(t, "a message to crew with a copy here by now", carryOut())
	if msgs, err := f.vms[1].Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: mate}); err != nil || len(msgs.Messages) != 0 {
		t.Errorf("the copy got %+v, %v", msgs, err)
	}
	_, err = newAgentClient(t, f.vms[2], mate).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: painter.ID, State: "final", Summary: "Mixed the red"})
	wantOK(t, "a report to the one that started it", err)
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, painter.ID, "Mixed the red") == 1 }, "the painter wasn't told")
	_, err = newAgentClient(t, f.vms[2], mate).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.kirk.ID, State: "final", Summary: "Found a brush"})
	wantOK(t, "a report to its Captain", err)
	f.waitKirkTold(t, "Found a brush")
	child, err := byPainter.ThreadCreate(ctx, protocol.ThreadCreateParams{ParentThreadID: painter.ID, CaptainID: f.kirk.ID, Title: "Child", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil || child.ParentThreadID != painter.ID || child.CaptainID != f.kirk.ID {
		t.Errorf("a child of it in the crew = %+v, %v", child, err)
	}
	_, err = byPainter.MessageSend(ctx, protocol.MessageSendParams{ThreadID: "thr_nobody", Text: "Hi", MayAskUser: true})
	wantRefusal(t, "a message to nobody", err, protocol.ErrCodeNotFound, "thr_nobody")
}
