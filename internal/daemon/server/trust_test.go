package server_test

import (
	"testing"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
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
		"full access":           {nil, "full-access"},
		"said to be supervised": {nil, "supervised"},
		"said to be crew":       {f.captain.ID, "full-access"},
	} {
		if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET captain_id = ?, permission_mode = ? WHERE id = ?`, Args: append(args, plain.ID)}}); err != nil {
			t.Fatal(err)
		}
		_, err := agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: plain.ID, Text: "Hi"})
		wantRefusal(t, what, err, protocol.ErrCodeForbidden, "may do more than you")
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
}
