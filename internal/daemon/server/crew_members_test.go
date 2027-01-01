package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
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

// An agent's add goes to the machine where the thread was checked, not to a copy of
// it beside the Captain.
func TestAgentAddsNoCopyBesideItsCaptain(t *testing.T) {
	ctx := t.Context()
	for _, where := range []string{"here", "on a third machine"} {
		t.Run(where, func(t *testing.T) {
			e, there := newAgentAccessEnv(t), startTestServer(t)
			app := connectTo(t, e.srv, there)
			captain := createOn(t, there, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, PermissionMode: protocol.PermissionFullAccess})
			own, err := e.srv.Store().CreateCrewThread(ctx, "thr_own", protocol.ThreadCreateParams{Title: "Own", ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess}, store.CrewCaptain{CaptainID: captain.ID})
			if err != nil {
				t.Fatal(err)
			}
			at := e.srv
			if where != "here" {
				at = startTestServer(t)
				connectTo(t, e.srv, at)
			}
			thread := createOn(t, at, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionSupervised})
			for _, id := range []string{captain.ID, thread.ID} {
				if _, err := app.ThreadGet(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			check, carryOut := agentCall(t, e.srv, own.ID, protocol.MethodCaptainCrewAdd, protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: thread.ID})
			wantOK(t, "the check", check())
			createOn(t, there, protocol.ThreadCreateParams{ID: thread.ID, PermissionMode: protocol.PermissionFullAccess})
			wantRefusal(t, "the add", carryOut(), protocol.ErrCodePrecondition, "isn't on the machine")
			for what, srv := range map[string]*server.Server{"the copy": there, "the thread": at} {
				if th, err := srv.Store().GetThread(ctx, thread.ID); err != nil || th.CaptainID != "" {
					t.Errorf("%s is crew of %q, %v", what, th.CaptainID, err)
				}
			}
		})
	}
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

	const alone = "thr_alone" // The hub has no record of this one.
	if _, err := vm.CreateCrewThread(ctx, alone, protocol.ThreadCreateParams{Title: "Alone", ProviderID: "mock"}, store.CrewCaptain{CaptainID: "thr_of_another_hub"}); err != nil {
		t.Fatal(err)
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
	eventually(t, 10*time.Second, func() bool {
		_, err := hub.LastCrewLink(ctx, moved)
		return crewOn(moved) == "" && errors.Is(err, store.ErrNotFound)
	}, "the thread that the user took out is still in a crew")
	f.waitTold(t, "News of Moved") // It was with Apollo for the hub.
	for id, want := range map[string]string{removed: gemini.ID, foreign: "thr_of_another_hub", alone: "thr_of_another_hub"} {
		if got := crewOn(id); got != want {
			t.Errorf("%s is with %q, want %q", id, got, want)
		}
	}
}

// The user takes a thread out of a crew and adds it to another one, but its
// machine does neither yet. It must not end up in the first crew again.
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
		{SQL: `CREATE TRIGGER no_leave BEFORE DELETE ON crew_captains BEGIN SELECT json('away'); END`},
		{SQL: `CREATE TRIGGER no_join BEFORE UPDATE ON crew_captains WHEN NEW.captain_id <> OLD.captain_id BEGIN SELECT json('away'); END`},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: painter.ID}); err != nil {
		t.Fatal(err)
	}
	_, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: gemini.ID, ThreadID: painter.ID})
	wantRefusal(t, "the add", err, protocol.ErrCodeUnavailable, "joins the crew when it does")
	if got := f.places(t, gemini.ID); len(got) != 0 {
		t.Errorf("the second crew before the machine agrees = %v", got)
	}
	// Whose news this is isn't settled yet, so it waits on the VM.
	if err := vm.SendCrewReport(ctx, store.CrewReport{ID: "between", ThreadID: painter.ID, TargetID: f.captain.ID, Payload: json.RawMessage(`{"message":{"summary":"Between two crews"}}`)}); err != nil {
		t.Fatal(err)
	}
	f.hub.CollectCrew(ctx, painter.HostID)
	if left, err := vm.UnsentCrewReports(ctx); err != nil || !slices.ContainsFunc(left, func(r store.CrewReport) bool { return r.ID == "between" }) {
		t.Errorf("reports on the VM = %+v, %v", left, err)
	}
	if c, err := vm.CrewCaptain(ctx, painter.ID); err != nil || c.CaptainID != f.captain.ID {
		t.Fatalf("the VM has the thread with %+v, %v", c, err)
	}
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER no_leave`}, {SQL: `DROP TRIGGER no_join`}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		c, _ := vm.CrewCaptain(ctx, painter.ID)
		link, err := hub.CrewLink(ctx, painter.ID)
		return err == nil && c.CaptainID == gemini.ID && link.CaptainID == gemini.ID
	}, "the thread didn't join its new crew")
	eventually(t, 10*time.Second, func() bool { return told(t, f.app, gemini.ID, "Between two crews") == 1 }, "the new Captain wasn't told")
	if got := f.places(t, f.captain.ID); len(got) != 1 || got["Mate"] == "" {
		t.Errorf("the first crew = %v", got)
	}
}

// The user moves a thread to a second crew and takes it out of that, but its
// machine still has it in the first one. An agent's add that the machine refuses
// changes nothing about that.
func TestRemovalAfterAMoveStands(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused add=%v", refused), func(t *testing.T) {
			ctx := t.Context()
			f := newCrewFixture(t, 1)
			close(f.adapter.gate)
			hub, vm := f.hub.Store(), f.vms[0].Store()
			painter := f.spawn(t, crewParams("Painter"))
			mate := crewParams("Mate") // Apollo keeps crew there.
			mate.ShareWith, mate.WorktreeMode = painter.ID, "scratch"
			f.spawn(t, mate)
			gemini, scotty := f.newCaptain(t, "Gemini"), f.newCaptain(t, "Scotty")
			full := protocol.PermissionFullAccess
			if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: scotty.ID, PermissionMode: &full}); err != nil {
				t.Fatal(err)
			}
			if _, err := vm.WriteTx(ctx, []sqlite.Statement{
				{SQL: `CREATE TRIGGER no_leave BEFORE DELETE ON crew_captains BEGIN SELECT json('away'); END`},
				{SQL: `CREATE TRIGGER no_join BEFORE UPDATE ON crew_captains WHEN NEW.captain_id <> OLD.captain_id BEGIN SELECT json('away'); END`},
			}); err != nil {
				t.Fatal(err)
			}
			_, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: gemini.ID, ThreadID: painter.ID})
			wantRefusal(t, "the move", err, protocol.ErrCodeUnavailable, "joins the crew when it does")
			if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: gemini.ID, ThreadID: painter.ID}); err != nil {
				t.Fatal(err)
			}
			if refused {
				if _, err := f.agent(t, scotty.ID).CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: scotty.ID, ThreadID: painter.ID}); err == nil {
					t.Fatal("the agent's add worked")
				}
			}
			for range 2 {
				f.hub.CollectCrew(ctx, painter.HostID)
				if l, err := hub.LastCrewLink(ctx, painter.ID); err != nil || !l.Leaving {
					t.Fatalf("the hub forgot the removal: %+v, %v", l, err)
				}
			}
			// It must not get into the second crew on its way out either.
			if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER no_leave`}}); err != nil {
				t.Fatal(err)
			}
			eventually(t, 10*time.Second, func() bool {
				_, err := vm.CrewCaptain(ctx, painter.ID)
				_, lerr := hub.LastCrewLink(ctx, painter.ID)
				return errors.Is(err, store.ErrNotFound) && errors.Is(lerr, store.ErrNotFound)
			}, "the thread is still in a crew")
			if got := f.places(t, f.captain.ID); len(got) != 1 || got["Mate"] == "" {
				t.Errorf("the first crew = %v", got)
			}
		})
	}
}

// However long a machine doesn't answer, what the hub wants of it stands.
func TestAddOutlastsALongOutage(t *testing.T) {
	ctx := t.Context()
	f, _, guest := addingFixture(t)
	hub, vm := f.hub.Store(), f.vms[0].Store()
	links, err := hub.CrewLinks(ctx)
	if err != nil || len(links) != 1 {
		t.Fatalf("links = %+v, %v", links, err)
	}
	hostID := links[0].HostID
	unlock := f.hub.LockCrewOn(hostID)
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER no_join BEFORE INSERT ON crew_captains BEGIN SELECT json('away'); END`}}); err != nil {
		t.Fatal(err)
	}
	if err := hub.WantCrewLink(ctx, store.CrewLink{ThreadID: guest, HostID: hostID, CaptainID: f.captain.ID, Title: "Guest"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_links SET created_at = 1 WHERE thread_id = ?`, Args: []any{guest}}}); err != nil {
		t.Fatal(err)
	}
	unlock()
	for range 2 {
		f.hub.CollectCrew(ctx, hostID)
		if _, err := hub.LastCrewLink(ctx, guest); err != nil {
			t.Fatalf("the hub gave up the add: %v", err)
		}
	}
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER no_join`}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool { return f.places(t, f.captain.ID)["Guest"] != "" }, "the thread didn't join")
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
	const waiting = 120
	for i := range waiting {
		report(fmt.Sprintf("for another hub %d", i), "thr_guest", "thr_of_another_hub")
	}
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
	rows, err := vm.ReadQuery(ctx, `SELECT COUNT(*), COALESCE(SUM(thread_id <> 'thr_guest'), 0) FROM crew_outbox`)
	if err != nil || fmt.Sprint(rows.Values) != fmt.Sprintf("[[%d 0]]", waiting) {
		t.Errorf("reports on the VM, and those of others than the guest = %v, %v", rows, err)
	}
}

// lastReports gives a machine n threads that have left and still have something to
// say, more than fits into one answer. The hub collects nothing until unlock. rows
// counts in the store of either.
func lastReports(t *testing.T, n int) (f *crewFixture, hostID string, rows func(st *store.Store, query string) int, unlock func()) {
	t.Helper()
	ctx := t.Context()
	f = newCrewFixture(t, 1)
	close(f.adapter.gate)
	hub, vm := f.hub.Store(), f.vms[0].Store()
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	unlock = f.hub.LockCrewOn(painter.HostID)
	for i := range n {
		id := fmt.Sprintf("thr_left_%02d", i)
		if err := errors.Join(
			hub.SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: painter.HostID, CaptainID: f.captain.ID, Title: id, Leaving: true}),
			vm.SendCrewReport(ctx, store.CrewReport{ID: id, ThreadID: id, TargetID: f.captain.ID, Payload: json.RawMessage(`{"message":{"summary":"` + strings.Repeat("x", 90<<10) + `"}}`)}),
		); err != nil {
			t.Fatal(err)
		}
	}
	return f, painter.HostID, func(st *store.Store, query string) int {
		t.Helper()
		rows, err := st.ReadQuery(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		n, err := strconv.Atoi(fmt.Sprint(rows.Values[0][0]))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}, unlock
}

const (
	reportsLeft = `SELECT COUNT(*) FROM crew_outbox`
	linksLeft   = `SELECT COUNT(*) FROM crew_links WHERE leaving`
	reportsHere = `SELECT COUNT(*) FROM crew_inbox WHERE thread_id LIKE 'thr_left_%'`
)

// The hub collects by itself until it has all of them. However long that takes on
// a busy machine, something has to move on.
func TestHubCollectsAllLastReports(t *testing.T) {
	const n = 60
	f, _, count, unlock := lastReports(t, n)
	unlock()
	hub, vm := f.hub.Store(), f.vms[0].Store()
	left, moved := 2*n+1, time.Now()
	for left > 0 {
		now := count(vm, reportsLeft) + count(hub, linksLeft)
		if now < left {
			left, moved = now, time.Now()
		} else if time.Since(moved) > 30*time.Second {
			t.Fatalf("nothing has moved for 30 s: %d reports and %d links remain", count(vm, reportsLeft), count(hub, linksLeft))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := count(hub, reportsHere); got != n {
		t.Errorf("%d of %d reports arrived", got, n)
	}
}

// Threads that have left had more to say than fits into one answer.
func TestLastReportsArriveInParts(t *testing.T) {
	const n = 60
	f, hostID, count, unlock := lastReports(t, n)
	defer unlock()
	hub, vm := f.hub.Store(), f.vms[0].Store()
	// One answer after the other, to see what each does.
	for left := n; ; {
		found, settled, err := f.hub.CollectCrewBatch(t.Context(), hostID)
		if err != nil || found != settled || found > left || left > 0 && found == 0 {
			t.Fatalf("%d left: got %d reports, settled %d: %v", left, found, settled, err)
		}
		if left == 0 {
			break // An empty answer lets the last links go.
		}
		if left == n && found == n {
			t.Fatal("all the reports fit in one answer")
		}
		if got := count(hub, linksLeft); got != left {
			t.Fatalf("%d links remain, want %d for the reports in this answer and those still waiting", got, left)
		}
		left -= found
	}
	if out, links := count(vm, reportsLeft), count(hub, linksLeft); out != 0 || links != 0 {
		t.Errorf("%d reports and %d links remain", out, links)
	}
	if got := count(hub, reportsHere); got != n {
		t.Errorf("%d of %d reports arrived", got, n)
	}
}

// A message has a largest size, wherever it goes. One of that size arrives, also
// if it takes six times as much on the way, and so does the news that one didn't.
func TestMessagesHaveALargestSize(t *testing.T) {
	const limit = 1 << 20
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
	// Keep the collector from clearing the outbox during the refusal checks.
	defer f.hub.LockCrewOn(painter.HostID)()
	captain, crew := f.agent(t, f.captain.ID), newAgentClient(t, f.vms[0], painter.ID)
	other := f.newCaptain(t, "Gemini")
	for _, c := range []struct {
		what string
		by   *client.Client
		p    protocol.ThreadNotifyParams
	}{
		{"to the Captain elsewhere", crew, protocol.ThreadNotifyParams{ThreadID: f.captain.ID}},
		{"to another thread elsewhere", crew, protocol.ThreadNotifyParams{ThreadID: other.ID}},
		{"to crew elsewhere", captain, protocol.ThreadNotifyParams{ThreadID: painter.ID}},
		{"to a thread here", f.app, protocol.ThreadNotifyParams{ThreadID: other.ID}},
		{"with a long state", crew, protocol.ThreadNotifyParams{ThreadID: f.captain.ID, State: strings.Repeat("x", limit)}},
	} {
		c.p.Summary = strings.Repeat("x", limit+1-len(c.p.State))
		_, err := c.by.ThreadNotify(ctx, c.p)
		wantRefusal(t, "a message "+c.what, err, protocol.ErrCodeInvalidRequest, "1 MiB")
	}
	if left, err := f.vms[0].Store().UnsentCrewReports(ctx); err != nil || len(left) != 0 {
		t.Errorf("%d reports are kept, %v", len(left), err)
	}

	text := "The largest " + strings.Repeat("<", limit-len("The largest ")-len("final")-len(painter.Title))
	if _, err := crew.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.captain.ID, State: "final", Summary: text}); err != nil {
		t.Fatal(err)
	}
	// The escaped report alone is 6 MiB. Collect it without racing the
	// background poller's deadline, then check delivery through the app.
	if found, settled, err := f.hub.CollectCrewBatch(ctx, painter.HostID); err != nil || found != 1 || settled != 1 {
		t.Fatalf("largest message: got %d reports, settled %d: %v", found, settled, err)
	}
	f.waitTold(t, "The largest")

	if err := f.hub.TellSender(ctx, store.WaitingMessage{
		Agent:  &store.AgentMessage{ThreadNotifyParams: protocol.ThreadNotifyParams{ThreadID: other.ID, FromThreadID: painter.ID, Summary: text}},
		Params: protocol.MessageSendParams{ThreadID: other.ID, CommandID: "lost"},
	}, "It is gone."); err != nil {
		t.Fatal(err)
	}
	// Look only between deliveries, instead of fetching the large notice again and
	// again while one is under way.
	eventually(t, 20*time.Second, func() bool {
		unlock, ok := f.hub.TryLockDelivery(painter.HostID)
		if !ok {
			return false
		}
		unlock()
		waiting, err := f.hub.Store().MessagesWaitingHere(ctx, []string{painter.ID})
		return err == nil && len(waiting) == 0
	}, "the notice to the sender is still waiting")
	if got := told(t, f.app, painter.ID, "was not delivered", "The largest"); got != 1 {
		t.Errorf("the sender was told %d times, want once", got)
	}
}

// A thread that isn't in a machine's answer has left only if its reports would be.
func TestLinkStaysWhileItsReportsMayWait(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	const host, id = "vm-of-this-test", "thr_left"
	full := make([]store.CrewReport, 100)
	for i := range full {
		full[i] = store.CrewReport{ID: fmt.Sprint(i), ThreadID: "thr_other", TargetID: "thr_of_another_hub"}
	}
	for _, c := range []struct {
		what    string
		reports []store.CrewReport
		waiting []string
		stays   bool
	}{
		{"an older Nova's full answer", full, nil, true},
		{"an older Nova's whole answer", full[1:], nil, false},
		{"its reports didn't fit", full[:1], []string{id}, true},
		{"many reports of others", full, []string{"thr_other"}, false},
	} {
		if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: host, CaptainID: f.captain.ID, Leaving: true}); err != nil {
			t.Fatal(err)
		}
		if err := f.hub.SettleCrewOn(ctx, host, c.reports, c.waiting); err != nil {
			t.Fatal(err)
		}
		if _, err := f.hub.Store().LastCrewLink(ctx, id); (err == nil) != c.stays {
			t.Errorf("%s: the link: %v, want it to stay: %v", c.what, err, c.stays)
		}
	}
}

// addingFixture has a VM with one crew thread of Apollo, who may add any thread
// there, and a guest that is in no crew.
func addingFixture(t *testing.T) (f *crewFixture, agent *client.Client, guest string) {
	t.Helper()
	f = newCrewFixture(t, 1)
	close(f.adapter.gate)
	// The notification from Painter can start a turn. A later raise
	// would leave that turn without the access to add Guest.
	full := protocol.PermissionFullAccess
	if _, err := f.app.ThreadUpdate(t.Context(), protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	painter := f.spawn(t, crewParams("Painter"))
	f.waitTold(t, "Painter")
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
		rows, err := f.hub.Store().ReadQuery(t.Context(), `SELECT 1 FROM crew_links WHERE thread_id = ? AND replaces <> ''`, threadID)
		return err == nil && len(rows.Values) == 1
	}, "the add isn't written down before the machine has answered")
}

// The user takes a thread out of a crew while an add of it is under way,
// be it the first one or a repeated one.
func TestRemovalDuringAnAddStands(t *testing.T) {
	for _, repeated := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeated=%v", repeated), func(t *testing.T) {
			ctx := t.Context()
			f, by, guest := addingFixture(t)
			vm := f.vms[0].Store()
			member := protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: guest}
			if repeated {
				if _, err := by.CaptainCrewAdd(ctx, member); err != nil {
					t.Fatal(err)
				}
				by = f.app // Of an agent's second add, the hub knows that it is done.
			}
			release := holdWrites(t, vm)
			added, removed := make(chan error, 1), make(chan error, 1)
			go func() { _, err := by.CaptainCrewAdd(ctx, member); added <- err }()
			f.waitAdding(t, guest)
			go func() { _, err := f.app.CaptainCrewRemove(ctx, member); removed <- err }()
			eventually(t, 10*time.Second, func() bool {
				rows, err := f.hub.Store().ReadQuery(ctx, `SELECT 1 FROM crew_links WHERE thread_id = ? AND leaving`, guest)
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

// The machine did what an agent asked for, but the hub never heard of it, or
// stopped before it noted that. The hub asks again, so the thread joins. What it
// said meanwhile arrives.
func TestAddWithoutAnAnswerIsCompleted(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%v", restart), func(t *testing.T) {
			ctx := t.Context()
			f, agent, guest := addingFixture(t)
			hub, vm := f.hub.Store(), f.vms[0].Store()
			if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER eager AFTER INSERT ON crew_captains BEGIN
				INSERT INTO crew_outbox (id, thread_id, target_id, payload_json, created_at) VALUES ('eager', NEW.thread_id, NEW.captain_id, '{"message":{"summary":"Already at work"}}', 1); END`}}); err != nil {
				t.Fatal(err)
			}
			if restart {
				links, err := hub.CrewLinks(ctx)
				if err != nil || len(links) != 1 {
					t.Fatalf("links = %+v, %v", links, err)
				}
				unlock := f.hub.LockCrewOn(links[0].HostID)
				defer unlock()
				if err := errors.Join(
					hub.WantCrewLink(ctx, store.CrewLink{ThreadID: guest, HostID: links[0].HostID, CaptainID: f.captain.ID, Title: "Guest"}, true),
					vm.JoinCrew(ctx, guest, store.CrewCaptain{CaptainID: f.captain.ID}, ""),
					f.hub.Shutdown(context.Background()),
				); err != nil {
					t.Fatal(err)
				}
				f.start(t)
				f.app = f.client(t)
			} else {
				if _, err := hub.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER lost BEFORE UPDATE ON crew_links WHEN OLD.replaces <> '' AND NEW.replaces = '' BEGIN SELECT RAISE(ABORT, 'lost'); END`}}); err != nil {
					t.Fatal(err)
				}
				if _, err := agent.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: guest}); err == nil {
					t.Fatal("the add worked")
				}
				if got := f.places(t, f.captain.ID); got["Guest"] != "" {
					t.Errorf("crew before the hub noted it = %v", got)
				}
				link, err := hub.LastCrewLink(ctx, guest)
				if err != nil {
					t.Fatal(err)
				}
				f.hub.CollectCrew(ctx, link.HostID) // Its own failure is no refusal.
				if news, err := hub.UndeliveredCrewReports(ctx); err != nil || slices.ContainsFunc(news, func(r store.CrewReport) bool { return r.ThreadID == guest }) || told(t, f.app, f.captain.ID, "didn't join") != 0 {
					t.Errorf("the Captain is told of a refusal: %+v, %v", news, err)
				}
				if _, err := hub.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER lost`}}); err != nil {
					t.Fatal(err)
				}
			}
			f.waitTold(t, "Already at work")
			eventually(t, 10*time.Second, func() bool { return f.places(t, f.captain.ID)["Guest"] != "" }, "the thread didn't join")
		})
	}
}

// The machine refuses only after the agent that asked has its answer.
func TestCaptainHearsOfALateRefusal(t *testing.T) {
	for what, change := range map[string]func(f *crewFixture, guest string) error{
		"gone": func(f *crewFixture, guest string) error {
			return f.vms[0].Store().DeleteThread(context.Background(), guest)
		},
		"in another crew": func(f *crewFixture, guest string) error {
			return f.vms[0].Store().JoinCrew(context.Background(), guest, store.CrewCaptain{CaptainID: "thr_of_another_hub"})
		},
	} {
		t.Run(what, func(t *testing.T) {
			ctx := t.Context()
			f, _, guest := addingFixture(t)
			links, err := f.hub.Store().CrewLinks(ctx)
			if err != nil || len(links) != 1 {
				t.Fatalf("links = %+v, %v", links, err)
			}
			unlock := f.hub.LockCrewOn(links[0].HostID)
			if err := errors.Join(change(f, guest), f.hub.Store().WantCrewLink(ctx, store.CrewLink{ThreadID: guest, HostID: links[0].HostID, CaptainID: f.captain.ID, Title: "Guest"}, true)); err != nil {
				t.Fatal(err)
			}
			unlock()
			f.waitTold(t, "didn't join the crew")
			if _, err := f.hub.Store().LastCrewLink(ctx, guest); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the hub still wants it: %v", err)
			}
			if c, _ := f.vms[0].Store().CrewCaptain(ctx, guest); c.CaptainID == f.captain.ID {
				t.Error("the thread joined")
			}
		})
	}
}
