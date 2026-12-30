package server_test

import (
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// An agent stops, archives and removes what it may also send a message to, and
// its own children.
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
			member := protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: worker.ID}
			_, err := agent.CaptainCrewRemove(ctx, member)
			wantForbidden(t, "removal from another Captain's crew", err)
			if th, err := at.Store().GetThread(ctx, worker.ID); err != nil || th.CaptainID != captain.ID {
				t.Errorf("the worker = %+v, %v", th, err)
			}
			boss := newAgentClient(t, at, captain.ID)
			for what, err := range ends(boss, worker.ID) {
				wantOK(t, what+" of its crew", err)
			}
			_, err = boss.CaptainCrewRemove(ctx, member)
			wantOK(t, "removal of its crew", err)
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
	if err := st.LeaveCrewLink(ctx, "thr_free", "thr_kirk"); err != nil {
		t.Fatal(err)
	}
	wantForbidden(t, "a stop of one that has left", stop("thr_mate", "thr_free"))
}

func TestAgentPutsThreadsOnlyIntoItsOwnCrew(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	st := e.srv.Store()
	create := func(title string, p protocol.ThreadCreateParams) protocol.Thread {
		t.Helper()
		p.Title, p.ProjectID, p.ProviderID, p.ModelID, p.PermissionMode = title, e.project.ID, provider.MockDriverID, "mock-fast", protocol.PermissionSupervised
		th, err := st.CreateThread(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	captain := create("Captain", protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
	other := create("Other", protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
	mate, stranger := create("Mate", protocol.ThreadCreateParams{CaptainID: captain.ID}), create("Stranger", protocol.ThreadCreateParams{})
	theirs, alone := create("Theirs", protocol.ThreadCreateParams{CaptainID: other.ID}), create("Alone", protocol.ThreadCreateParams{})
	start := func(from protocol.Thread, captainID string) error {
		_, err := newAgentClient(t, e.srv, from.ID).ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "New", ProjectID: e.project.ID, CaptainID: captainID, WorktreeMode: "checkout"})
		return err
	}
	// All have the same access, so they may all send each other messages.
	wantForbidden(t, "a thread into a crew that its creator isn't in", start(stranger, captain.ID))
	wantForbidden(t, "a thread into another Captain's crew", start(other, captain.ID))
	wantOK(t, "a thread into the creator's crew", start(mate, captain.ID))
	wantOK(t, "a thread into the Captain's own crew", start(captain, captain.ID))

	add := func(from, th protocol.Thread, captainID string) error {
		_, err := newAgentClient(t, e.srv, from.ID).CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captainID, ThreadID: th.ID})
		return err
	}
	wantForbidden(t, "adding to a crew that isn't its own", add(stranger, alone, captain.ID))
	wantForbidden(t, "taking a thread out of another crew", add(captain, theirs, captain.ID))
	wantOK(t, "adding a thread without a crew", add(captain, alone, captain.ID))
}

// The hub may know nothing of a crew on another machine but the way there. That
// machine decides whether an agent can have a thread.
func TestAgentTakesNoThreadOutOfACrewElsewhere(t *testing.T) {
	ctx := t.Context()
	e, there := newAgentAccessEnv(t), startTestServer(t)
	connectTo(t, e.srv, there)
	create := func(srv *server.Server, title string, p protocol.ThreadCreateParams) protocol.Thread {
		t.Helper()
		p.Title, p.ProviderID, p.ModelID, p.PermissionMode = title, provider.MockDriverID, "mock-fast", protocol.PermissionFullAccess
		th, err := srv.Store().CreateThread(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	captain := create(e.srv, "Captain", protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
	other := create(there, "Other", protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
	theirs, free := create(there, "Theirs", protocol.ThreadCreateParams{CaptainID: other.ID}), create(there, "Free", protocol.ThreadCreateParams{})
	add := func(c *client.Client, id string) error {
		_, err := c.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: id})
		return err
	}
	agent := newAgentClient(t, e.srv, captain.ID)
	wantRefusal(t, "taking a thread out of a crew elsewhere", add(agent, theirs.ID), protocol.ErrCodeConflict, "crew of another")
	wantRefusal(t, "taking a Captain elsewhere", add(agent, other.ID), protocol.ErrCodeConflict, "crew of another")
	if th, err := there.Store().GetThread(ctx, theirs.ID); err != nil || th.CaptainID != other.ID {
		t.Errorf("the thread = %+v, %v", th, err)
	}
	// A collection would act on a link that is left behind.
	if links, err := e.srv.Store().AllCrewLinks(ctx); err != nil || len(links) != 0 {
		t.Errorf("links after the refusals = %+v, %v", links, err)
	}
	wantOK(t, "adding a thread without a crew", add(agent, free.ID))
	wantOK(t, "adding it again", add(agent, free.ID))
	wantOK(t, "the user taking a thread out of a crew", add(e.user, theirs.ID))
	if th, err := there.Store().GetThread(ctx, theirs.ID); err != nil || th.CaptainID != captain.ID {
		t.Errorf("the thread = %+v, %v", th, err)
	}
	// So does a machine that is too old to know the condition.
	peer := newConnectedClient(t, there, there.Tokens().Full, protocol.ScopeFull)
	if err := peer.Call(ctx, "crew.peer", map[string]any{"joinInAWayOfTheFuture": map[string]any{"threadId": free.ID}}, nil); err == nil {
		t.Error("a machine accepts a request that it doesn't know")
	}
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
	if _, err := f.app.ThreadGet(ctx, id); err != nil {
		t.Errorf("the start is gone: %v", err)
	}
}
