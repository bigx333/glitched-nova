package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// lostStart starts crew on a machine of the user that makes it, though the answer
// never arrives. So the start fails, and the hub only has the link. The user then
// writes to the thread there.
type lostStart struct {
	*crewFixture
	machine *server.Server
	there   *client.Client
	link    *silentLink
	host    *protocol.Host
	id      string
	params  protocol.CrewStartParams
}

func newLostStart(t *testing.T) *lostStart {
	t.Helper()
	ctx := t.Context()
	f := &lostStart{crewFixture: newCrewFixture(t, 0), machine: startTestServer(t), link: newSilentLink(t)}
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
	f.params = crewParams("Painter")
	f.params.HostID, f.params.WorktreeMode = f.host.ID, "scratch"
	f.link.hold.Lock()
	res, err := f.agent(t, f.captain.ID).CaptainCrewStart(ctx, f.params)
	if err == nil && res.Starting {
		f.id = res.Thread.ID
		deadline := time.Now().Add(15 * time.Second)
		for f.prompts(t) == 0 && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	f.link.down.Store(true)
	f.link.breakAll()
	f.link.hold.Unlock()
	if err != nil || f.id == "" || f.prompts(t) == 0 {
		t.Fatalf("the machine never made the thread: %+v, %v", res, err)
	}
	waitLaunch(t, f.app, f.params.ID, protocol.LaunchFailed)
	f.link.down.Store(false)
	if _, err := f.app.HostConnect(ctx, f.host.ID); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *lostStart) prompts(t *testing.T) int {
	t.Helper()
	res, err := f.machine.Store().ListMessages(t.Context(), protocol.MessageListParams{ThreadID: f.id})
	if err != nil {
		return 0
	}
	return len(slices.DeleteFunc(res.Messages, func(m protocol.Message) bool { return m.Role != protocol.RoleUser }))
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
		t.Fatalf("the thread with the user's work is gone: %v", err)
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
			f := newLostStart(t)
			f.work(t)
			wantOK(t, what, do(t, f))
			if th := f.checkStays(t); th.Archived != (what == "archive") {
				t.Errorf("the thread = %+v", th)
			}
		})
	}
}
