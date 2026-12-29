package server_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// New Captains run only in sandboxes that the hub manages. Those from before that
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
	const why = "sandbox that Nova manages"
	refused := func(what string, err error, says ...string) {
		t.Helper()
		wantRefusal(t, what, err, protocol.ErrCodeForbidden, append(says, why)...)
	}
	refused("captain.create on the hub", create("local", f.project.ID), hostname(t))
	refused("captain.create without a machine", create("", f.project.ID))
	refused("captain.create on a machine", create(host.ID, workshop), "workshop")
	refused("captain.create for a machine's project", create("", workshop), "workshop")
	refused("captain.create on a posing machine", create(posing.ID, workshop), "posing")
	// A sandbox keeps its host when it is named another way, like Docker's short IDs.
	f.adapter.mu.Lock()
	f.adapter.sandboxes["short"] = f.adapter.sandboxes[box.Sandbox.ID]
	f.adapter.mu.Unlock()
	if sb, err := f.app.SandboxStart(ctx, protocol.SandboxActionParams{SandboxID: "short", HostID: box.Host.ID}); err != nil || sb.ID != box.Sandbox.ID || sb.HostID != box.Host.ID {
		t.Errorf("started by another name: %+v, %v", sb, err)
	}
	f.adapter.mu.Lock()
	delete(f.adapter.sandboxes, "short")
	f.adapter.mu.Unlock()
	// Nor does starting a sandbox under a machine's ID, which agents may do.
	for _, id := range []string{"sbx-found", "sbx-stored"} {
		if id == "sbx-stored" {
			if _, err := f.hub.Store().UpsertSandbox(ctx, protocol.SandboxInstance{ID: id, ProviderID: protocol.SandboxProviderBoat, HostID: host.ID, State: sandbox.StateStopped}); err != nil {
				t.Fatal(err)
			}
		}
		f.adapter.mu.Lock()
		f.adapter.sandboxes[id] = protocol.SandboxInstance{ID: id, ProviderID: protocol.SandboxProviderBoat, State: sandbox.StateStopped}
		f.adapter.sandboxTargets[id] = f.vms[1] // Not the daemon of the bridge.
		f.adapter.mu.Unlock()
		_, serr := f.agent(t, f.captain.ID).SandboxStart(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: id, HostID: host.ID})
		if h, err := f.hub.Store().GetHost(ctx, host.ID); err != nil || h.Kind != protocol.HostKindMachine || h.Sandbox != nil {
			t.Errorf("starting %s (%v) made the machine %+v, %v", id, serr, h, err)
		}
		refused("captain.create on a machine after starting "+id, create(host.ID, workshop), "workshop")
	}
	refused("thread.create on the hub", createThread("", f.project.ID))
	refused("thread.create on a machine", createThread(host.ID, workshop), "workshop")
	refused("promoting on the hub", promote(thread("", f.project.ID)))
	refused("promoting on a machine", promote(thread(host.ID, workshop)), "workshop")
	refused("moving to a machine", move(f.captain.ID, host.ID), "workshop")

	launched := startLaunch(t, f.app, protocol.LaunchStartParams{ID: "pending-local", Title: "Kirk", Captain: &protocol.CaptainCreateParams{ProjectID: f.project.ID, Title: "Kirk"}})
	if l := waitLaunch(t, f.app, launched.ID, protocol.LaunchFailed); !strings.Contains(l.Error, why) {
		t.Errorf("launch on the hub = %+v", l)
	}

	boxed, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: box.Host.ID, ProjectID: inBox, Title: "Kirk", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatalf("captain.create on a sandbox: %v", err)
	}
	refused("moving off a sandbox to the hub", move(boxed.ID, "local"))
	if err := createThread("", inBox); err != nil {
		t.Errorf("thread.create on a sandbox: %v", err)
	}
	if err := promote(thread(box.Host.ID, inBox)); err != nil {
		t.Errorf("promoting on a sandbox: %v", err)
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

// Captains from before stay on the hub or on a connected machine, also after
// the hub restarted. Only new ones and moves there are refused.
func TestCaptainsFromBeforeGoOn(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	machine := startTestServer(t)
	host, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, HTTPURL: machine.URL(), WSURL: machine.WSURL(), Token: machine.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	project, err := f.app.ProjectCreate(ctx, protocol.ProjectCreateParams{HostID: host.ID, Name: "shed", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	there := captaintest.OnHub(t, machine.Store(), protocol.CaptainCreateParams{ProjectID: project.ID, Title: "Gemini", ProviderID: "mock", ModelID: "mock-sonnet"})

	// The hub hasn't seen this one yet, and asks its machine what it is.
	for _, id := range []string{there.ID, " " + there.ID + " "} {
		_, err = f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: id, TargetHostID: "local", WorktreeMode: "scratch"})
		wantRefusal(t, "a move from a machine to the hub", err, protocol.ErrCodeForbidden, "sandbox that Nova manages")
	}

	answers := func(id string) (n int) {
		msgs, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: id, Limit: 200})
		if err != nil {
			return 0
		}
		for _, m := range msgs.Messages {
			if m.Role == "assistant" && m.Status == "complete" {
				n++
			}
		}
		return n
	}
	goesOn := func(when string) {
		t.Helper()
		for where, id := range map[string]string{"on the hub": f.captain.ID, "on a machine": there.ID} {
			title := "Renamed " + when
			if th, err := f.app.CaptainUpdate(ctx, protocol.CaptainUpdateParams{ID: id, Title: &title}); err != nil || th.Title != title {
				t.Errorf("%s, renaming one %s: %+v, %v", when, where, th, err)
			}
			had := answers(id)
			if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: "Go on " + when}); err != nil {
				t.Errorf("%s, a message to one %s: %v", when, where, err)
			}
			eventually(t, 10*time.Second, func() bool {
				th, err := f.app.ThreadGet(ctx, id)
				return err == nil && th.Kind == protocol.ThreadKindCaptain && answers(id) > had
			}, when+", no answer from one "+where)
		}
		if _, err := newAgentClient(t, machine, there.ID).CaptainCrewStart(ctx, crewParams("Mate "+when)); err != nil {
			t.Errorf("%s, crew of one on a machine: %v", when, err)
		}
	}
	goesOn("before")
	f.spawn(t, crewParams("Painter"))

	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	if _, err := f.app.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	goesOn("after")
	if got := f.places(t, f.captain.ID); len(got) != 1 {
		t.Errorf("after a restart the crew are %v", got)
	}
	if _, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: there.ID}); err != nil {
		t.Errorf("one on a machine is promoted again: %v", err)
	}
	// Demoted behind the hub's back, it is no Captain any more.
	if _, err := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull).CaptainDemote(ctx, there.ID); err != nil {
		t.Fatal(err)
	}
	_, err = f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: there.ID})
	wantRefusal(t, "promoting one that was demoted", err, protocol.ErrCodeForbidden, "workshop", "sandbox that Nova manages")
	_, err = f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: f.project.ID, Title: "New", WorktreeMode: "checkout"})
	wantRefusal(t, "a new one", err, protocol.ErrCodeForbidden, "sandbox that Nova manages")
}
