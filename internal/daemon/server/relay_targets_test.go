package server_test

import (
	"testing"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

// What a Captain on a VM asks of its crew goes to the machine that the hub has on
// record for it, not to a copy on the hub.
func TestCaptainOnAVMReachesNoCopyOfItsCrew(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	painter := f.start(t, crewParams("Painter"))
	copied := createOn(t, f.hub, protocol.ThreadCreateParams{ID: painter.ID, PermissionMode: protocol.PermissionFullAccess})

	if th, err := f.agent.ThreadGet(ctx, painter.ID); err != nil || th.Title != painter.Title {
		t.Errorf("the painter = %+v, %v", th, err)
	}
	_, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter.ID, Text: "Mix the red"})
	wantOK(t, "a message", err)
	title := "Red"
	_, err = f.agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: painter.ID, Title: &title})
	wantOK(t, "a new title", err)
	_, err = f.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: painter.ID})
	wantOK(t, "a stop", err)
	_, err = f.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: painter.ID, Value: true})
	wantOK(t, "archiving it", err)

	if th, err := f.vms[1].Store().GetThread(ctx, painter.ID); err != nil || th.Title != title || !th.Archived {
		t.Errorf("the painter = %+v, %v", th, err)
	}
	if th, err := f.hub.Store().GetThread(ctx, painter.ID); err != nil || th.Title != copied.Title || th.Archived {
		t.Errorf("the copy = %+v, %v", th, err)
	}
	if msgs, err := f.hub.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: painter.ID}); err != nil || len(msgs.Messages) != 0 {
		t.Errorf("the copy got %+v, %v", msgs, err)
	}
}

// The crew of a Captain on a VM may do what the user gave that Captain, not what a
// copy of it on the hub has.
func TestACopyOfACaptainRaisesNoCrew(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 2)
	painter := f.start(t, crewParams("Painter"))
	full := protocol.PermissionFullAccess
	for i, id := range []string{f.kirk.ID, painter.ID} { // What a machine says of its own thread.
		if _, err := f.vms[i].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: id, PermissionMode: &full}); err != nil {
			t.Fatal(err)
		}
	}
	createOn(t, f.hub, protocol.ThreadCreateParams{ID: f.kirk.ID, Kind: protocol.ThreadKindCaptain, PermissionMode: full})
	for name, agent := range map[string]*client.Client{"Captain": f.agent, "crew": newAgentClient(t, f.vms[1], painter.ID)} {
		p := crewParams("Mate of " + name)
		p.ShareWith, p.PermissionMode = painter.ID, full
		_, err := agent.CaptainCrewStart(ctx, p)
		wantRefusal(t, "crew of the "+name+" with more rights than the user gave", err, protocol.ErrCodeForbidden, string(protocol.PermissionAutoEdit))
		p.ID, p.PermissionMode = p.ID+"_2", ""
		started, err := agent.CaptainCrewStart(ctx, p)
		if err != nil {
			t.Fatalf("crew of the %s: %v", name, err)
		}
		waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
		if th, err := f.vms[1].Store().GetThread(ctx, started.Thread.ID); err != nil || th.PermissionMode != protocol.PermissionAutoEdit {
			t.Errorf("crew of the %s = %+v, %v", name, th, err)
		}
	}
}

// The user is only asked about a thread that was found here, not about a copy that
// turned up since.
func TestTheUserIsNotAskedAboutACopy(t *testing.T) {
	e, peer := newAgentAccessEnv(t), startTestServer(t)
	connectTo(t, e.srv, peer)
	own := e.thread(t, protocol.PermissionSupervised)
	there := createOn(t, peer, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionFullAccess})
	check, _ := agentCall(t, e.srv, own.ID, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: there.ID, Text: "Hi", MayAskUser: true})
	createOn(t, e.srv, protocol.ThreadCreateParams{ID: there.ID, PermissionMode: protocol.PermissionFullAccess})
	wantRefusal(t, "the message", check(), protocol.ErrCodeForbidden, "ask the user to send it there themselves")
}
