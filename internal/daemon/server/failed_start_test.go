package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// lostStart starts crew on a machine of the user that makes it, though the answer
// never arrives. So the start fails, and the hub only has the link. The user then
// writes to the thread there.
type lostStart struct {
	*crewFixture
	by      *client.Client // who starts it
	machine *server.Server
	there   *client.Client
	link    *silentLink
	host    *protocol.Host
	id      string
	params  protocol.CrewStartParams
}

// newLostStart runs during before the connection breaks, while the hub still waits.
func newLostStart(t *testing.T, during func(f *lostStart)) *lostStart {
	t.Helper()
	crew := newCrewFixture(t, 0)
	return loseStart(t, crew, crew.agent(t, crew.captain.ID), crewParams("Painter"), during)
}

func loseStart(t *testing.T, crew *crewFixture, by *client.Client, p protocol.CrewStartParams, during func(f *lostStart)) *lostStart {
	t.Helper()
	ctx := t.Context()
	f := &lostStart{crewFixture: crew, by: by, params: p, machine: startTestServer(t), link: newSilentLink(t)}
	f.there = newConnectedClient(t, f.machine, f.machine.Tokens().Full, protocol.ScopeFull)
	go f.link.serve(strings.TrimPrefix(f.machine.URL(), "http://"))
	pair, err := f.there.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	f.host, err = f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: "http://" + f.link.Addr().String(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(ctx, f.host.ID); err != nil {
		t.Fatal(err)
	}
	f.params.HostID, f.params.WorktreeMode = f.host.ID, "scratch"
	f.link.hold.Lock()
	made := false
	res, err := f.by.CaptainCrewStart(ctx, f.params)
	if err == nil && res.Starting {
		f.id = res.Thread.ID
		deadline := time.Now().Add(15 * time.Second)
		for !f.made(t) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		made = f.made(t)
		if during != nil {
			during(f)
		}
	}
	f.link.down.Store(true)
	f.link.breakAll()
	f.link.hold.Unlock()
	if err != nil || !made {
		t.Fatalf("the machine never made the thread: %+v, %v", res, err)
	}
	if during == nil {
		waitLaunch(t, f.app, f.params.ID, protocol.LaunchFailed)
	}
	f.link.down.Store(false)
	if _, err := f.app.HostConnect(ctx, f.host.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

// made reports whether the machine has the thread, and its prompt if there is one.
func (f *lostStart) made(t *testing.T) bool {
	t.Helper()
	if _, err := f.machine.Store().GetThread(t.Context(), f.id); err != nil {
		return false
	}
	return f.params.Prompt == "" || f.has(t, f.params.Prompt)
}

func (f *lostStart) has(t *testing.T, text string) bool {
	t.Helper()
	return userSaid(t, f.machine, f.id, text)
}

// userSaid also counts a message that waits in the queue for the end of a run.
func userSaid(t *testing.T, on *server.Server, threadID, text string) bool {
	t.Helper()
	res, err := on.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: threadID})
	if err != nil {
		t.Logf("messages of %s: %v", threadID, err)
		return false
	}
	return slices.ContainsFunc(res.Messages, func(m protocol.Message) bool { return m.Role == protocol.RoleUser && m.Text == text }) ||
		slices.ContainsFunc(res.Queue, func(m protocol.QueuedMessage) bool { return m.Text == text })
}

// work is what the user does with the thread since.
func (f *lostStart) work(t *testing.T) {
	t.Helper()
	if _, err := f.there.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: f.id, Text: "Mix the red"}); err != nil {
		t.Fatal(err)
	}
}

// checkStays collects from the machine, which is when a stopped start is cleaned up.
func (f *lostStart) checkStays(t *testing.T) *protocol.Thread {
	t.Helper()
	for range 3 {
		f.hub.CollectCrew(t.Context(), f.host.ID)
		time.Sleep(300 * time.Millisecond)
	}
	th, err := f.machine.Store().GetThread(t.Context(), f.id)
	if err != nil {
		t.Fatalf("the thread is gone: %v", err)
	}
	return &th
}

// A start that failed for the hub can have made the thread all the same. Nothing but
// deleting it may take that thread away.
func TestALostStartKeepsItsThread(t *testing.T) {
	for what, do := range map[string]func(t *testing.T, f *lostStart) error{
		"stop": func(t *testing.T, f *lostStart) error {
			_, err := f.app.ThreadStop(t.Context(), protocol.ThreadStopParams{ThreadID: f.id})
			return err
		},
		"archive": func(t *testing.T, f *lostStart) error {
			_, err := f.app.ThreadArchive(t.Context(), protocol.ThreadToggleParams{ID: f.id, Value: true})
			return err
		},
		"dismiss": func(t *testing.T, f *lostStart) error {
			return f.app.Call(t.Context(), protocol.MethodLaunchDismiss, protocol.IDParams{ID: f.params.ID}, nil)
		},
		"delete the Captain": func(t *testing.T, f *lostStart) error {
			_, err := f.app.ThreadDelete(t.Context(), f.captain.ID)
			return err
		},
	} {
		t.Run(what, func(t *testing.T) {
			f := newLostStart(t, nil)
			wantOK(t, what, do(t, f))
			if th := f.checkStays(t); th.Archived != (what == "archive") {
				t.Errorf("the thread = %+v", th)
			}
		})
	}
}

// Deleting it deletes the thread there, and nothing is left of the start.
func TestDeletingALostStart(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	f.hub.CollectCrew(ctx, f.host.ID)
	crew, err := f.app.CaptainCrewList(ctx, f.captain.ID)
	if err != nil || len(crew.Threads) != 1 || crew.Threads[0].LastError != "" {
		t.Errorf("crew = %+v, %v; want the thread as its machine has it", crew, err)
	}
	_, err = f.app.ThreadDelete(ctx, f.id)
	wantOK(t, "deleting it", err)
	if _, err := f.machine.Store().GetThread(ctx, f.id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the thread is still there: %v", err)
	}
	if crew, err := f.app.CaptainCrewList(ctx, f.captain.ID); err != nil || len(crew.Threads) != 0 {
		t.Errorf("crew after that = %+v, %v", crew, err)
	}
}

// The same after it has left the crew, when the hub has no link to it any more.
func TestDeletingALostStartThatLeftTheCrew(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	f.hub.CollectCrew(ctx, f.host.ID)
	_, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: f.id})
	wantOK(t, "taking it out of the crew", err)
	eventually(t, 20*time.Second, func() bool {
		f.hub.CollectCrew(ctx, f.host.ID)
		_, err := f.hub.Store().LastCrewLink(ctx, f.id)
		return errors.Is(err, store.ErrNotFound)
	}, "the link stays")
	_, err = f.app.ThreadDelete(ctx, f.id)
	wantOK(t, "deleting it", err)
	if _, err := f.machine.Store().GetThread(ctx, f.id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the thread is still there: %v", err)
	}
	if l := launchByID(t, f.app, f.params.ID); l != nil {
		t.Errorf("its start is still there: %+v", l)
	}
}

// If the machine has no such thread, the call ends the failed start as before.
func TestEndingAStartThatNeverArrived(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	if _, err := f.there.ThreadDelete(ctx, f.id); err != nil {
		t.Fatal(err)
	}
	if th, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id}); err == nil {
		t.Errorf("unarchiving it = %+v", th)
	}
	if launchByID(t, f.app, f.params.ID) == nil {
		t.Error("unarchiving it ended the start")
	}
	th, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id, Value: true})
	if err != nil || !th.Archived {
		t.Errorf("archiving it = %+v, %v", th, err)
	}
	if !f.stopped(t) {
		t.Error("a thread that still comes would run")
	}
	var launches protocol.LaunchListResult
	if err := f.app.Call(ctx, protocol.MethodLaunchList, struct{}{}, &launches); err != nil || len(launches.Launches) != 0 {
		t.Errorf("launches = %+v, %v", launches, err)
	}
}

// A second try that is stopped says nothing about the thread of the first.
func TestStoppingARetryKeepsTheThread(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	f.link.hold.Lock()
	err := f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: f.params.ID}, nil)
	if err == nil {
		err = f.app.Call(ctx, protocol.MethodLaunchDismiss, protocol.IDParams{ID: f.params.ID}, nil)
	}
	f.link.hold.Unlock()
	wantOK(t, "stopping the retry", err)
	f.checkStays(t)
}

// The Captain is on a VM, so its calls come through the hub. While the second try
// runs, they go to the machine that may have the thread from the first.
func TestACaptainOnAVMEndsARetry(t *testing.T) {
	for _, what := range []string{"stop", "archive"} {
		t.Run(what, func(t *testing.T) {
			ctx := t.Context()
			kirk := newVMCaptainFixture(t, 0)
			p := crewParams("Painter")
			p.ProjectID = ""
			f := loseStart(t, kirk.crewFixture, kirk.agent, p, nil)
			letGo := f.hub.HoldCrewOn(f.host.ID) // The retry waits for it.
			err := f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: f.params.ID}, nil)
			wantOK(t, "the retry", err)
			if what == "stop" {
				_, err = kirk.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: f.id})
			} else {
				_, err = kirk.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id, Value: true})
			}
			letGo()
			wantOK(t, what, err)
			if l := launchByID(t, f.app, f.params.ID); l != nil {
				t.Errorf("the retry goes on: %+v", l)
			}
			if th := f.checkStays(t); th.Archived != (what == "archive") {
				t.Errorf("the thread = %+v", th)
			}
		})
	}
}

// Who stops a start that runs wants no thread. One that was made all the same is
// archived once, whatever is in it. Only the user deletes it.
func TestStoppingAStartArchives(t *testing.T) {
	for what, c := range map[string]struct{ noPrompt bool }{
		"with a prompt":    {},
		"without a prompt": {noPrompt: true},
	} {
		t.Run(what, func(t *testing.T) {
			ctx := t.Context()
			crew, p := newCrewFixture(t, 0), crewParams("Painter")
			if c.noPrompt {
				p.Prompt = ""
			}
			f := loseStart(t, crew, crew.agent(t, crew.captain.ID), p, func(f *lostStart) {
				if _, err := f.app.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: f.id}); err != nil {
					t.Error(err)
				}
				f.work(t)
			})
			eventually(t, 20*time.Second, func() bool {
				f.hub.CollectCrew(ctx, f.host.ID)
				th, err := f.machine.Store().GetThread(ctx, f.id)
				return err != nil || th.Archived
			}, "the thread of the stopped start isn't archived")
			f.checkStays(t)
			if !f.has(t, "Mix the red") {
				t.Error("the user's message is gone")
			}
			list, err := f.app.ThreadList(ctx, protocol.ThreadListParams{CaptainID: f.captain.ID, IncludeArchived: true, IncludeSubagent: true})
			if err != nil || !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool { return th.ID == f.id && th.Archived && th.HostID == f.host.ID }) {
				t.Errorf("it isn't listed as archived: %+v, %v", list, err)
			}
			// The user brings it back, and it stays so.
			_, err = f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id})
			wantOK(t, "bringing it back", err)
			f.hub.ArchiveStoppedCrew(f.id) // As by a collection from before that.
			if th := f.checkStays(t); th.Archived {
				t.Error("it was archived again")
			}
			_, err = f.app.ThreadDelete(ctx, f.id)
			wantOK(t, "deleting it", err)
			if _, err := f.machine.Store().GetThread(ctx, f.id); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("the thread is still there: %v", err)
			}
		})
	}
}

// stopped reports whether the hub still has to archive the thread, if it turns up.
func (f *lostStart) stopped(t *testing.T) bool {
	t.Helper()
	recs, err := f.hub.Store().ListLaunches(t.Context())
	if err != nil || len(recs) != 1 {
		t.Fatalf("launches = %+v, %v", recs, err)
	}
	return recs[0].Params.Crew.Stopped
}

// The machine can still be making the thread when the hub asks it for it.
func TestAStoppedStartWaitsForItsThread(t *testing.T) {
	ctx := t.Context()
	remove := func(f *lostStart) {
		if _, err := f.there.ThreadDelete(ctx, f.id); err != nil {
			t.Error(err)
		}
	}
	t.Run("the first", func(t *testing.T) {
		f := newLostStart(t, func(f *lostStart) {
			if _, err := f.app.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: f.id}); err != nil {
				t.Error(err)
			}
			remove(f)
		})
		f.hub.ArchiveStoppedCrew(f.id)
		time.Sleep(500 * time.Millisecond)
		if !f.stopped(t) {
			t.Error("the hub no longer waits for the thread")
		}
	})
	t.Run("a retry", func(t *testing.T) {
		f := newLostStart(t, nil)
		remove(f)
		letGo := f.hub.HoldCrewOn(f.host.ID)
		defer letGo()
		wantOK(t, "the retry", f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: f.params.ID}, nil))
		_, err := f.app.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: f.id})
		wantOK(t, "stopping it", err)
		if !f.stopped(t) {
			t.Error("a thread that the retry makes would run")
		}
	})
}

// A second try finds the thread of the first. If its prompt fails, the thread stays.
func TestAFailedRetryKeepsTheThread(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	f.work(t)
	_, err := f.machine.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE command_receipts SET command_type = 'broken' WHERE command_id = ?`, Args: []any{"crew:" + f.id + ":prompt"}}})
	if err != nil {
		t.Fatal(err)
	}
	wantOK(t, "the retry", f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: f.params.ID}, nil))
	if l := waitLaunch(t, f.app, f.params.ID, protocol.LaunchFailed); !strings.Contains(l.Error, "command ID") {
		t.Errorf("the retry says %q", l.Error)
	}
	f.checkStays(t)
	if !f.has(t, "Mix the red") {
		t.Error("the user's message is gone")
	}
}

// The VM of such a thread sleeps, and the user can still find and delete it.
func TestTheVMOfAStoppedStartSleeps(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	// As if the start was stopped just before the thread was there.
	recs, err := f.hub.Store().ListLaunches(ctx)
	if err != nil || len(recs) != 1 {
		t.Fatalf("launches = %+v, %v", recs, err)
	}
	recs[0].Launch.Status, recs[0].Params.Crew.Stopped = protocol.LaunchDismissed, true
	if err := f.hub.Store().SaveLaunch(ctx, recs[0]); err != nil {
		t.Fatal(err)
	}
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	eventually(t, 30*time.Second, func() bool {
		f.hub.CollectCrew(ctx, painter.HostID)
		h, err := f.hub.Store().GetHost(ctx, painter.HostID)
		return err == nil && h.Status == protocol.HostStatusStopped
	}, "the VM doesn't sleep")
	list, err := f.app.ThreadList(ctx, protocol.ThreadListParams{CaptainID: f.captain.ID, IncludeArchived: true, IncludeSubagent: true})
	if err != nil || !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool { return th.ID == painter.ID && th.Archived }) {
		t.Errorf("it isn't listed as archived: %+v, %v", list, err)
	}
	del := protocol.ThreadDeleteParams{ID: painter.ID}
	refusal := f.app.Call(ctx, protocol.MethodThreadDelete, del, nil)
	wantRefusal(t, "deleting it with its VM", refusal, protocol.ErrCodeConflict, "would also delete the sandbox")
	del = agreedThreadDelete(t, del.ID, refusal)
	wantOK(t, "deleting it as the user confirms", f.app.Call(ctx, protocol.MethodThreadDelete, del, nil))
	if left, err := f.adapter.List(ctx, nil); err != nil || len(left) != 0 {
		t.Errorf("VMs left: %+v, %v", left, err)
	}
}

// The machine makes the thread but refuses its first message. The thread stays, in
// the crew, and a retry sends the message.
func TestAThreadWhoseFirstMessageFailsStays(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 0)
	machine := startTestServer(t)
	there := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	pair, err := there.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: machine.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	sql := func(text string) {
		t.Helper()
		if _, err := machine.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
			t.Fatal(err)
		}
	}
	// The ID of the message is taken as soon as the thread is there.
	sql(`CREATE TRIGGER taken AFTER INSERT ON threads BEGIN
		INSERT INTO command_receipts (command_id, thread_id, command_type, accepted_at) VALUES ('crew:' || NEW.id || ':prompt', NEW.id, 'other', 1); END`)
	p := crewParams("Painter")
	p.HostID, p.WorktreeMode = host.ID, "scratch"
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); !strings.Contains(l.Error, "its first message failed") {
		t.Errorf("the start says %q", l.Error)
	}
	id := res.Thread.ID
	for range 3 {
		f.hub.CollectCrew(ctx, host.ID)
	}
	th, err := machine.Store().GetThread(ctx, id)
	if err != nil || th.CaptainID != f.captain.ID {
		t.Fatalf("the thread there = %+v, %v", th, err)
	}
	crew, err := f.app.CaptainCrewList(ctx, f.captain.ID)
	if err != nil || len(crew.Threads) != 1 || crew.Threads[0].ID != id || crew.Threads[0].HostID != host.ID {
		t.Errorf("crew = %+v, %v", crew, err)
	}
	sql(`DROP TRIGGER taken`)
	sql(`DELETE FROM command_receipts WHERE command_type = 'other'`)
	wantOK(t, "the retry", f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil))
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchDone); l.Thread == nil || l.Thread.ID != id {
		t.Errorf("the retry made %+v", l.Thread)
	}
	if !userSaid(t, machine, id, p.Prompt) {
		t.Error("the thread doesn't have its first message")
	}
}

// The same on the hub itself, for a Captain on a VM and for one here.
func TestCrewOnTheHubWhoseFirstMessageFails(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 0)
	sql := func(text string) {
		t.Helper()
		if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text}}); err != nil {
			t.Fatal(err)
		}
	}
	taken := func(id string) string {
		return `CREATE TRIGGER taken AFTER INSERT ON threads BEGIN
			INSERT INTO command_receipts (command_id, thread_id, command_type, accepted_at) VALUES ('crew:' || ` + id + ` || ':prompt', NEW.id, 'other', 1); END`
	}
	has := func(id, text string) {
		t.Helper()
		// The second message may move from the queue to the chat between
		// the two reads in ListMessages.
		eventually(t, 5*time.Second, func() bool {
			return userSaid(t, f.hub, id, text)
		}, "the thread doesn't have the message "+text)
	}
	start := func(title string) (protocol.CrewStartParams, *protocol.CrewStartResult, error) {
		p := crewParams(title)
		p.HostID, p.WorktreeMode, p.ProjectID, p.PermissionMode = "local", "scratch", "", protocol.PermissionSupervised
		res, err := f.agent.CaptainCrewStart(ctx, p)
		return p, res, err
	}

	sql(taken("NEW.id"))
	p, res, err := start("Painter")
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	sql(`DROP TRIGGER taken`)
	id := res.Thread.ID
	for name, by := range map[string]*client.Client{"the user": f.app, "the Captain": f.agent} {
		if th, err := by.ThreadGet(ctx, id); err != nil || th.LastError != "" {
			t.Errorf("%s gets %+v, %v; want the thread itself", name, th, err)
		}
		_, err := by.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Use red, says " + name})
		wantOK(t, "a message of "+name, err)
		has(id, "Use red, says "+name)
	}
	_, err = f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true})
	wantOK(t, "archiving it", err)
	if th, err := f.hub.Store().GetThread(ctx, id); err != nil || !th.Archived {
		t.Errorf("the thread = %+v, %v", th, err)
	}

	eventually(t, 20*time.Second, func() bool { // Once the hub's record says that it is archived.
		crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID)
		return err == nil && len(crew.Threads) == 0
	}, "the archived thread is still in the crew")
	// Its access is what the user gives it, not what the start asked for.
	other, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Other", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	stranger := newAgentClient(t, f.hub, other.ID)
	send := func(by *client.Client) error {
		_, err := by.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Paint it black"})
		return err
	}
	setMode := func(mode protocol.PermissionMode) {
		t.Helper()
		_, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, PermissionMode: &mode})
		wantOK(t, "setting its access", err)
	}
	setMode(protocol.PermissionSupervised)
	wantOK(t, "a message to a supervised thread", send(stranger))
	setMode(protocol.PermissionFullAccess)
	wantForbidden(t, "a message to one that may do more now", send(stranger))
	// Once it has left the crew, the start doesn't bring it back.
	_, err = f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: id})
	wantOK(t, "taking it out of the crew", err)
	eventually(t, 20*time.Second, func() bool {
		_, err := f.hub.Store().LastCrewLink(ctx, id)
		return errors.Is(err, store.ErrNotFound)
	}, "the link stays")
	wantRefusal(t, "a message of its former Captain", send(f.agent), protocol.ErrCodeNotFound, "isn't crew")
	if crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID); err != nil || len(crew.Threads) != 0 {
		t.Errorf("after it left, the crew are %+v, %v", crew, err)
	}
	_, err = f.app.ThreadDelete(ctx, id)
	wantOK(t, "deleting it", err)
	if l := launchByID(t, f.app, p.ID); l != nil {
		t.Errorf("its start is still there: %+v", l)
	}
	if th, err := f.app.ThreadGet(ctx, id); err == nil {
		t.Errorf("the deleted thread is back: %+v", th)
	}

	sql(`CREATE TRIGGER broken BEFORE INSERT ON threads BEGIN INSERT INTO nowhere VALUES (1); END`)
	if p, res, err = start("Tester"); err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	sql(`DROP TRIGGER broken`)
	_, err = f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: res.Thread.ID, Value: true})
	wantOK(t, "archiving one that was never made", err)
	if l := launchByID(t, f.app, p.ID); l != nil {
		t.Errorf("its start is still there: %+v", l)
	}

	p = crewParams("Writer")
	p.HostID, p.WorktreeMode = "local", "scratch"
	sql(taken("'" + p.ID + "'"))
	here := f.crewFixture.agent(t, f.captain.ID)
	_, err = here.CaptainCrewStart(ctx, p)
	sql(`DROP TRIGGER taken`)
	crew, lerr := f.hub.Store().ListCaptainCrew(ctx, f.captain.ID)
	if lerr != nil || len(crew) != 1 {
		t.Fatalf("crew = %+v, %v", crew, lerr)
	}
	wantRefusal(t, "a start on the Captain's own machine", err, protocol.ErrCodeInternal, "Thread "+crew[0].ID+" is there")
	_, err = here.MessageSend(ctx, protocol.MessageSendParams{ThreadID: crew[0].ID, Text: p.Prompt})
	wantOK(t, "the message after that", err)
	has(crew[0].ID, p.Prompt)
}
