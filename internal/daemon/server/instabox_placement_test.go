package server_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestInstaBoxDedicatedCrewPlacement(t *testing.T) {
	f := &crewFixture{launchFixture: launchFixtureFor(t, protocol.SandboxProviderInstaBox)}
	vms := []*server.Server{f.peer, startTestSandbox(t), startTestSandbox(t), startTestSandbox(t)}
	f.adapter.targetServers = append([]*server.Server(nil), vms...)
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
	case <-time.After(5 * time.Second):
		t.Fatal("second launch waited for the first")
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
	if one.HostID == "" || one.HostID == "local" || one.HostID == two.HostID || one.WorktreePath == "" || two.WorktreePath == "" || one.WorktreePath == two.WorktreePath {
		t.Fatalf("wanted separate worktrees and VMs: %s %s, %s %s", one.HostID, one.WorktreePath, two.HostID, two.WorktreePath)
	}
	hosts := map[string]bool{one.HostID: true, two.HostID: true}
	for _, host := range []string{"", "cloud:instabox"} {
		p := crewParams("Later" + host)
		p.HostID = host
		th := f.spawn(t, p)
		if hosts[th.HostID] || th.HostID == "" || th.HostID == "local" || th.WorktreePath == "" {
			t.Fatalf("later launch reused a machine or lost its worktree: %+v", th)
		}
		hosts[th.HostID] = true
	}
	f.adapter.refusal = errors.New("mock provider quota exceeded")
	p := crewParams("Quota")
	quota, err := a.CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	failed := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	if !strings.Contains(failed.Error, "quota exceeded") || failed.Thread != nil || failed.MadeHostID != "" {
		t.Fatalf("unexpected quota failure: %+v", failed)
	}
	for _, machine := range append(vms, f.hub) {
		if _, err := machine.Store().GetThread(t.Context(), quota.Thread.ID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("quota failure created a thread or store lookup failed: %v", err)
		}
	}
	share := crewParams("Share")
	share.ShareWith = one.ID
	if _, err := a.CaptainCrewStart(t.Context(), share); err == nil {
		t.Fatal("agent shared without user selection")
	}
	share.CaptainID = f.captain.ID
	if _, err := f.app.CaptainCrewStart(t.Context(), share); err != nil {
		t.Fatal(err)
	}
	shared := waitLaunch(t, f.app, share.ID, protocol.LaunchDone).Thread
	if shared.HostID != one.HostID || shared.WorktreePath == "" || shared.WorktreePath == one.WorktreePath {
		t.Fatalf("user-selected sharing: %+v", shared)
	}
	t.Setenv(sandbox.EnvCrewSandboxProvider, string(protocol.SandboxProviderInstaBox))
	peer := f.adapter.sandboxTargets[strings.TrimPrefix(one.HostID, "sbx_instabox_")]
	if peer == nil {
		t.Fatalf("missing mock VM for %s", one.HostID)
	}
	beside := crewParams("Beside")
	beside.ShareWith = one.ID
	if _, err := newAgentClient(t, peer, one.ID).CaptainCrewStart(t.Context(), beside); err == nil {
		t.Fatal("remote crew started another thread on its own VM")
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
		t.Fatal("Captain bypassed crew placement")
	}
}
