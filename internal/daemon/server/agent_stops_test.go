package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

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
	wantRefusal(t, "taking a thread out of another crew", add(captain, theirs, captain.ID), protocol.ErrCodeConflict, "in another crew")
	wantOK(t, "adding a thread without a crew", add(captain, alone, captain.ID))

	// Only the hub's link says that this one is in a crew.
	linked := create("Linked", protocol.ThreadCreateParams{})
	if err := st.SaveCrewLink(ctx, store.CrewLink{ThreadID: linked.ID, HostID: "local", CaptainID: other.ID, Title: "Linked"}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "adding a thread that the hub has in another crew", add(captain, linked, captain.ID), protocol.ErrCodeConflict, "in another crew")
	if th, err := st.GetThread(ctx, linked.ID); err != nil || th.CaptainID != "" {
		t.Errorf("the thread is crew of %q, %v", th.CaptainID, err)
	}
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
	wantRefusal(t, "taking a thread out of a crew elsewhere", add(agent, theirs.ID), protocol.ErrCodeConflict, "in another crew")
	wantRefusal(t, "taking a Captain elsewhere", add(agent, other.ID), protocol.ErrCodeConflict, "in another crew")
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

// The Captain and the thread are on a machine that keeps its own Captains.
func TestAgentTakesNoThreadOutOfACrewBesideItsCaptain(t *testing.T) {
	ctx := t.Context()
	e, there := newAgentAccessEnv(t), startTestServer(t)
	connectTo(t, e.srv, there)
	create := func(title string, p protocol.ThreadCreateParams) string {
		t.Helper()
		p.Title, p.ProviderID, p.ModelID, p.PermissionMode = title, provider.MockDriverID, "mock-fast", protocol.PermissionFullAccess
		th, err := there.Store().CreateThread(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	captain, other := create("Captain", protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain}), create("Other", protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain})
	theirs, free := create("Theirs", protocol.ThreadCreateParams{CaptainID: other}), create("Free", protocol.ThreadCreateParams{})
	own, err := e.srv.Store().CreateCrewThread(ctx, "thr_own", protocol.ThreadCreateParams{Title: "Own", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess}, store.CrewCaptain{CaptainID: captain})
	if err != nil {
		t.Fatal(err)
	}
	add := func(c *client.Client, id string) error {
		_, err := c.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain, ThreadID: id})
		return err
	}
	crewOf := func(id, want string) {
		t.Helper()
		if th, err := there.Store().GetThread(ctx, id); err != nil || th.CaptainID != want {
			t.Errorf("%s is crew of %q, %v, want %q", th.Title, th.CaptainID, err, want)
		}
	}
	agent := newAgentClient(t, e.srv, own.ID)
	wantRefusal(t, "taking a thread", add(agent, theirs), protocol.ErrCodeConflict, "in another crew")
	crewOf(theirs, other)
	wantOK(t, "adding a free thread", add(agent, free))
	crewOf(free, captain)
	wantOK(t, "the user taking a thread", add(e.user, theirs))
	crewOf(theirs, captain)

	// Only the hub's link says that this one is in a crew.
	linked := create("Linked", protocol.ThreadCreateParams{})
	list, err := e.user.HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list.Hosts, func(h protocol.Host) bool { return !h.IsLocal })
	if i < 0 {
		t.Fatalf("hosts = %+v", list.Hosts)
	}
	if err := e.srv.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: linked, HostID: list.Hosts[i].ID, CaptainID: other, Title: "Linked"}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "adding a thread that the hub has in another crew", add(agent, linked), protocol.ErrCodeConflict, "in another crew")
	crewOf(linked, "")
}

// Two Captains add the same threads at the same time. Each gets what it is told.
func TestOnlyOneCaptainGetsAFreeThread(t *testing.T) {
	ctx := t.Context()
	e := newAgentAccessEnv(t)
	var captains []string
	var agents []*client.Client
	for _, title := range []string{"Kirk", "Picard"} {
		th, err := e.srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: title, Kind: protocol.ThreadKindCaptain, ProjectID: e.project.ID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionSupervised})
		if err != nil {
			t.Fatal(err)
		}
		captains, agents = append(captains, th.ID), append(agents, newAgentClient(t, e.srv, th.ID))
	}
	for range 40 {
		free := e.thread(t, protocol.PermissionSupervised)
		errs := make([]error, len(agents))
		var wg sync.WaitGroup
		for i, agent := range agents {
			wg.Go(func() {
				_, errs[i] = agent.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captains[i], ThreadID: free.ID})
			})
		}
		wg.Wait()
		won := slices.Index(errs, nil)
		th, err := e.srv.Store().GetThread(ctx, free.ID)
		if won < 0 || errs[1-won] == nil || err != nil || th.CaptainID != captains[won] {
			t.Fatalf("answers %v, the thread is crew of %q, %v", errs, th.CaptainID, err)
		}
	}
}

// Hub and machine don't agree on whose crew a thread is.
func TestCorrectingCrewOnlyFromTheCaptainItSaw(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	hub, vm := f.hub.Store(), f.vms[0].Store()
	gemini := f.newCaptain(t, "Gemini")
	first := f.spawn(t, crewParams("Painter"))
	// Threads that the hub has with Apollo, and the VM with another Captain.
	put := func(title, captainID string, leaving bool) string {
		t.Helper()
		th, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: first.HostID, Title: title, WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
		if err != nil {
			t.Fatal(err)
		}
		defer f.hub.LockCrewOn(first.HostID)()
		if err := errors.Join(
			hub.SaveCrewLink(ctx, store.CrewLink{ThreadID: th.ID, HostID: first.HostID, CaptainID: f.captain.ID, Title: title, Leaving: leaving}),
			vm.JoinCrew(ctx, th.ID, store.CrewCaptain{CaptainID: captainID}),
			vm.SendCrewReport(ctx, store.CrewReport{ID: title, ThreadID: th.ID, TargetID: captainID, Payload: json.RawMessage(`{"message":{"summary":"News of ` + title + `"}}`)}),
		); err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	crewOn := func(id string) string {
		c, err := vm.CrewCaptain(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Error(err)
		}
		return c.CaptainID
	}

	foreign := put("Foreign", "thr_of_another_hub", true)
	removed := put("Removed", gemini.ID, true) // Gemini has no crew there.
	eventually(t, 10*time.Second, func() bool { return crewOn(removed) == "" }, "the hub didn't take the thread from a Captain without crew there")
	f.waitTold(t, "News of Removed")

	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER old BEFORE UPDATE ON crew_captains WHEN NEW.captain_id = '` + f.captain.ID + `' BEGIN SELECT RAISE(ABORT, 'too old'); END`}}); err != nil {
		t.Fatal(err)
	}
	stays := put("Stays", gemini.ID, false)
	f.waitTold(t, "News of Stays") // The machine can't correct it, and nothing waits for that.
	if got := crewOn(stays); got != gemini.ID {
		t.Errorf("the thread that can't be corrected is with %q", got)
	}
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER old`}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { return crewOn(stays) == f.captain.ID }, "the hub's Captain didn't get its crew back")

	if _, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: gemini.ID, ThreadID: removed}); err != nil {
		t.Fatal(err)
	}
	moved := put("Moved", gemini.ID, true) // Gemini has crew there now.
	eventually(t, 10*time.Second, func() bool { l, err := hub.CrewLink(ctx, moved); return err == nil && l.CaptainID == gemini.ID }, "the hub didn't take over the move")
	eventually(t, 10*time.Second, func() bool { return told(t, f.app, gemini.ID, "News of Moved") == 1 }, "its new Captain wasn't told")
	for id, want := range map[string]string{moved: gemini.ID, foreign: "thr_of_another_hub"} {
		if got := crewOn(id); got != want {
			t.Errorf("%s is with %q, want %q", id, got, want)
		}
	}
}

// The user takes a thread out of a crew and adds it to another one, but its
// machine does neither. It must not end up in the first crew again.
func TestFailedAddDoesNotUndoARemoval(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	hub, vm := f.hub.Store(), f.vms[0].Store()
	painter := f.spawn(t, crewParams("Painter"))
	mate := crewParams("Mate") // Apollo keeps crew there.
	mate.ShareWith, mate.WorktreeMode = painter.ID, "scratch"
	f.spawn(t, mate)
	gemini := f.newCaptain(t, "Gemini")
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{
		{SQL: `CREATE TRIGGER no_leave BEFORE DELETE ON crew_captains BEGIN SELECT RAISE(ABORT, 'away'); END`},
		{SQL: `CREATE TRIGGER no_join BEFORE UPDATE ON crew_captains WHEN NEW.captain_id <> OLD.captain_id BEGIN SELECT RAISE(ABORT, 'away'); END`},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: painter.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: gemini.ID, ThreadID: painter.ID}); err == nil {
		t.Fatal("the add worked")
	}
	if c, err := vm.CrewCaptain(ctx, painter.ID); err != nil || c.CaptainID != f.captain.ID {
		t.Fatalf("the VM has the thread with %+v, %v", c, err)
	}
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER no_leave`}, {SQL: `DROP TRIGGER no_join`}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		_, err := vm.CrewCaptain(ctx, painter.ID)
		_, lerr := hub.LastCrewLink(ctx, painter.ID)
		return errors.Is(err, store.ErrNotFound) && errors.Is(lerr, store.ErrNotFound)
	}, "the thread didn't leave")
	if got := f.places(t, f.captain.ID); len(got) != 1 || got["Mate"] == "" {
		t.Errorf("the first crew = %v", got)
	}
}

// The hub has a thread with another Captain, and its machine has it with none.
func TestAgentTakesNoThreadThatTheHubHasInAnotherCrew(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	hub, vm := f.hub.Store(), f.vms[0].Store()
	painter := f.spawn(t, crewParams("Painter"))
	full := protocol.PermissionFullAccess
	gemini := f.newCaptain(t, "Gemini")
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: gemini.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	agent := f.agent(t, gemini.ID)
	add := func(id string) error {
		_, err := agent.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: gemini.ID, ThreadID: id})
		return err
	}
	want := func(id, linked, there string) {
		t.Helper()
		link, err := hub.LastCrewLink(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			t.Error(err)
		}
		if c, _ := vm.CrewCaptain(ctx, id); link.CaptainID != linked || c.CaptainID != there {
			t.Errorf("the hub has it with %q, the VM with %q; want %q, %q", link.CaptainID, c.CaptainID, linked, there)
		}
	}
	if err := vm.RemoveCaptainCrew(ctx, f.captain.ID, painter.ID); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "an add", add(painter.ID), protocol.ErrCodeConflict, "in another crew")
	want(painter.ID, f.captain.ID, "")

	// Another add is written down first.
	guest, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: painter.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER sooner BEFORE INSERT ON crew_links WHEN NEW.captain_id = '` + gemini.ID + `' BEGIN
		INSERT INTO crew_links (thread_id, host_id, captain_id, created_at) VALUES (NEW.thread_id, NEW.host_id, '` + f.captain.ID + `', NEW.created_at); END`}}); err != nil {
		t.Fatal(err)
	}
	wantRefusal(t, "a later add", add(guest.ID), protocol.ErrCodeConflict, "in another crew")
	want(guest.ID, f.captain.ID, "")
}

// A report for a Captain of another hub stays, also once its thread is gone. It
// doesn't hold up what the hub has to do there.
func TestReportsToUnknownCaptainsStay(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	vm := f.vms[0].Store()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	report := func(id, from, to string) {
		t.Helper()
		if err := vm.SendCrewReport(ctx, store.CrewReport{ID: id, ThreadID: from, TargetID: to, Payload: json.RawMessage(`{"message":{"summary":"` + id + `"}}`)}); err != nil {
			t.Fatal(err)
		}
	}
	unlock := f.hub.LockCrewOn(painter.HostID)
	if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: "thr_guest", HostID: painter.HostID, CaptainID: f.captain.ID, Title: "Guest", Leaving: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := vm.CreateCrewThread(ctx, "thr_guest", protocol.ThreadCreateParams{Title: "Guest", ProviderID: "mock"}, store.CrewCaptain{CaptainID: "thr_of_another_hub"}); err != nil {
		t.Fatal(err)
	}
	report("for another hub", "thr_guest", "thr_of_another_hub")
	unlock()
	f.hub.CollectCrew(ctx, painter.HostID)
	if err := vm.DeleteThread(ctx, "thr_guest"); err != nil {
		t.Fatal(err)
	}
	report("after it", painter.ID, f.captain.ID)
	f.waitTold(t, "after it")
	if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: painter.ID}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		_, err := f.hub.Store().LastCrewLink(ctx, painter.ID)
		return errors.Is(err, store.ErrNotFound)
	}, "the link of the thread that left stayed")
	if left, err := vm.UnsentCrewReports(ctx); err != nil || len(left) != 1 || left[0].ID != "for another hub" {
		t.Errorf("reports on the VM = %+v, %v", left, err)
	}
}

// addingFixture has a VM with one crew thread of Apollo, who may add any thread
// there, and a guest that is in no crew.
func addingFixture(t *testing.T) (f *crewFixture, agent *client.Client, guest string) {
	t.Helper()
	f = newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	full := protocol.PermissionFullAccess
	if _, err := f.app.ThreadUpdate(t.Context(), protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	th, err := f.app.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: painter.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	return f, f.agent(t, f.captain.ID), th.ID
}

// holdWrites makes writes of a machine wait until release is called.
func holdWrites(t *testing.T, st *store.Store) (release func()) {
	t.Helper()
	held, free, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = st.WithWriteLock(context.Background(), func(*sqlite.DB) error { close(held); <-free; return nil })
	}()
	<-held
	release = sync.OnceFunc(func() { close(free); <-done })
	t.Cleanup(release)
	return release
}

func (f *crewFixture) waitAdding(t *testing.T, threadID string) {
	t.Helper()
	eventually(t, 10*time.Second, func() bool {
		rows, err := f.hub.Store().ReadQuery(t.Context(), `SELECT 1 FROM crew_links WHERE thread_id = ? AND joining <> ''`, threadID)
		return err == nil && len(rows.Values) == 1
	}, "the add isn't written down before the machine has answered")
}

// The user takes a thread out of a crew while an agent's add of it is under way,
// be it the first one or a repeated one.
func TestRemovalDuringAnAddStands(t *testing.T) {
	for _, repeated := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeated=%v", repeated), func(t *testing.T) {
			ctx := t.Context()
			f, agent, guest := addingFixture(t)
			vm := f.vms[0].Store()
			member := protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: guest}
			if repeated {
				if _, err := agent.CaptainCrewAdd(ctx, member); err != nil {
					t.Fatal(err)
				}
			}
			release := holdWrites(t, vm)
			added, removed := make(chan error, 1), make(chan error, 1)
			go func() { _, err := agent.CaptainCrewAdd(ctx, member); added <- err }()
			f.waitAdding(t, guest)
			go func() { _, err := f.app.CaptainCrewRemove(ctx, member); removed <- err }()
			eventually(t, 10*time.Second, func() bool {
				rows, err := f.hub.Store().ReadQuery(ctx, `SELECT 1 FROM crew_links WHERE thread_id = ? AND joining = '' AND leaving`, guest)
				return err == nil && len(rows.Values) == 1
			}, "the removal waits for the add")
			release()
			wantRefusal(t, "the add", <-added, protocol.ErrCodeConflict, "taken out of the crew")
			wantOK(t, "the removal", <-removed)
			eventually(t, 10*time.Second, func() bool {
				_, err := vm.CrewCaptain(ctx, guest)
				_, lerr := f.hub.Store().LastCrewLink(ctx, guest)
				return errors.Is(err, store.ErrNotFound) && errors.Is(lerr, store.ErrNotFound)
			}, "the thread is still in the crew")
		})
	}
}

func TestTwoAddsForOneCaptain(t *testing.T) {
	ctx := t.Context()
	f, agent, guest := addingFixture(t)
	release := holdWrites(t, f.vms[0].Store())
	member := protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: guest}
	added := make(chan error, 2)
	for _, c := range []*client.Client{agent, f.app} {
		go func() { _, err := c.CaptainCrewAdd(ctx, member); added <- err }()
	}
	f.waitAdding(t, guest)
	release()
	wantOK(t, "one add", <-added)
	wantOK(t, "the other add", <-added)
	link, err := f.hub.Store().CrewLink(ctx, guest)
	c, cerr := f.vms[0].Store().CrewCaptain(ctx, guest)
	if err != nil || cerr != nil || link.CaptainID != f.captain.ID || c.CaptainID != f.captain.ID {
		t.Errorf("the hub has %+v (%v), the VM %+v (%v)", link, err, c, cerr)
	}
}

// The machine did what an agent asked for, but the hub never noted it. The agent
// was told of an error, so the thread leaves again. What it said still arrives.
func TestAddWithoutAnAnswerIsTakenBack(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			ctx := t.Context()
			f, agent, guest := addingFixture(t)
			hub, vm := f.hub.Store(), f.vms[0].Store()
			if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER eager AFTER INSERT ON crew_captains BEGIN
				INSERT INTO crew_outbox (id, thread_id, target_id, payload_json, created_at) VALUES ('eager', NEW.thread_id, NEW.captain_id, '{"message":{"summary":"Already at work"}}', 1); END`}}); err != nil {
				t.Fatal(err)
			}
			member := protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: guest}
			if restart {
				// The hub stops after the machine has done it, before it notes that.
				links, err := hub.CrewLinks(ctx)
				if err != nil || len(links) != 1 {
					t.Fatalf("links = %+v, %v", links, err)
				}
				link := store.CrewLink{ThreadID: guest, HostID: links[0].HostID, CaptainID: f.captain.ID, Title: "Guest"}
				unlock := f.hub.LockCrewOn(link.HostID)
				defer unlock()
				if _, err := hub.BeginCrewJoin(ctx, link, true); err != nil {
					t.Fatal(err)
				}
				if err := vm.JoinCrew(ctx, guest, store.CrewCaptain{CaptainID: f.captain.ID}, ""); err != nil {
					t.Fatal(err)
				}
				if err := f.hub.Shutdown(context.Background()); err != nil {
					t.Fatal(err)
				}
				f.start(t)
				f.app = f.client(t)
			} else {
				if _, err := hub.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER lost BEFORE UPDATE ON crew_links WHEN OLD.joining <> '' AND NEW.leaving = 0 BEGIN SELECT RAISE(ABORT, 'lost'); END`}}); err != nil {
					t.Fatal(err)
				}
				if _, err := agent.CaptainCrewAdd(ctx, member); err == nil {
					t.Fatal("the add worked")
				}
			}
			f.waitTold(t, "Already at work")
			eventually(t, 10*time.Second, func() bool {
				_, err := vm.CrewCaptain(ctx, guest)
				_, lerr := f.hub.Store().LastCrewLink(ctx, guest)
				return errors.Is(err, store.ErrNotFound) && errors.Is(lerr, store.ErrNotFound)
			}, "the thread stayed in the crew")
		})
	}
}
