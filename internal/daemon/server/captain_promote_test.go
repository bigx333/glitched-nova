package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func (f *crewFixture) plain(t *testing.T, hostID, projectID string) *protocol.Thread {
	t.Helper()
	th, err := f.app.ThreadCreate(t.Context(), protocol.ThreadCreateParams{HostID: hostID, ProjectID: projectID, Title: "Plain", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	return th
}

func (f *crewFixture) stopVM(t *testing.T, hostID string) {
	t.Helper()
	if _, err := f.app.SandboxStop(t.Context(), protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(hostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
}

// The user can make a thread in a sandbox a Captain that has crew elsewhere, and
// one that the hub has no record of.
func TestMakeCaptain(t *testing.T) {
	f := newVMCaptainFixture(t, 3)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	unrecorded := func() []string {
		t.Helper()
		var res protocol.CaptainListResult
		if err := f.app.Call(ctx, protocol.MethodCaptainList, nil, &res); err != nil {
			t.Fatal(err)
		}
		return res.Unrecorded
	}
	promote := func(threadID, hostID string) {
		t.Helper()
		th, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: threadID, HostID: hostID})
		if err != nil {
			t.Fatal(err)
		}
		c, err := f.hub.Store().RemoteCaptain(ctx, threadID)
		if err != nil || c.HostID != hostID || c.PermissionMode != protocol.PermissionFullAccess {
			t.Fatalf("on record = %+v, %v", c, err)
		}
		there, err := f.app.ThreadGet(ctx, threadID)
		if err != nil || there.Kind != protocol.ThreadKindCaptain || there.PermissionMode != protocol.PermissionFullAccess || th.Kind != there.Kind || th.PermissionMode != there.PermissionMode || th.HostID != hostID {
			t.Fatalf("answer = %+v, its machine has %+v, %v", th, there, err)
		}
	}

	plain := f.plain(t, f.kirk.HostID, f.kirk.ProjectID)
	promote(plain.ID, plain.HostID)
	res, err := newAgentClient(t, f.vms[0], plain.ID).CaptainCrewStart(ctx, crewParams("Mate"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Starting {
		waitLaunch(t, f.app, "crew_Mate", protocol.LaunchDone)
	}
	if mate, err := f.app.ThreadGet(ctx, res.Thread.ID); err != nil || mate.HostID == plain.HostID || mate.PermissionMode != protocol.PermissionFullAccess {
		t.Errorf("its crew = %+v, %v", mate, err)
	}

	if got := unrecorded(); len(got) != 0 {
		t.Errorf("not on record: %q", got)
	}
	if err := f.hub.Store().DeleteRemoteCaptain(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	if got := unrecorded(); !slices.Equal(got, []string{f.kirk.ID}) {
		t.Errorf("not on record: %q, want Kirk", got)
	}
	_, err = f.agent.CaptainCrewStart(ctx, crewParams("Second"))
	wantRefusal(t, "crew of one that isn't on record", err, protocol.ErrCodeForbidden, "Make Captain", "sidebar")
	alias := protocol.CaptainMeta{Alias: "Jim"}
	if _, err := f.app.CaptainUpdate(ctx, protocol.CaptainUpdateParams{ID: f.kirk.ID, Meta: alias}); err != nil {
		t.Fatal(err)
	}
	promote(f.kirk.ID, f.kirk.HostID)
	if th, err := f.app.ThreadGet(ctx, f.kirk.ID); err != nil || th.CaptainMeta == nil || th.CaptainMeta.Alias != "Jim" {
		t.Errorf("on record it lost its alias: %+v, %v", th, err)
	}
	f.start(t, crewParams("Second"))

	// Doing it again leaves the access that the user chose since.
	low := protocol.PermissionSupervised
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	if th, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.kirk.ID, HostID: f.kirk.HostID}); err != nil || th.PermissionMode != low {
		t.Errorf("made a Captain again: %+v, %v", th, err)
	}

	promote(painter.ID, painter.HostID)
	if crew, err := f.app.CaptainCrewList(ctx, f.kirk.ID); err != nil || slices.ContainsFunc(crew.Threads, func(th protocol.Thread) bool { return th.ID == painter.ID }) {
		t.Errorf("Kirk's crew = %+v, %v", crew, err)
	}
}

// A thread becomes a Captain only if the hub finds it on one machine, and that is
// the one that the user saw.
func TestMakeCaptainChecksWhoHasTheThread(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	plain := f.plain(t, f.kirk.HostID, f.kirk.ProjectID)
	bridge, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "bridge"})
	if err != nil || bridge.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", bridge, err)
	}
	refused := func(what, hostID string, code protocol.ErrorCode, says ...string) {
		t.Helper()
		_, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: plain.ID, HostID: hostID})
		wantRefusal(t, what, err, code, says...)
		if _, err := f.hub.Store().RemoteCaptain(ctx, plain.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s: on record: %v", what, err)
		}
		if th, err := f.vms[0].Store().GetThread(ctx, plain.ID); err != nil || th.Kind == protocol.ThreadKindCaptain || th.PermissionMode != protocol.PermissionSupervised {
			t.Errorf("%s: its machine has %+v, %v", what, th, err)
		}
	}
	name := func(hostID string) string {
		h, err := f.hub.Store().GetHost(ctx, hostID)
		if err != nil {
			t.Fatal(err)
		}
		return h.Name
	}
	refused("seen on another machine", bridge.Host.ID, protocol.ErrCodeNotFound, "bridge doesn't have this thread")
	_, err = f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: painter.ID, HostID: plain.HostID})
	wantRefusal(t, "crew seen on another machine", err, protocol.ErrCodeConflict, "is on "+name(painter.HostID)+" now")

	f.claimOnOther(t, *plain, "mine")
	refused("on two machines", plain.HostID, protocol.ErrCodeConflict, "is on "+name(plain.HostID), "also on "+name(painter.HostID))
	refused("on two machines, for an older app", "", protocol.ErrCodeConflict, name(painter.HostID))
	if _, err := f.app.ThreadList(ctx, protocol.ThreadListParams{}); err != nil {
		t.Fatal(err)
	}
	f.stopVM(t, painter.HostID)
	if h, err := f.hub.Store().GetHost(ctx, painter.HostID); err != nil || h.Sandbox == nil || !slices.ContainsFunc(h.Sandbox.CachedThreads, func(th protocol.Thread) bool { return th.ID == plain.ID }) {
		t.Fatalf("the hub forgot what the sleeping machine has: %+v, %v", h.Sandbox, err)
	}
	refused("also on a sleeping machine", plain.HostID, protocol.ErrCodeConflict, "also on "+name(painter.HostID))

	_, err = f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.captain.ID, HostID: plain.HostID})
	wantRefusal(t, "one that the hub has too", err, protocol.ErrCodeConflict, "also on "+hostname(t))

	f.stopVM(t, plain.HostID)
	refused("on a sleeping machine", plain.HostID, protocol.ErrCodeUnavailable, "can't reach "+name(plain.HostID), "try again")
}

// The projects of a sleeping sandbox are known, also after the hub restarts, and
// a Captain can start there.
func TestProjectsOfASleepingSandbox(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	box, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "bridge"})
	if err != nil || box.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", box, err)
	}
	project, err := f.app.ProjectCreate(ctx, protocol.ProjectCreateParams{HostID: box.Host.ID, Name: "app", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	silent := 0 // machines that didn't answer
	listed := func() bool {
		t.Helper()
		res, err := f.app.ProjectList(ctx, protocol.ProjectListParams{})
		if err != nil {
			t.Fatal(err)
		}
		if silent = len(res.Unanswered); silent == 1 && res.Unanswered[0] != box.Host.ID || res.Unanswered == nil {
			t.Fatalf("no answer of %#v", res.Unanswered)
		}
		return slices.ContainsFunc(res.Projects, func(p protocol.Project) bool { return p.ID == project.ID })
	}
	if !listed() || silent != 0 {
		t.Fatal("the project isn't listed while its sandbox runs")
	}
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: box.Sandbox.ID}); err != nil {
		t.Fatal(err)
	}
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	f.app = f.client(t)
	if listed() || silent != 1 {
		t.Fatal("the hub asked a sleeping sandbox, or doesn't say that it had no answer")
	}
	hosts, err := f.app.HostList(ctx, protocol.HostListParams{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(hosts.Hosts, func(h protocol.Host) bool { return h.ID == box.Host.ID })
	if i < 0 || hosts.Hosts[i].Sandbox == nil || len(hosts.Hosts[i].Sandbox.CachedProjects) != 1 {
		t.Fatalf("hosts = %+v", hosts.Hosts)
	}
	kept := hosts.Hosts[i].Sandbox.CachedProjects[0]
	if kept.ID != project.ID || kept.Name != "app" || kept.HostID != box.Host.ID || kept.RootPath != project.RootPath {
		t.Errorf("project = %+v", kept)
	}
	c, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: box.Host.ID, ProjectID: kept.ID, Title: "Kirk", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil || c.HostID != box.Host.ID {
		t.Errorf("a Captain there = %+v, %v", c, err)
	}
}
