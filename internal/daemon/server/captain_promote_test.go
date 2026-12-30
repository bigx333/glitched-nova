package server_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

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

// promotion is a thread that is made a Captain, or not, on a hub with two
// machines: that of Kirk, and other.
type promotion struct {
	*vmCaptainFixture
	th    protocol.Thread
	other string
}

// box adds a sandbox. No crew runs there, so nothing wakes it once it is stopped.
func (f *vmCaptainFixture) box(t *testing.T, name string) string {
	t.Helper()
	res, err := f.app.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: name})
	if err != nil || res.Host == nil {
		t.Fatalf("SandboxCreate: %+v, %v", res, err)
	}
	return res.Host.ID
}

func (f *promotion) name(t *testing.T, hostID string) string {
	t.Helper()
	h, err := f.hub.Store().GetHost(t.Context(), hostID)
	if err != nil {
		t.Fatal(err)
	}
	return h.Name
}

func (f *promotion) refused(t *testing.T, what, hostID string, code protocol.ErrorCode, says ...string) {
	t.Helper()
	ctx := t.Context()
	_, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.th.ID, HostID: hostID})
	wantRefusal(t, what, err, code, says...)
	if _, err := f.hub.Store().RemoteCaptain(ctx, f.th.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("%s: on record: %v", what, err)
	}
	if th, err := f.vms[0].Store().GetThread(ctx, f.th.ID); err != nil || th.Kind == protocol.ThreadKindCaptain || th.PermissionMode != protocol.PermissionSupervised {
		t.Errorf("%s: its machine has %+v, %v", what, th, err)
	}
}

// The hub's record says whose a thread is. Another machine that says it has it too
// doesn't keep the user from making it a Captain, and never gets it (CAP-201).
func TestMakeCaptainGoesByTheRecord(t *testing.T) {
	f := newVMCaptainFixture(t, 3)
	ctx := t.Context()
	p := &promotion{f, *f.plain(t, f.kirk.HostID, f.kirk.ProjectID), f.box(t, "claimer")}
	own := p.th.HostID

	_, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.captain.ID, HostID: own})
	wantRefusal(t, "one that the hub has too", err, protocol.ErrCodeConflict, "also on "+hostname(t))

	f.claimOnOther(t, p.th, "mine")
	p.refused(t, "seen on the machine that claims it", p.other, protocol.ErrCodeConflict, "is on "+p.name(t, own)+" now")
	f.stopVM(t, own)
	p.refused(t, "on a sleeping machine", own, protocol.ErrCodeUnavailable, "can't reach "+p.name(t, own), "try again")
	p.refused(t, "on a sleeping machine, for an older app", "", protocol.ErrCodeUnavailable, "can't reach "+p.name(t, own))
	if _, err := f.app.SandboxStart(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(own, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}

	eventually(t, 15*time.Second, func() bool {
		th, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: p.th.ID, HostID: own})
		return err == nil && th.HostID == own && th.Kind == protocol.ThreadKindCaptain
	}, "the claim blocks it")
	if c, err := f.hub.Store().RemoteCaptain(ctx, p.th.ID); err != nil || c.HostID != own {
		t.Errorf("on record = %+v, %v", c, err)
	}
	if th, err := f.vms[1].Store().GetThread(ctx, p.th.ID); err != nil || th.Kind == protocol.ThreadKindCaptain {
		t.Errorf("the one that claims it has %+v, %v", th, err)
	}

	painter := f.start(t, crewParams("Painter"))
	_, err = f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: painter.ID, HostID: own})
	wantRefusal(t, "crew seen on another machine", err, protocol.ErrCodeConflict, "is on "+p.name(t, painter.HostID)+" now")
}

// Without a record, a thread becomes a Captain only if the hub finds it on one
// machine, and that is the one that the user saw.
func TestMakeCaptainWithoutARecord(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	other := f.box(t, "claimer")
	unknown := func() *promotion {
		t.Helper()
		th, err := f.vms[0].Store().CreateThread(ctx, protocol.ThreadCreateParams{ProjectID: f.kirk.ProjectID, Title: "Plain", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
		if err != nil {
			t.Fatal(err)
		}
		return &promotion{f, th, other}
	}
	own := f.kirk.HostID

	one := unknown()
	one.refused(t, "seen on another machine", other, protocol.ErrCodeNotFound, "claimer doesn't have this thread")

	two, three := unknown(), unknown()
	f.claimOnOther(t, two.th, "mine")
	f.claimOnOther(t, three.th, "mine")
	two.refused(t, "on two machines", own, protocol.ErrCodeConflict, "but also on")
	two.refused(t, "on two machines, for an older app", "", protocol.ErrCodeConflict, "but also on")
	if _, err := f.app.ThreadList(ctx, protocol.ThreadListParams{}); err != nil {
		t.Fatal(err)
	}
	if host, err := f.hub.Store().RecordedThreadHost(ctx, two.th.ID); err != nil || host != "" {
		t.Fatalf("on record: %q, %v", host, err)
	}
	f.stopVM(t, two.other)
	if h, err := f.hub.Store().GetHost(ctx, two.other); err != nil || h.Sandbox == nil || !slices.ContainsFunc(h.Sandbox.CachedThreads, func(th protocol.Thread) bool { return th.ID == two.th.ID }) {
		t.Fatalf("the hub forgot what the sleeping machine has: %+v, %v", h.Sandbox, err)
	}
	two.refused(t, "also on a sleeping machine", own, protocol.ErrCodeConflict, "also on "+two.name(t, two.other))
	if _, err := f.app.ThreadGet(ctx, two.th.ID); err == nil {
		t.Error("the one that is awake got the thread")
	}
	two.refused(t, "also on a sleeping machine, opened before", own, protocol.ErrCodeConflict, "also on "+two.name(t, two.other))

	if _, err := f.app.SandboxStart(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(two.other, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	if err := f.vms[1].Store().DeleteThread(ctx, two.th.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, func() bool {
		th, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: two.th.ID, HostID: own})
		return err == nil && th.HostID == own
	}, "it stays blocked after the other machine gave the thread up")

	// Nobody answers: both claims stand, whoever is back first.
	four := unknown()
	f.claimOnOther(t, four.th, "mine")
	four.refused(t, "before both sleep", own, protocol.ErrCodeConflict, "but also on")
	f.stopVM(t, own)
	f.stopVM(t, other)
	if _, err := f.app.ThreadGet(ctx, four.th.ID); err == nil {
		t.Error("one that sleeps got the thread")
	}
	start := func(hostID string) {
		t.Helper()
		if _, err := f.app.SandboxStart(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(hostID, "sbx_boat_")}); err != nil {
			t.Fatal(err)
		}
	}
	start(own)
	four.refused(t, "the first one that is back", own, protocol.ErrCodeConflict, "also on "+four.name(t, other))
	if host, err := f.hub.Store().RecordedThreadHost(ctx, four.th.ID); err != nil || host != "" {
		t.Errorf("the first one that is back is on record: %q, %v", host, err)
	}
	start(other)

	f.stopVM(t, three.other)
	three.refused(t, "before the other machine is deleted", own, protocol.ErrCodeConflict, "also on "+three.name(t, three.other))
	if _, err := f.app.SandboxDelete(ctx, protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(three.other, "sbx_boat_"), Confirm: true, AllowHistoryLoss: true}); err != nil {
		t.Fatal(err)
	}
	if th, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: three.th.ID, HostID: own}); err != nil || th.HostID != own {
		t.Errorf("with the other machine deleted: %+v, %v", th, err)
	}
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
	answered := false
	listed := func() bool {
		t.Helper()
		res, err := f.app.ProjectList(ctx, protocol.ProjectListParams{})
		if err != nil {
			t.Fatal(err)
		}
		if answered = slices.Contains(res.Answered, box.Host.ID); res.Answered == nil {
			t.Fatal("the hub doesn't say who answered")
		}
		return slices.ContainsFunc(res.Projects, func(p protocol.Project) bool { return p.ID == project.ID })
	}
	if !listed() || !answered {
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
	if listed() || answered {
		t.Fatal("the hub asked a sleeping sandbox, or says that it answered")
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
