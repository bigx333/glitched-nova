package server_test

import (
	"strings"
	"testing"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/protocol"
)

// New Captains run only in sandboxes that the hub made. Those from before that
// go on where they are.
func TestCaptainsOnlyInSandboxes(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 2)
	close(f.adapter.gate)

	machine := startTestServer(t)
	machineCli := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	pair, err := machineCli.HostPairCreate(ctx, protocol.HostPairCreateParams{})
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: machine.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	// Calling a machine a sandbox doesn't make it one.
	other := startTestServer(t)
	posing, err := f.app.HostAdd(ctx, protocol.HostAddParams{
		Name: "posing", Kind: protocol.HostKindSandbox, Transport: protocol.HostTransportDirect, HTTPURL: other.URL(), WSURL: other.WSURL(), Token: other.Tokens().Full,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderDocker, SandboxID: "sbx-posing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	box, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "bridge"})
	if err != nil || box.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", box, err)
	}
	project := func(hostID string) string {
		t.Helper()
		p, err := f.app.ProjectCreate(ctx, protocol.ProjectCreateParams{HostID: hostID, Name: "app " + hostID, RootPath: initTempGitRepo(t)})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	thread := func(hostID, projectID string) string {
		t.Helper()
		th, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: hostID, ProjectID: projectID, Title: "Plain", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	create := func(hostID, projectID string) error {
		_, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: hostID, ProjectID: projectID, Title: "Kirk", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
		return err
	}
	createThread := func(hostID, projectID string) error {
		_, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, HostID: hostID, ProjectID: projectID, Title: "Kirk", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
		return err
	}
	promote := func(threadID string) error {
		_, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: threadID})
		return err
	}
	move := func(threadID, hostID string) error {
		_, err := f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: threadID, TargetHostID: hostID, WorktreeMode: "scratch"})
		return err
	}

	workshop, inBox := project(host.ID), project(box.Host.ID)
	const why = "sandbox that Nova made"
	refused := func(what string, err error, says ...string) {
		t.Helper()
		wantRefusal(t, what, err, protocol.ErrCodeForbidden, append(says, why)...)
	}
	refused("captain.create on the hub", create("local", f.project.ID), hostname(t))
	refused("captain.create without a machine", create("", f.project.ID))
	refused("captain.create on a machine", create(host.ID, workshop), "workshop")
	refused("captain.create for a machine's project", create("", workshop), "workshop")
	refused("captain.create on a posing machine", create(posing.ID, workshop), "posing")
	refused("thread.create on the hub", createThread("", f.project.ID))
	refused("thread.create on a machine", createThread(host.ID, workshop), "workshop")
	refused("promoting on the hub", promote(thread("", f.project.ID)))
	refused("promoting on a machine", promote(thread(host.ID, workshop)), "workshop")
	refused("moving to a machine", move(f.captain.ID, host.ID), "workshop")

	launched := startLaunch(t, f.app, protocol.LaunchStartParams{ID: "pending-local", Title: "Kirk", Captain: &protocol.CaptainCreateParams{ProjectID: f.project.ID, Title: "Kirk"}})
	if l := waitLaunch(t, f.app, launched.ID, protocol.LaunchFailed); !strings.Contains(l.Error, why) {
		t.Errorf("launch on the hub = %+v", l)
	}

	if err := create(box.Host.ID, inBox); err != nil {
		t.Errorf("captain.create on a sandbox: %v", err)
	}
	if err := createThread("", inBox); err != nil {
		t.Errorf("thread.create on a sandbox: %v", err)
	}
	if err := promote(thread(box.Host.ID, inBox)); err != nil {
		t.Errorf("promoting on a sandbox: %v", err)
	}
	res, err := f.app.CaptainList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range res.Captains {
		if c.HostID == box.Host.ID {
			refused("moving off a sandbox to the hub", move(c.ID, "local"))
			break
		}
	}

	// One from before still works, and can move into a sandbox.
	title := "Apollo 2"
	if th, err := f.app.CaptainUpdate(ctx, protocol.CaptainUpdateParams{ID: f.captain.ID, Title: &title}); err != nil || th.Title != title {
		t.Errorf("renaming: %+v, %v", th, err)
	}
	if err := promote(f.captain.ID); err != nil {
		t.Errorf("a Captain is promoted again: %v", err)
	}
	if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.captain.ID, Text: "Go on"}); err != nil {
		t.Errorf("a message: %v", err)
	}
	f.spawn(t, crewParams("Painter"))
	old := captaintest.OnHub(t, f.hub.Store(), protocol.CaptainCreateParams{ProjectID: f.project.ID, Title: "Gemini", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err := move(old.ID, box.Host.ID); err != nil {
		t.Errorf("moving into a sandbox: %v", err)
	}
}
