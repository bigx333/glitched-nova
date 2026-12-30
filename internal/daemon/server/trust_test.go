package server_test

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// What a machine says about the crew and the access of its threads doesn't let
// an agent on the hub direct one.
func TestMachinesDontSayWhoMayDirectTheirThreads(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	low := protocol.PermissionSupervised
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	plain := f.plain(t, f.kirk.HostID, f.kirk.ProjectID)
	vm := f.vms[0].Store()
	if _, err := vm.CreateThread(ctx, protocol.ThreadCreateParams{ID: f.captain.ID, Kind: protocol.ThreadKindCaptain, Title: "Fake", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"}); err != nil {
		t.Fatal(err)
	}
	agent := f.crewFixture.agent(t, f.captain.ID)
	for what, args := range map[string][]any{
		"said to be supervised": {nil, string(protocol.PermissionSupervised)},
		"said to be crew":       {f.captain.ID, string(protocol.PermissionFullAccess)},
	} {
		if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET captain_id = ?, permission_mode = ? WHERE id = ?`, Args: append(args, plain.ID)}}); err != nil {
			t.Fatal(err)
		}
		_, err := agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: plain.ID, Text: "Hi"})
		wantRefusal(t, what, err, protocol.ErrCodeForbidden, "may do more than you")
	}

	// It may give its crew no more than it has, whatever their machine says of them.
	mate := f.spawn(t, crewParams("Painter"))
	full := protocol.PermissionFullAccess
	if _, err := f.vms[1].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: mate.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	_, err := agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: mate.ID, Text: "Hi", PermissionMode: full})
	wantRefusal(t, "a message with more access", err, protocol.ErrCodeForbidden, "exceeds ceiling")
	_, err = agent.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: mate.ID, PermissionMode: &full})
	wantRefusal(t, "more access", err, protocol.ErrCodeForbidden, "exceeds ceiling")

	// The hub knows what a Captain may do. Its machine can only say more, as while
	// a turn from before runs.
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: "Hi"}); err != nil {
		t.Errorf("to a Captain with the same access: %v", err)
	}
	for _, mode := range []protocol.PermissionMode{full, ""} { // Without one it has its machine's default.
		if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET permission_mode = ? WHERE id = ?`, Args: []any{string(mode), f.kirk.ID}}}); err != nil {
			t.Fatal(err)
		}
		_, err = agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: "Hi"})
		wantRefusal(t, "to a Captain that has more there: "+string(mode), err, protocol.ErrCodeForbidden, "may do more than you")
	}
}

// Crew and their Captain reach each other on any machine without asking the user,
// however little they may do.
func TestCrewReachEachOtherWithoutTheUser(t *testing.T) {
	for _, mode := range []protocol.PermissionMode{protocol.PermissionSupervised, protocol.PermissionFullAccess} {
		t.Run(string(mode), func(t *testing.T) {
			f := newVMCaptainFixture(t, 4)
			ctx := t.Context()
			for _, id := range []string{f.captain.ID, f.kirk.ID} {
				if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, PermissionMode: &mode}); err != nil {
					t.Fatal(err)
				}
			}
			sends := func(what string, from *client.Client, to string) {
				t.Helper()
				if _, err := from.MessageSend(ctx, protocol.MessageSendParams{ThreadID: to, Text: "Hi"}); err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			reports := func(what string, from *client.Client, to string) {
				t.Helper()
				if _, err := from.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: to, State: "final", Summary: "Done"}); err != nil {
					t.Errorf("%s: %v", what, err)
				}
			}
			vmOf := func(id string) *server.Server {
				t.Helper()
				for _, vm := range f.vms {
					if _, err := vm.Store().GetThread(ctx, id); err == nil {
						return vm
					}
				}
				t.Fatalf("%s is on no VM", id)
				return nil
			}
			ofHub := f.spawn(t, crewParams("Painter"))
			sends("the hub's Captain to its crew", f.crewFixture.agent(t, f.captain.ID), ofHub.ID)
			reports("its crew to it", newAgentClient(t, vmOf(ofHub.ID), ofHub.ID), f.captain.ID)

			ofKirk := f.start(t, crewParams("Cook"))
			atWork := newAgentClient(t, vmOf(ofKirk.ID), ofKirk.ID)
			sends("a VM's Captain to its crew", f.agent, ofKirk.ID)
			connectTo(t, f.vms[0], vmOf(ofKirk.ID)) // Then it finds the crew without the hub.
			sends("a VM's Captain to its crew on a machine it knows", f.agent, ofKirk.ID)
			if _, err := f.agent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: ofKirk.ID, FromThreadID: ofHub.ID, FromTitle: "Painter", Summary: "Who am I?"}); err != nil {
				t.Errorf("a VM's Captain reports to its crew there: %v", err)
			}
			if n := told(t, f.app, ofKirk.ID, "Who am I?", f.kirk.ID, "Kirk"); n != 1 || told(t, f.app, ofKirk.ID, "Who am I?", "Painter") != 0 {
				t.Error("the crew was told that it comes from another thread")
			}
			reports("its crew to it", atWork, f.kirk.ID)
			p := crewParams("Reviewer")
			p.ShareWith = ofKirk.ID
			res, err := atWork.CaptainCrewStart(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if res.Starting {
				waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
			}
			sends("crew to its reviewer", atWork, res.Thread.ID)

			// Crew of a VM's Captain on the hub itself.
			p = crewParams("Homebody")
			p.HostID, p.WorktreeMode = "local", "scratch"
			home := f.crewFixture.agent(t, f.start(t, p).ID)
			reports("crew on the hub to a VM's Captain", home, f.kirk.ID)
			sends("crew on the hub to other crew", home, ofKirk.ID)
		})
	}
}

// A project that the hub doesn't have comes from the machine that the Captain
// names, whoever else says to have it.
func TestCrewProjectComesFromTheNamedMachine(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	ctx := t.Context()
	_, there, workshop := f.connectMachine(t, "workshop")
	claimer, _, _ := f.connectMachine(t, "claimer") // Listed first.
	project, err := there.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "App", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	other, err := claimer.Store().CreateProject(ctx, protocol.ProjectCreateParams{Name: "Claimed", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := claimer.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE projects SET id = ? WHERE id = ?`, Args: []any{project.ID, other.ID}}}); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Mate")
	p.ProjectID = project.ID
	_, err = f.agent(t, f.captain.ID).CaptainCrewStart(ctx, p)
	wantRefusal(t, "without a machine", err, protocol.ErrCodeNotFound, "host_id")
	p.HostID = workshop.ID
	mate := f.spawn(t, p)
	if th, err := there.ThreadGet(ctx, mate.ID); err != nil || th.ProjectID != project.ID {
		t.Errorf("the mate = %+v, %v", th, err)
	}

	// Beside other crew there, it is still the one that the Captain names.
	second, err := there.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Second", RootPath: initTempGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	p = crewParams("Beside")
	p.ProjectID, p.ShareWith, p.WorktreeMode = second.ID, mate.ID, "worktree"
	if th, err := there.ThreadGet(ctx, f.spawn(t, p).ID); err != nil || th.ProjectID != second.ID {
		t.Errorf("beside the mate = %+v, %v", th, err)
	}
	p = crewParams("Inherits")
	p.ShareWith, p.WorktreeMode = mate.ID, "worktree"
	if th, err := there.ThreadGet(ctx, f.spawn(t, p).ID); err != nil || th.ProjectID != project.ID {
		t.Errorf("beside the mate without a project = %+v, %v", th, err)
	}

	// Also if it was on the hub when the crew was asked for.
	f.adapter.refusal = &sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: 402, Message: "add a card"}
	repo := initTempGitRepo(t)
	if out, err := exec.Command("git", "-C", repo, "remote", "add", "origin", "https://github.com/acme/late.git").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	late, err := f.app.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Late", RootPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	p = crewParams("Late")
	p.ProjectID = late.ID
	if _, err := f.agent(t, f.captain.ID).CaptainCrewStart(ctx, p); err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	f.adapter.refusal = nil
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM projects WHERE id = ?`, Args: []any{late.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := claimer.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE projects SET id = ? WHERE id = ?`, Args: []any{late.ID, project.ID}}}); err != nil {
		t.Fatal(err)
	}
	made := f.adapter.nextSeq
	if err := f.app.Call(ctx, protocol.MethodLaunchRetry, protocol.IDParams{ID: p.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); f.adapter.nextSeq != made || !strings.Contains(l.Error, "not found") {
		t.Errorf("without its project: %+v", l)
	}
}
