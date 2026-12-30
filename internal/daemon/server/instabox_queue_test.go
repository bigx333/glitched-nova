package server_test

import (
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

func TestInstaBoxCaptainQueuesWorktrees(t *testing.T) {
	f := &crewFixture{launchFixture: launchFixtureFor(t, protocol.SandboxProviderInstaBox)}
	f.app = f.client(t)
	f.project = f.launchFixture.project(t, f.app)
	f.captain = f.newCaptain(t, "Apollo")
	a := f.agent(t, f.captain.ID)
	first, err := a.CaptainCrewStart(t.Context(), crewParams("First"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.adapter.creating:
	case <-time.After(5 * time.Second):
		t.Fatal("no VM")
	}
	second, err := a.CaptainCrewStart(t.Context(), crewParams("Second"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-f.adapter.creating:
		t.Fatal("second task requested another VM while the first was starting")
	case <-time.After(200 * time.Millisecond):
	}
	close(f.adapter.gate)
	waitLaunch(t, f.app, "crew_First", protocol.LaunchDone)
	waitLaunch(t, f.app, "crew_Second", protocol.LaunchDone)
	one, err := f.app.ThreadGet(t.Context(), first.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	two, err := f.app.ThreadGet(t.Context(), second.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	if one.HostID == "" || one.HostID == "local" || one.HostID != two.HostID || one.WorktreePath == "" || two.WorktreePath == "" || one.WorktreePath == two.WorktreePath {
		t.Fatalf("wanted separate worktrees on one VM: %s %s, %s %s", one.HostID, one.WorktreePath, two.HostID, two.WorktreePath)
	}
	eventually(t, 10*time.Second, func() bool {
		th, err := f.peer.Store().GetThread(t.Context(), two.ID)
		return err == nil && !th.AtWork()
	}, "second crew did not finish")
	setStatus := func(status protocol.ThreadStatus) {
		if err := f.peer.Store().UpdateThreadRuntimeState(t.Context(), two.ID, status, "", false); err != nil {
			t.Fatal(err)
		}
	}
	setStatus(protocol.ThreadStatusBackground)
	third := crewParams("Third")
	res, err := a.CaptainCrewStart(t.Context(), third)
	if err != nil || !res.Starting || res.Thread.HostID != one.HostID {
		t.Fatalf("queued launch: %+v %v", res, err)
	}
	if _, err := f.peer.Store().GetThread(t.Context(), res.Thread.ID); err == nil {
		t.Fatal("started before the previous run finished")
	}
	if err := f.hub.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	a = f.agent(t, f.captain.ID)
	if l := launchByID(t, f.app, third.ID); l == nil || l.Status != protocol.LaunchRunning || l.Steps[0].Status != protocol.LaunchStepRunning {
		t.Fatalf("lost queue after restart: %+v", l)
	}
	setStatus(protocol.ThreadStatusIdle)
	if got := waitLaunch(t, f.app, third.ID, protocol.LaunchDone); got.Thread.HostID != one.HostID || got.Thread.WorktreePath == two.WorktreePath {
		t.Fatalf("wrong placement after restart: %+v", got.Thread)
	}
	local := crewParams("Local")
	local.HostID = "local"
	if _, err := a.CaptainCrewStart(t.Context(), local); err == nil {
		t.Fatal("agent silently switched to local")
	}
	local.CaptainID = f.captain.ID
	local.Prompt = ""
	explicit, err := f.app.CaptainCrewStart(t.Context(), local)
	if err != nil || explicit.Starting || explicit.Thread.HostID != "" && explicit.Thread.HostID != "local" {
		t.Fatalf("explicit user selection: %+v %v", explicit, err)
	}
	if _, err := a.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: explicit.Thread.ID, Text: "local fallback"}); err == nil {
		t.Fatal("Captain restarted a local thread")
	}
	if _, err := a.ThreadCreate(t.Context(), protocol.ThreadCreateParams{Title: "Fallback", ProjectID: f.project.ID}); err == nil {
		t.Fatal("Captain bypassed crew queue")
	}
}
