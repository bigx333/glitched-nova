package server_test

import (
	"testing"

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
	f := newVMCaptainFixture(t, 1)
	full := protocol.PermissionFullAccess
	if _, err := f.vms[0].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	createOn(t, f.hub, protocol.ThreadCreateParams{ID: f.kirk.ID, Kind: protocol.ThreadKindCaptain, PermissionMode: full})
	p := crewParams("Painter")
	p.PermissionMode = full
	_, err := f.agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "crew with more rights than the user gave the Captain", err, protocol.ErrCodeForbidden)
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
