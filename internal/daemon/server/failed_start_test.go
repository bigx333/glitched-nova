package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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
	res, err := f.by.CaptainCrewStart(ctx, f.params)
	if err == nil && res.Starting {
		f.id = res.Thread.ID
		deadline := time.Now().Add(15 * time.Second)
		for !f.made(t) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if during != nil {
			during(f)
		}
	}
	f.link.down.Store(true)
	f.link.breakAll()
	f.link.hold.Unlock()
	if err != nil || f.id == "" || !f.made(t) {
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
	res, err := f.machine.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: f.id})
	return err == nil && slices.ContainsFunc(res.Messages, func(m protocol.Message) bool { return m.Role == protocol.RoleUser && m.Text == text })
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

// If the machine has no such thread, the call ends the failed start as before.
func TestEndingAStartThatNeverArrived(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	if _, err := f.there.ThreadDelete(ctx, f.id); err != nil {
		t.Fatal(err)
	}
	th, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id, Value: true})
	if err != nil || !th.Archived {
		t.Errorf("archiving it = %+v, %v", th, err)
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
			f.link.hold.Lock()
			if err := f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: f.params.ID}, nil); err != nil {
				f.link.hold.Unlock()
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				var err error
				if what == "stop" {
					_, err = kirk.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: f.id})
				} else {
					_, err = kirk.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id, Value: true})
				}
				done <- err
			}()
			time.Sleep(500 * time.Millisecond) // The call is on its way while the retry waits.
			f.link.hold.Unlock()
			wantOK(t, what, <-done)
			if th := f.checkStays(t); th.Archived != (what == "archive") {
				t.Errorf("the thread = %+v", th)
			}
		})
	}
}

// The hub can have a copy of the thread, which nothing may touch in its place.
func TestEndingALostStartSparesACopy(t *testing.T) {
	ctx := t.Context()
	f := newLostStart(t, nil)
	copied := createOn(t, f.hub, protocol.ThreadCreateParams{ID: f.id})
	_, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id, Value: true})
	wantOK(t, "archiving it", err)
	if th := f.checkStays(t); !th.Archived {
		t.Error("the thread isn't archived")
	}
	_, err = f.app.ThreadDelete(ctx, f.id)
	wantOK(t, "deleting it", err)
	if _, err := f.machine.Store().GetThread(ctx, f.id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the thread is still there: %v", err)
	}
	if th, err := f.hub.Store().GetThread(ctx, f.id); err != nil || th.Archived || th.Title != copied.Title {
		t.Errorf("the copy = %+v, %v", th, err)
	}
}

// Who stops a start that runs wants no thread. One that was made all the same is
// archived once, whatever is in it. Only the user deletes it.
func TestStoppingAStartArchives(t *testing.T) {
	for what, c := range map[string]struct{ noPrompt, copied bool }{
		"with a prompt":     {},
		"without a prompt":  {noPrompt: true},
		"a copy on the hub": {copied: true},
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
				if c.copied {
					createOn(t, f.hub, protocol.ThreadCreateParams{ID: f.id})
				}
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
			if c.copied {
				if th, err := f.hub.Store().GetThread(ctx, f.id); err != nil || th.Archived {
					t.Errorf("the copy = %+v, %v", th, err)
				}
				return
			}

			list, err := f.app.ThreadList(ctx, protocol.ThreadListParams{IncludeArchived: true})
			if err != nil || !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool { return th.ID == f.id && th.Archived && th.HostID == f.host.ID }) {
				t.Errorf("it isn't listed as archived: %+v, %v", list, err)
			}
			var crewList protocol.ThreadListResult // As the Captain's overview asks for it.
			err = f.app.Call(ctx, protocol.MethodThreadList, protocol.ThreadListParams{HostID: "local", CaptainID: f.captain.ID, IncludeArchived: true, IncludeSubagent: true}, &crewList)
			if err != nil || !slices.ContainsFunc(crewList.Threads, func(th protocol.Thread) bool { return th.ID == f.id && th.Archived }) {
				t.Errorf("the Captain's archived crew = %+v, %v", crewList, err)
			}
			// The user brings it back, and it stays so.
			_, err = f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.id})
			wantOK(t, "bringing it back", err)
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
	list, err := f.app.ThreadList(ctx, protocol.ThreadListParams{IncludeArchived: true})
	if err != nil || !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool { return th.ID == painter.ID && th.Archived }) {
		t.Errorf("it isn't listed as archived: %+v, %v", list, err)
	}
	del := protocol.ThreadDeleteParams{ID: painter.ID}
	wantRefusal(t, "deleting it with its VM", f.app.Call(ctx, protocol.MethodThreadDelete, del, nil), protocol.ErrCodeConflict, "would also delete the sandbox")
	del.DeleteSandbox, del.AllowHistoryLoss = true, true
	wantOK(t, "deleting it as the user confirms", f.app.Call(ctx, protocol.MethodThreadDelete, del, nil))
	if left, err := f.adapter.List(ctx, nil); err != nil || len(left) != 0 {
		t.Errorf("VMs left: %+v, %v", left, err)
	}
}
