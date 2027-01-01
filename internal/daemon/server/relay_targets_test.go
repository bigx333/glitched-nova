package server_test

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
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
	eventually(t, 20*time.Second, func() bool {
		th, err := f.vms[1].Store().GetThread(ctx, painter.ID)
		return err == nil && th.LastRunStatus == protocol.RunStatusCompleted && !th.AtWork()
	}, "the painter's first turn didn't end") // Until then a message only gets into its queue.
	_, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter.ID, Text: "Mix the red"})
	wantOK(t, "a message", err)
	list, err := f.agent.MessageList(ctx, protocol.MessageListParams{ThreadID: painter.ID})
	if err != nil || !slices.ContainsFunc(list.Messages, func(m protocol.Message) bool { return m.Text == "Mix the red" }) {
		t.Errorf("its messages = %+v, %v", list, err)
	}
	_, err = f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: painter.ID, Summary: "Use the big brush"})
	wantOK(t, "a notice", err)
	eventually(t, 20*time.Second, func() bool {
		return told(t, newConnectedClient(t, f.vms[1], f.vms[1].Tokens().Full, protocol.ScopeFull), painter.ID, "Use the big brush") == 1
	}, "the painter wasn't told")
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
	if items, err := f.hub.Store().ListTurnItems(ctx, painter.ID, ""); err != nil || len(items) != 0 {
		t.Errorf("the copy got %+v, %v", items, err)
	}

	if err := f.hub.Store().LeaveCrewLink(ctx, painter.ID, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: painter.ID, Title: &title})
	wantRefusal(t, "a title for one that leaves the crew", err, protocol.ErrCodeNotFound, painter.ID)
}

// Crew that is still starting is on no machine yet, so a thread with its ID on the
// hub is a copy as well.
func TestCaptainOnAVMReachesNoCopyOfStartingCrew(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	gate := make(chan struct{})
	f.adapter.gate = gate
	res, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter"))
	if err != nil || !res.Starting {
		t.Fatalf("the start = %+v, %v", res, err)
	}
	id := res.Thread.ID
	copied := createOn(t, f.hub, protocol.ThreadCreateParams{ID: id})
	if th, err := f.agent.ThreadGet(ctx, id); err != nil || th.Title != "Painter" {
		t.Errorf("the painter = %+v, %v", th, err)
	}
	title := "Red"
	for what, call := range map[string]func() error{
		"a message": func() error {
			_, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Hi"})
			return err
		},
		"a notice": func() error {
			_, err := f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: id, Summary: "Hi"})
			return err
		},
		"a title": func() error {
			_, err := f.agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, Title: &title})
			return err
		},
		"its messages": func() error {
			_, err := f.agent.MessageList(ctx, protocol.MessageListParams{ThreadID: id})
			return err
		},
	} {
		wantRefusal(t, what, call(), protocol.ErrCodeConflict, "still starting")
	}
	if th, err := f.hub.Store().GetThread(ctx, id); err != nil || th.Title != copied.Title {
		t.Errorf("the copy = %+v, %v", th, err)
	}
	close(gate)
	waitLaunch(t, f.app, "crew_Painter", protocol.LaunchDone)
}

// holdFile holds the nth attachment that goes to or from a VM until letGo is closed.
func (f *crewFixture) holdFile(n int32) (held, letGo chan struct{}) {
	held, letGo = make(chan struct{}, 1), make(chan struct{})
	var files atomic.Int32
	wait := func() {
		if files.Add(1) == n {
			held <- struct{}{}
			<-letGo
		}
	}
	f.adapter.onFile.Store(&wait)
	return held, letGo
}

// A start that has its machine has a link too, but the thread isn't there yet.
func TestCaptainOnAVMWaitsForLinkedCrewToRun(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	p := crewParams("Painter")
	p.AttachmentIDs = []string{attach(t, f.agent, f.kirk.ID, "plan.txt", "the plan")}
	held, letGo := f.holdFile(2) // The first brings the file to the hub, this one to the new VM.
	res, err := f.agent.CaptainCrewStart(ctx, p)
	if err != nil || !res.Starting {
		close(letGo)
		t.Fatalf("the start = %+v, %v", res, err)
	}
	id, title := res.Thread.ID, "Red"
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		close(letGo)
		t.Fatal("the file never went to the new VM")
	}
	if link, err := f.hub.Store().CrewLink(ctx, id); err != nil || link.CaptainID != f.kirk.ID {
		t.Errorf("the link = %+v, %v", link, err)
	}
	_, err = f.agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, Title: &title})
	wantRefusal(t, "a title", err, protocol.ErrCodeConflict, "still starting")
	_, err = f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: id, Summary: "Hi"})
	wantRefusal(t, "a notice", err, protocol.ErrCodeConflict, "still starting")
	_, err = f.agent.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: id})
	wantRefusal(t, "a removal", err, protocol.ErrCodeConflict, "still starting")
	close(letGo)
	waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	_, err = f.agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, Title: &title})
	wantOK(t, "a title once it runs", err)
}

// A message can be on its way to the launch when that ends.
func TestAMessageOutlivesTheStartOfItsCrew(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	gate := make(chan struct{})
	f.adapter.gate = gate
	res, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter"))
	if err != nil || !res.Starting {
		t.Fatalf("the start = %+v, %v", res, err)
	}
	message := protocol.MessageSendParams{ThreadID: res.Thread.ID, Text: "Look", AttachmentIDs: []string{attach(t, f.agent, f.kirk.ID, "plan.txt", "the plan")}}
	held, letGo := f.holdFile(1)
	sent := make(chan error, 1)
	go func() {
		_, err := f.agent.MessageSend(ctx, message)
		sent <- err
	}()
	select {
	case <-held:
	case err := <-sent:
		t.Fatalf("the message didn't wait for its file: %v", err)
	}
	close(gate)
	waitLaunch(t, f.app, "crew_Painter", protocol.LaunchDone)
	close(letGo)
	err = <-sent
	wantRefusal(t, "the message", err, protocol.ErrCodeConflict, "still starting")
	if refused, ok := errors.AsType[*protocol.RPCError](err); !ok || !refused.Retryable {
		t.Errorf("the refusal doesn't say to try again: %v", err)
	}
	_, err = f.agent.MessageSend(ctx, message)
	wantOK(t, "the message once more", err)
}

// A start that failed isn't still starting.
func TestCaptainOnAVMHearsThatItsCrewFailedToStart(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	mate := f.start(t, crewParams("Mate"))
	f.adapter.refusal = errors.New("out of paint")
	res, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter"))
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, "crew_Painter", protocol.LaunchFailed)
	_, err = f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: res.Thread.ID, Summary: "Hi"})
	id := res.Thread.ID
	wantRefusal(t, "a notice", err, protocol.ErrCodePrecondition, "didn't start")
	_, sendErr := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Hi"})
	wantRefusal(t, "a message", sendErr, protocol.ErrCodePrecondition, "didn't start")
	if text := err.Error() + sendErr.Error(); strings.Contains(text, "out of paint") {
		t.Errorf("the refusals tell why: %s", text)
	}

	// It can have made the thread before it failed, and then left the link.
	there := createOn(t, f.vms[1], protocol.ThreadCreateParams{ID: id, Title: "There"})
	if err := f.hub.Store().SaveCrewLink(ctx, store.CrewLink{ThreadID: id, HostID: mate.HostID, CaptainID: f.kirk.ID, Title: "Painter", ByHub: true}); err != nil {
		t.Fatal(err)
	}
	if th, err := f.agent.ThreadGet(ctx, id); err != nil || th.Title != there.Title {
		t.Errorf("the thread that it made = %+v, %v", th, err)
	}
	title := "Red"
	_, err = f.agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, Title: &title})
	wantOK(t, "a title", err)
	_, err = f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Mix the red"})
	wantOK(t, "a message", err)
	_, err = f.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: id})
	wantOK(t, "a stop", err)
	waitLaunch(t, f.app, "crew_Painter", protocol.LaunchFailed) // Dismissing it would delete the thread.
	_, err = f.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true})
	wantOK(t, "archiving it", err)
	waitLaunch(t, f.app, "crew_Painter", protocol.LaunchFailed)
	if th, err := f.vms[1].Store().GetThread(ctx, id); err != nil || !th.Archived {
		t.Errorf("the thread = %+v, %v", th, err)
	}
}

// Until then the launch answers an agent of the hub too, though the link has the machine.
func TestLaunchAnswersTheHubsAgentsWhileItRuns(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	agent := f.agent(t, f.captain.ID)
	p := crewParams("Painter")
	p.AttachmentIDs = []string{attach(t, agent, f.captain.ID, "plan.txt", "the plan")}
	held, letGo := f.holdFile(1)
	res, err := agent.CaptainCrewStart(ctx, p)
	if err != nil || !res.Starting {
		close(letGo)
		t.Fatalf("the start = %+v, %v", res, err)
	}
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		close(letGo)
		t.Fatal("the file never went to the new VM")
	}
	_, err = agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: res.Thread.ID, Text: "Hi"})
	wantRefusal(t, "a message", err, protocol.ErrCodeConflict, "still starting")
	close(letGo)
	waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
}

// Crew can change while the files of a message are on their way, first to the hub
// and then to the machine of the crew. The message goes nowhere then.
func TestAMessageAsksAgainAfterItsFiles(t *testing.T) {
	remove := func(t *testing.T, f *vmCaptainFixture, painter protocol.Thread) {
		_, err := f.app.CaptainCrewRemove(t.Context(), protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: painter.ID})
		wantOK(t, "the removal", err)
	}
	move := func(t *testing.T, f *vmCaptainFixture, painter protocol.Thread) {
		link, err := f.hub.Store().CrewLink(t.Context(), painter.ID)
		if err != nil {
			t.Error(err)
		}
		link.HostID = f.kirk.HostID
		if err := f.hub.Store().SaveCrewLink(t.Context(), link); err != nil {
			t.Error(err)
		}
	}
	for what, c := range map[string]struct {
		host   string
		file   int32
		change func(t *testing.T, f *vmCaptainFixture, painter protocol.Thread)
		text   string
	}{
		"removed on the way to the hub":        {"", 1, remove, "left the crew"},
		"removed on the way to the machine":    {"", 2, remove, "left the crew"},
		"moved on the way to the machine":      {"", 2, move, "left the crew"},
		"on the hub, removed on the way there": {"local", 1, remove, "isn't crew"},
		"on the hub, moved on the way there":   {"local", 1, move, "still starting"},
	} {
		t.Run(what, func(t *testing.T) {
			ctx := t.Context()
			f := newVMCaptainFixture(t, 1)
			p, machine := crewParams("Painter"), f.vms[1]
			if p.HostID = c.host; c.host != "" {
				machine = f.hub
			}
			painter := f.start(t, p)
			message := protocol.MessageSendParams{ThreadID: painter.ID, Text: "Look", AttachmentIDs: []string{attach(t, f.agent, f.kirk.ID, "plan.txt", "the plan")}}
			held, letGo := f.holdFile(c.file)
			sent := make(chan error, 1)
			go func() {
				_, err := f.agent.MessageSend(ctx, message)
				sent <- err
			}()
			select {
			case <-held:
			case err := <-sent:
				t.Fatalf("the message didn't wait for its file: %v", err)
			}
			c.change(t, f, painter)
			close(letGo)
			code := protocol.ErrCodeNotFound
			if c.text == "still starting" {
				code = protocol.ErrCodeConflict
			}
			wantRefusal(t, "the message", <-sent, code, c.text)
			msgs, err := machine.Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: painter.ID})
			if err != nil || slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return m.Text == "Look" }) {
				t.Errorf("the painter got %+v, %v", msgs, err)
			}
		})
	}
}

// An agent of the hub that may write to crew only as it is in the crew too can't any
// more if that ends after the check. One with full access never needed the crew.
func TestCrewThatLeftAfterTheCheck(t *testing.T) {
	for _, mode := range []protocol.PermissionMode{protocol.PermissionAutoEdit, protocol.PermissionFullAccess} {
		t.Run(string(mode), func(t *testing.T) { testCrewThatLeftAfterTheCheck(t, mode) })
	}
}

func testCrewThatLeftAfterTheCheck(t *testing.T, mode protocol.PermissionMode) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	// First, as news of the painter can start a turn, which keeps what it began with.
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &mode}); err != nil {
		t.Fatal(err)
	}
	painter := f.spawn(t, crewParams("Painter"))
	message, sendMessage := agentCall(t, f.hub, f.captain.ID, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: painter.ID, Text: "Look"})
	notice, sendNotice := agentCall(t, f.hub, f.captain.ID, protocol.MethodThreadNotify, protocol.ThreadNotifyParams{ThreadID: painter.ID, Summary: "Look"})
	wantOK(t, "the check of the message", message())
	wantOK(t, "the check of the notice", notice())
	_, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: painter.ID})
	wantOK(t, "the removal", err)
	if mode == protocol.PermissionFullAccess {
		wantOK(t, "the message", sendMessage())
		wantOK(t, "the notice", sendNotice())
		return
	}
	wantRefusal(t, "the message", sendMessage(), protocol.ErrCodeNotFound, "left the crew")
	wantRefusal(t, "the notice", sendNotice(), protocol.ErrCodeNotFound, "left the crew")
}

// A Captain is in its crew without being a member that could leave. So crew on the hub
// reaches it on its VM, also with less access and started by another of the crew.
func TestCrewOnTheHubReachesItsCaptainOnAVM(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	p := crewParams("Painter")
	p.HostID = "local"
	painter := f.start(t, p)
	p = crewParams("Mate")
	p.ShareWith, p.PermissionMode = painter.ID, protocol.PermissionSupervised
	mate, err := newAgentClient(t, f.hub, painter.ID).CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if mate.Starting {
		waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	}
	th, err := f.hub.Store().GetThread(ctx, mate.Thread.ID)
	if err != nil || th.PermissionMode != protocol.PermissionSupervised {
		t.Fatalf("the mate = %v, %s", err, th.PermissionMode)
	}
	if link, err := f.hub.Store().CrewLink(ctx, th.ID); err != nil || link.ParentThreadID != painter.ID || link.CaptainID != f.kirk.ID {
		t.Fatalf("the mate's link = %+v, %v", link, err)
	}
	agent := newAgentClient(t, f.hub, mate.Thread.ID)
	_, err = agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: "We need more red"})
	wantOK(t, "a message", err)
	_, err = agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.kirk.ID, Summary: "And blue"})
	wantOK(t, "a notice", err)
	f.waitKirkTold(t, "And blue")
	msgs, err := f.vms[0].Store().ListMessages(ctx, protocol.MessageListParams{ThreadID: f.kirk.ID})
	if err != nil || !slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return strings.Contains(m.Text, "We need more red") }) {
		t.Errorf("the Captain got %+v, %v", msgs, err)
	}
}

// The same while the machine of the crew wakes.
func TestANoticeAsksAgainAfterTheWake(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(painter.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	held, letGo := make(chan struct{}, 8), make(chan struct{})
	wait := func() { held <- struct{}{}; <-letGo }
	f.adapter.onStart.Store(&wait)
	_, err := f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: painter.ID, Summary: "Use more red"})
	wantOK(t, "the notice", err)
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		close(letGo)
		t.Fatal("its machine never woke")
	}
	_, err = f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: painter.ID})
	close(letGo)
	wantOK(t, "the removal", err)
	f.waitKirkTold(t, "not delivered", "left the crew", "Use more red")
	if n := told(t, newConnectedClient(t, f.vms[1], f.vms[1].Tokens().Full, protocol.ScopeFull), painter.ID, "Use more red"); n != 0 {
		t.Errorf("the painter was told %d times", n)
	}
}

// A Captain on record on a VM stays there, also when the user picks a copy of it.
func TestACopyOfACaptainIsNoneItself(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	before, err := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID)
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: f.kirk.HostID})
	if err != nil {
		t.Fatal(err)
	}
	createOn(t, f.hub, protocol.ThreadCreateParams{ID: f.kirk.ID, ProjectID: f.project.ID})
	_, err = f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.kirk.ID})
	wantRefusal(t, "making the copy a Captain", err, protocol.ErrCodeConflict, "already a Captain on "+host.Name)
	if th, err := f.hub.Store().GetThread(ctx, f.kirk.ID); err != nil || th.Kind != protocol.ThreadKindThread {
		t.Errorf("the copy = %+v, %v", th, err)
	}
	if now, err := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID); err != nil || now.HostID != before.HostID || now.PermissionMode != before.PermissionMode {
		t.Errorf("the record = %+v, %v; it was %+v", now, err, before)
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
	ctx := t.Context()
	e, peer := newAgentAccessEnv(t), startTestServer(t)
	connectTo(t, e.srv, peer)
	own := e.thread(t, protocol.PermissionSupervised)
	there := createOn(t, peer, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionFullAccess})
	check, _ := agentCall(t, e.srv, own.ID, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: there.ID, Text: "Hi", MayAskUser: true})
	createOn(t, e.srv, protocol.ThreadCreateParams{ID: there.ID, PermissionMode: protocol.PermissionFullAccess})
	wantRefusal(t, "the message", check(), protocol.ErrCodeForbidden, "ask the user to send it there themselves")

	// The hub has a row of its subagent on another machine, but that is not here.
	hosts, err := e.user.HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatal(err)
	}
	hostID := hosts.Hosts[slices.IndexFunc(hosts.Hosts, func(h protocol.Host) bool { return h.Name == "peer" })].ID
	parent := createOn(t, e.srv, protocol.ThreadCreateParams{PermissionMode: protocol.PermissionFullAccess})
	draft, err := e.user.SubagentDraft(ctx, protocol.SubagentDraftParams{ParentThreadID: parent.ID, Title: "Child", Prompt: "Help", HostID: hostID, ProviderID: provider.MockDriverID, ModelID: "mock-fast", PermissionMode: protocol.PermissionFullAccess})
	if err != nil {
		t.Fatal(err)
	}
	id := draft.Thread.ID
	if _, err := e.user.SubagentStart(ctx, protocol.SubagentStartParams{ParentThreadID: parent.ID, Ref: id, Placement: protocol.SubagentPlacementShared}); err != nil {
		t.Fatal(err)
	}
	sql := func(srv *server.Server, text string) {
		t.Helper()
		if _, err := srv.Store().WriteTx(ctx, []sqlite.Statement{{SQL: text, Args: []any{id}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, srv := range []*server.Server{e.srv, peer} {
		sql(srv, `UPDATE threads SET permission_mode = 'full_access' WHERE id = ?`) // Sharing a folder made it read-only.
	}
	check, _ = agentCall(t, e.srv, own.ID, protocol.MethodMessageSend, protocol.MessageSendParams{ThreadID: id, Text: "Hi", MayAskUser: true})
	sql(e.srv, `UPDATE threads SET host_id = '' WHERE id = ?`)
	wantRefusal(t, "the message to a subagent elsewhere", check(), protocol.ErrCodeForbidden, "ask the user to send it there themselves")
}
