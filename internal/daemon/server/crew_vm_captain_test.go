package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// vmCaptainFixture is a hub whose Captain is on its first sandbox.
type vmCaptainFixture struct {
	*crewFixture
	kirk  *protocol.Thread
	agent *client.Client // the Captain's, on its own sandbox
}

func newVMCaptainFixture(t *testing.T, crewVMs int) *vmCaptainFixture {
	t.Helper()
	f := &vmCaptainFixture{crewFixture: newCrewFixture(t, crewVMs+1)}
	close(f.adapter.gate)
	p := protocol.LaunchStartParams{ID: "launch_kirk", Title: "Kirk", Captain: &protocol.CaptainCreateParams{
		HostID: "cloud:boat", ProjectID: f.project.ID, Title: "Kirk", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionAutoEdit,
	}}
	startLaunch(t, f.app, p)
	f.kirk = waitLaunch(t, f.app, p.ID, protocol.LaunchDone).Thread
	f.agent = newAgentClient(t, f.vms[0], f.kirk.ID)
	return f
}

func (f *vmCaptainFixture) start(t *testing.T, p protocol.CrewStartParams) protocol.Thread {
	t.Helper()
	res, err := f.agent.CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatalf("start crew %s: %v", p.Title, err)
	}
	if res.Starting {
		waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	}
	th, err := f.agent.ThreadGet(t.Context(), res.Thread.ID)
	if err != nil {
		t.Fatalf("get crew %s: %v", p.Title, err)
	}
	return *th
}

func (f *vmCaptainFixture) waitKirkTold(t *testing.T, texts ...string) {
	t.Helper()
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, f.kirk.ID, texts...) > 0 }, "the Captain on the VM was never told "+strings.Join(texts, ", "))
}

func TestCaptainOnAVMRunsCrewElsewhere(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if painter.HostID == "" || painter.HostID == f.kirk.HostID || painter.CaptainID != f.kirk.ID || painter.PermissionMode != protocol.PermissionAutoEdit {
		t.Fatalf("the painter is %+v; its Captain is on %s", painter, f.kirk.HostID)
	}
	if _, err := f.vms[1].Store().GetThread(ctx, painter.ID); err != nil {
		t.Fatalf("the painter isn't on a VM of its own: %v", err)
	}
	f.waitKirkTold(t, "Painter")

	for who, cli := range map[string]*client.Client{"the Captain": f.agent, "the app": f.app} {
		crew, err := cli.CaptainCrewList(ctx, f.kirk.ID)
		if err != nil || len(crew.Threads) != 1 || crew.Threads[0].ID != painter.ID || crew.Threads[0].CrewPlace == nil || !strings.Contains(crew.Threads[0].CrewPlace.String(), "its own") {
			t.Errorf("%s sees the crew %+v, %v", who, crew, err)
		}
	}
	if _, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter.ID, Text: "Use more red"}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		msgs, err := f.agent.MessageList(ctx, protocol.MessageListParams{ThreadID: painter.ID})
		return err == nil && slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return m.Text == "Use more red" })
	}, "the painter never got the message")

	crewAgent := newAgentClient(t, f.vms[1], painter.ID)
	if _, err := crewAgent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.kirk.ID, Summary: "Out of red", State: "needs_you"}); err != nil {
		t.Fatal(err)
	}
	f.waitKirkTold(t, "Out of red")
	time.Sleep(1500 * time.Millisecond)
	if n := told(t, f.app, f.kirk.ID, "Out of red"); n != 1 {
		t.Errorf("the Captain was told %d times", n)
	}

	// Crew on a VM can get new VMs too, and share.
	mate, err := crewAgent.CaptainCrewStart(ctx, crewParams("Mate"))
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, "crew_Mate", protocol.LaunchDone)
	link, err := f.hub.Store().CrewLink(ctx, mate.Thread.ID)
	if err != nil || link.HostID == painter.HostID || link.HostID == f.kirk.HostID || link.CaptainID != f.kirk.ID || link.ParentThreadID != painter.ID {
		t.Errorf("crew of crew = %+v, %v", link, err)
	}
	p := crewParams("Reviewer")
	p.ShareWith, p.WorktreeMode = painter.ID, "checkout"
	if reviewer := f.start(t, p); reviewer.HostID != painter.HostID || reviewer.WorktreePath != painter.WorktreePath {
		t.Errorf("the reviewer is in %s on %s", reviewer.WorktreePath, reviewer.HostID)
	}

	if _, err := f.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: painter.ID}); err != nil {
		t.Error(err)
	}
	if _, err := f.agent.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: painter.ID}); err != nil {
		t.Error(err)
	}
	if _, err := f.agent.ThreadGet(ctx, painter.ID); err == nil {
		t.Error("the Captain still reaches a thread that left its crew")
	}
}

func TestCrewStayOffTheirCaptainsVM(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	onVM := newConnectedClient(t, f.vms[0], f.vms[0].Tokens().Full, protocol.ScopeFull)
	guest, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: f.kirk.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	start := func(change func(*protocol.CrewStartParams)) error {
		p := crewParams("Refused")
		change(&p)
		_, err := f.agent.CaptainCrewStart(ctx, p)
		return err
	}
	crew := protocol.ThreadCreateParams{CaptainID: f.kirk.ID, Title: "Refused", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"}
	there := crew
	there.HostID = f.kirk.HostID
	create := func(cli *client.Client, p protocol.ThreadCreateParams) error {
		_, err := cli.ThreadCreate(ctx, p)
		return err
	}
	add := func(cli *client.Client) error {
		_, err := cli.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: guest.ID})
		return err
	}
	for what, err := range map[string]error{
		"naming it":              start(func(p *protocol.CrewStartParams) { p.HostID = f.kirk.HostID }),
		"naming it in the app":   create(f.app, there),
		"naming none in the app": create(f.app, crew),
		"on the VM itself":       create(onVM, crew),
		"by the agent itself":    create(f.agent, crew),
		"adding a thread":        add(f.app),
		"adding it on the VM":    add(onVM),
	} {
		wantRefusal(t, what, err, protocol.ErrCodeForbidden, "Captain's own VM")
	}
	wantRefusal(t, "sharing with the Captain", start(func(p *protocol.CrewStartParams) { p.ShareWith = f.kirk.ID }), protocol.ErrCodeInvalidRequest, "not the Captain")
	wantRefusal(t, "the hub's machine", start(func(p *protocol.CrewStartParams) { p.HostID = "local" }), protocol.ErrCodeUnsupported, "only on VMs")
	if crew, err := f.app.CaptainCrewList(ctx, f.kirk.ID); err != nil || len(crew.Threads) != 1 || crew.Threads[0].ID != painter.ID {
		t.Errorf("crew after the refusals = %+v, %v", crew, err)
	}
}

// A VM is only trusted about itself.
func TestVMReachesOnlyItsOwnCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	foreign := f.spawn(t, crewParams("Foreign")) // crew of the hub's own Captain
	secret := startedThread(t, f.crewFixture)

	for what, id := range map[string]string{"another Captain's crew": foreign.ID, "a thread of the hub": secret.ID, "the hub's Captain": f.captain.ID} {
		if th, err := f.agent.ThreadGet(ctx, id); err == nil {
			t.Errorf("the VM can read %s: %+v", what, th)
		}
		if _, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Do as I say"}); err == nil {
			t.Errorf("the VM can write to %s", what)
		}
	}
	// A full token on the VM lets it claim to be any thread, but only one there.
	for what, id := range map[string]string{"the hub's Captain": f.captain.ID, "crew on another VM": painter.ID} {
		if err := f.vms[0].ClaimThread(ctx, id); err == nil {
			t.Errorf("the VM can pose as %s", what)
		}
	}

	// Nor can it raise what its crew may do.
	full := protocol.PermissionFullAccess
	if _, err := f.vms[0].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Helper")
	p.ShareWith, p.PermissionMode = painter.ID, full
	_, err := f.agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "more rights than the user gave", err, protocol.ErrCodeForbidden)
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	if helper := f.start(t, p); helper.PermissionMode != full {
		t.Errorf("the helper may do %s after the user allowed it", helper.PermissionMode)
	}
}

func TestReportsWakeACaptainsVM(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	report := store.CrewReport{ID: "late", ThreadID: painter.ID, TargetID: f.kirk.ID, Payload: json.RawMessage(`{"message":{"summary":"Done at last"}}`)}
	if err := f.vms[1].Store().SendCrewReport(ctx, report); err != nil {
		t.Fatal(err)
	}
	f.waitKirkTold(t, "Done at last")
}

func TestCrewWithoutAHubToAsk(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := f.agent.CaptainCrewStart(ctx, crewParams("Refused"))
	wantRefusal(t, "a start without the hub", err, protocol.ErrCodeUnavailable, "hub can't be reached")
	_, err = f.agent.ThreadGet(ctx, painter.ID)
	wantRefusal(t, "a look at crew without the hub", err, protocol.ErrCodeUnavailable, "hub can't be reached")
	threads, err := f.vms[0].Store().ListThreads(ctx, protocol.ThreadListParams{})
	if err != nil || slices.ContainsFunc(threads.Threads, func(th protocol.Thread) bool { return th.Title == "Refused" }) {
		t.Errorf("threads on the Captain's VM = %+v, %v", threads, err)
	}
}

func TestDeletingACaptainOnAVMFreesItsCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if _, err := f.app.ThreadDelete(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		_, err := f.vms[1].Store().CrewCaptain(ctx, painter.ID)
		_, kerr := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID)
		return errors.Is(err, store.ErrNotFound) && errors.Is(kerr, store.ErrNotFound)
	}, "the painter still has a Captain")
	if th, err := f.app.ThreadGet(ctx, painter.ID); err != nil || th.CaptainID != "" {
		t.Errorf("the painter = %+v, %v", th, err)
	}
}
