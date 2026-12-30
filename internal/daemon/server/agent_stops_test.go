package server_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// An agent stops and archives what it may also send a message to, and its own
// children.
func TestAgentStopsOnlyWhatItMayDrive(t *testing.T) {
	for _, where := range []string{"local", "remote"} {
		t.Run(where, func(t *testing.T) {
			ctx := t.Context()
			e := newAgentAccessEnv(t)
			at := e.srv
			if where == "remote" {
				at = startTestServer(t)
				connectTo(t, e.srv, at)
			}
			create := func(srv *server.Server, title string, mode protocol.PermissionMode, p protocol.ThreadCreateParams) protocol.Thread {
				t.Helper()
				p.Title, p.PermissionMode, p.ProviderID, p.ModelID = title, mode, provider.MockDriverID, "mock-fast"
				th, err := srv.Store().CreateThread(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				return th
			}
			ends := func(c *client.Client, id string) map[string]error {
				_, archive := c.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true})
				_, stop := c.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: id})
				return map[string]error{"archive": archive, "stop": stop}
			}
			own := create(e.srv, "Own", protocol.PermissionSupervised, protocol.ThreadCreateParams{})
			agent := newAgentClient(t, e.srv, own.ID)

			free := create(at, "Free", protocol.PermissionFullAccess, protocol.ThreadCreateParams{})
			for what, err := range ends(agent, free.ID) {
				wantForbidden(t, what+" of a thread that may do more", err)
			}
			if th, err := at.Store().GetThread(ctx, free.ID); err != nil || th.Archived {
				t.Errorf("the thread = %+v, %v", th, err)
			}
			for what, err := range ends(e.user, free.ID) {
				wantOK(t, what+" by the user", err)
			}
			// On another machine a thread counts as one with full access, unless the
			// hub has a record of it.
			for what, err := range ends(agent, create(e.srv, "Low", protocol.PermissionPlan, protocol.ThreadCreateParams{}).ID) {
				wantOK(t, what+" of a thread that may do less", err)
			}
			for what, err := range ends(agent, create(e.srv, "Child", protocol.PermissionFullAccess, protocol.ThreadCreateParams{ParentThreadID: own.ID}).ID) {
				wantOK(t, what+" of its child", err)
			}

			captain := create(at, "Captain", protocol.PermissionSupervised, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
			worker := create(at, "Worker", protocol.PermissionFullAccess, protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, CaptainID: captain.ID, ParentThreadID: captain.ID})
			boss := newAgentClient(t, at, captain.ID)
			for what, err := range ends(boss, worker.ID) {
				wantOK(t, what+" of its crew", err)
			}
		})
	}
}

func TestAgentStopsNoSubagentsOfOthers(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	own, free := e.thread(t, protocol.PermissionSupervised), e.thread(t, protocol.PermissionFullAccess)
	sub, err := e.user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: free.ID, Title: "Helper", Prompt: "Help"})
	if err != nil {
		t.Fatal(err)
	}
	stop := func(threadID string) error {
		_, err := newAgentClient(t, e.srv, threadID).SubagentStop(ctx, protocol.SubagentStopParams{ParentThreadID: free.ID, Refs: []string{sub.Thread.ID}, Teardown: true})
		return err
	}
	wantForbidden(t, "stop by another thread", stop(own.ID))
	wantOK(t, "stop by their parent", stop(free.ID))
}

// Crew that doesn't run yet has no row in threads, and its Captain is known all
// the same.
func TestAgentArchivesNoCrewOfOthersThatStarts(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	p := crewParams("Painter")
	p.BaseBranch = "only-here"
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	archive := func(c *client.Client) error {
		_, err := c.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: res.Thread.ID, Value: true})
		return err
	}
	gemini, low := f.newCaptain(t, "Gemini"), protocol.PermissionSupervised
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: gemini.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	stranger := f.agent(t, gemini.ID)
	wantForbidden(t, "archive by another Captain", archive(stranger))
	_, err = stranger.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: res.Thread.ID})
	wantForbidden(t, "stop by another Captain", err)
	if got := f.places(t, f.captain.ID); len(got) != 1 {
		t.Errorf("crew = %v", got)
	}
	wantOK(t, "archive by its Captain", archive(f.agent(t, f.captain.ID)))
}

// The hub takes a thread out of a crew at once. The thread's own row still names
// the Captain until its machine has been told, and gives no rights by then.
func TestThreadThatLeavesACrewLosesItsRights(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	st := e.srv.Store()
	create := func(id string, mode protocol.PermissionMode) {
		t.Helper()
		if _, err := st.CreateCrewThread(ctx, id, protocol.ThreadCreateParams{Title: id, ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: mode}, store.CrewCaptain{CaptainID: "thr_kirk", Title: "Kirk"}); err != nil {
			t.Fatal(err)
		}
		if err := st.SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: "local", CaptainID: "thr_kirk", Title: id, ByHub: true}); err != nil {
			t.Fatal(err)
		}
	}
	create("thr_low", protocol.PermissionSupervised)
	create("thr_free", protocol.PermissionFullAccess)
	create("thr_mate", protocol.PermissionSupervised)
	stop := func(from, to string) error {
		_, err := newAgentClient(t, e.srv, from).ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: to})
		return err
	}
	wantOK(t, "a stop within the crew", stop("thr_low", "thr_free"))
	if err := st.LeaveCrewLink(ctx, "thr_low", "thr_kirk"); err != nil {
		t.Fatal(err)
	}
	wantForbidden(t, "a stop by one that has left", stop("thr_low", "thr_free"))
	_, err := newAgentClient(t, e.srv, "thr_low").CaptainCrewStart(ctx, crewParams("Painter"))
	wantForbidden(t, "a start of crew by it", err)
	wantOK(t, "a stop by one that has not", stop("thr_mate", "thr_free"))
	create("thr_copy", protocol.PermissionFullAccess)
	if err := st.SaveCrewLink(ctx, store.CrewLink{ThreadID: "thr_copy", HostID: "host_away", CaptainID: "thr_kirk", Title: "thr_copy", ByHub: true}); err != nil {
		t.Fatal(err)
	}
	// The call goes to that machine, which isn't there, and not to the copy here.
	wantRefusal(t, "a stop of one whose link names another machine", stop("thr_mate", "thr_copy"), protocol.ErrCodeNotFound, "host_away")
	if err := st.LeaveCrewLink(ctx, "thr_free", "thr_kirk"); err != nil {
		t.Fatal(err)
	}
	wantForbidden(t, "a stop of one that has left", stop("thr_mate", "thr_free"))
}

// The user takes a thread out of a crew while its start still goes on.
func TestCrewThatLeavesWhileItStartsIsOutOfReach(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	p := crewParams("Painter")
	p.BaseBranch = "only-here"
	res, err := f.agent.CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	id := res.Thread.ID
	if _, err := f.agent.ThreadGet(ctx, id); err != nil {
		t.Fatalf("its Captain doesn't reach it: %v", err)
	}
	if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: "host_away", CaptainID: f.kirk.ID, Title: "Painter", Leaving: true, ByHub: true}); err != nil {
		t.Fatal(err)
	}
	_, err = f.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: id})
	wantRefusal(t, "a stop", err, protocol.ErrCodeNotFound, "isn't crew")
	_, err = f.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true})
	wantRefusal(t, "an archive", err, protocol.ErrCodeNotFound, "isn't crew")
	if got := f.places(t, f.kirk.ID); len(got) != 0 {
		t.Errorf("crew = %v", got)
	}
	if launchByID(t, f.app, p.ID) == nil {
		t.Error("the start is gone")
	}
	// The user reaches the thread where the link says that it is.
	createOn(t, f.vms[0], protocol.ThreadCreateParams{ID: id})
	if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: f.kirk.HostID, CaptainID: f.kirk.ID, Title: "Painter", Leaving: true, ByHub: true}); err != nil {
		t.Fatal(err)
	}
	if th, err := f.app.ThreadGet(ctx, id); err != nil || th.ID != id {
		t.Errorf("the user gets %+v, %v", th, err)
	}
}

// What becomes known of a thread after it was looked up changes neither the check
// nor where the call goes.
func TestAgentStopsOnlyWhatWasLookedUp(t *testing.T) {
	for method, params := range map[string]func(id string) any{
		protocol.MethodThreadArchive: func(id string) any { return protocol.ThreadToggleParams{ID: id, Value: true} },
		protocol.MethodThreadStop:    func(id string) any { return protocol.ThreadStopParams{ThreadID: id} },
		protocol.MethodSubagentStop:  func(id string) any { return protocol.SubagentStopParams{ParentThreadID: id} },
		protocol.MethodMessageSend: func(id string) any {
			return protocol.MessageSendParams{ThreadID: id, Text: "Hi"}
		},
		protocol.MethodThreadNotify:   func(id string) any { return protocol.ThreadNotifyParams{ThreadID: id, Summary: "Hi"} },
		protocol.MethodThreadUpdate:   func(id string) any { return map[string]string{"id": id, "title": "Mine"} },
		protocol.MethodThreadCreate:   func(id string) any { return protocol.ThreadCreateParams{ParentThreadID: id, Title: "New"} },
		protocol.MethodCaptainCrewAdd: func(id string) any { return protocol.CaptainCrewParams{ThreadID: id} },
		protocol.MethodSubagentDraft: func(id string) any {
			return protocol.SubagentDraftParams{ParentThreadID: id, Title: "New", Prompt: "Hi"}
		},
		protocol.MethodSubagentStart:   func(id string) any { return protocol.SubagentStartParams{ParentThreadID: id, Ref: "x"} },
		protocol.MethodSubagentMessage: func(id string) any { return protocol.SubagentMessageParams{ParentThreadID: id, Ref: "x", Text: "Hi"} },
	} {
		t.Run(method, func(t *testing.T) {
			ctx := t.Context()
			e, peer := newAgentAccessEnv(t), startTestServer(t)
			create := func(srv *server.Server, p protocol.ThreadCreateParams) protocol.Thread {
				t.Helper()
				p.Title, p.ProviderID, p.ModelID = "Thread", provider.MockDriverID, "mock-fast"
				th, err := srv.Store().CreateThread(ctx, p)
				if err != nil {
					t.Fatal(err)
				}
				return th
			}
			own := create(e.srv, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, PermissionMode: protocol.PermissionSupervised})
			free := create(peer, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionFullAccess})
			p := params(free.ID)
			if add, ok := p.(protocol.CaptainCrewParams); ok {
				add.CaptainID = own.ID // Into any other crew, it is refused whatever the thread is.
				p = add
			}
			raw, err := protocol.MarshalParams(p)
			if err != nil {
				t.Fatal(err)
			}
			call := func() (check, carryOut func() error) {
				return e.srv.ResolveTargets(ctx, own.ID, protocol.Request{Method: method, Params: raw})
			}

			notFound := func(err error) bool {
				if method == protocol.MethodThreadCreate {
					return err != nil && strings.Contains(err.Error(), "not found")
				}
				return errors.Is(err, store.ErrNotFound)
			}
			check, carryOut := call()
			app := connectTo(t, e.srv, peer)
			if _, err := app.ThreadGet(ctx, free.ID); err != nil {
				t.Fatalf("the thread isn't found now: %v", err)
			}
			if err := check(); !notFound(err) {
				t.Errorf("the check of an unknown thread = %v", err)
			}
			if err := carryOut(); !notFound(err) {
				t.Errorf("the call = %v", err)
			}

			check, _ = call()
			create(e.srv, protocol.ThreadCreateParams{ID: free.ID, Kind: protocol.ThreadKindSubagent, ParentThreadID: own.ID, CaptainID: own.ID})
			if err := check(); err == nil || !strings.Contains(err.Error(), "may do more than you") && !strings.Contains(err.Error(), "on another host") {
				t.Errorf("the check after a copy turned up here = %v", err)
			}
			if th, err := peer.Store().GetThread(ctx, free.ID); err != nil || th.Archived || th.Title != free.Title {
				t.Errorf("the thread = %+v, %v", th, err)
			}
		})
	}
}

// A thread on another machine is the child of one that both the hub and that
// machine call its parent.
func TestAgentStopsItsChildElsewhere(t *testing.T) {
	ctx := t.Context()
	e, peer := newAgentAccessEnv(t), startTestServer(t)
	app := connectTo(t, e.srv, peer)
	hosts, err := app.HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatal(err)
	}
	hostID := hosts.Hosts[slices.IndexFunc(hosts.Hosts, func(h protocol.Host) bool { return h.Name == "peer" })].ID
	own, err := e.srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Own", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := app.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: own.ID, Title: "Child", Prompt: "Help", HostID: hostID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	id := draft.Thread.ID
	if _, err := app.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: own.ID, Ref: id, Placement: protocol.SubagentPlacementShared}); err != nil {
		t.Fatal(err)
	}
	low := protocol.PermissionSupervised
	if _, err := app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: own.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	sql := func(srv *server.Server, text string) {
		t.Helper()
		if _, err := srv.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, srv := range []*server.Server{e.srv, peer} { // A shared workspace made it read-only.
		sql(srv, `UPDATE threads SET permission_mode = 'full_access' WHERE id = '`+id+`'`)
	}
	stop := func(by string) error {
		_, err := newAgentClient(t, e.srv, by).ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: id})
		return err
	}
	wantOK(t, "a stop by the parent", stop(own.ID))
	other := e.thread(t, protocol.PermissionSupervised)
	sql(peer, `UPDATE subagent_states SET parent_thread_id = '`+other.ID+`'`)
	wantForbidden(t, "a stop by one that only the hub calls the parent", stop(own.ID))
	wantForbidden(t, "a stop by one that only its machine calls the parent", stop(other.ID))
}
