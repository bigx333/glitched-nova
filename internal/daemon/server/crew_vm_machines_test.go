package server_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// connectMachine pairs another computer with the hub.
func (f *crewFixture) connectMachine(t *testing.T, name string) (*server.Server, *client.Client, *protocol.Host) {
	t.Helper()
	machine := startTestServer(t)
	there := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	pair, err := there.HostPairCreate(t.Context(), protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.app.HostAdd(t.Context(), protocol.HostAddParams{Name: name, Transport: protocol.HostTransportDirect, Address: machine.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	return machine, there, host
}

// A Captain on a VM can use every machine connected to the hub, and the hub's.
func TestCaptainOnAVMUsesConnectedMachines(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	machine, there, workshop := f.connectMachine(t, "workshop")
	made := f.adapter.nextSeq

	listed, failed := f.tool(t, "host_list", map[string]any{})
	if failed {
		t.Fatal(listed)
	}
	for _, secret := range []string{machine.URL(), machine.Tokens().Full, f.hub.URL()} {
		if strings.Contains(listed, secret) {
			t.Errorf("the VM learns %q", secret)
		}
	}
	res, err := f.agent.HostList(ctx, protocol.HostListParams{ForCrew: true})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range res.Hosts {
		names = append(names, h.ID)
		if h.Address != "" || h.HTTPURL != "" || h.WSURL != "" || h.HasToken || h.SSH != nil || h.ExtraHeaders != nil {
			t.Errorf("the VM is told how to reach %+v", h)
		}
	}
	slices.Sort(names)
	want := []string{"local", workshop.ID}
	slices.Sort(want)
	if !slices.Equal(names, want) || !strings.Contains(listed, "crewMachines") || !strings.Contains(listed, "workshop") {
		t.Errorf("the machines are %q, want %q; the tool says %s", names, want, listed)
	}

	// Without the project it fails, and nothing starts elsewhere.
	p := crewParams("Early")
	p.HostID = "Workshop"
	if _, err := f.agent.CaptainCrewStart(ctx, p); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); !strings.Contains(l.Error, "isn't on workshop") {
		t.Fatalf("without the project there: %+v", l)
	}
	repo := t.TempDir()
	vmGit(t, repo, "clone", "-q", "https://example.com/acme/app.git", ".")
	project, err := there.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "app there", RootPath: repo})
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		title, machine, hostID, projectID string
		srv                               *server.Server
	}{
		{"Builder", "workshop", workshop.ID, project.ID, machine},
		{"Homebody", "local", "local", f.project.ID, f.hub},
	} {
		t.Run(c.title, func(t *testing.T) {
			p := crewParams(c.title)
			p.HostID = c.machine
			crew := f.start(t, p)
			row, err := c.srv.Store().GetThread(ctx, crew.ID)
			if err != nil {
				t.Fatalf("the crew thread isn't on %s: %v", c.machine, err)
			}
			if row.ProjectID != c.projectID || row.WorktreeMode != "worktree" || row.PermissionMode != protocol.PermissionAutoEdit {
				t.Errorf("the crew thread there is %+v", row)
			}
			link, err := f.hub.Store().CrewLink(ctx, crew.ID)
			if err != nil || !link.ByHub || link.HostID != c.hostID || link.CaptainID != f.kirk.ID {
				t.Errorf("the hub's record is %+v, %v", link, err)
			}
			f.waitKirkTold(t, c.title)
			for who, cli := range map[string]*client.Client{"the Captain": f.agent, "the app": f.app} {
				list, err := cli.CaptainCrewList(ctx, f.kirk.ID)
				if err != nil || !slices.ContainsFunc(list.Threads, func(th protocol.Thread) bool {
					return th.ID == crew.ID && th.Title == c.title && th.CrewPlace != nil && !th.CrewPlace.VM
				}) {
					t.Errorf("%s sees the crew %+v, %v", who, list, err)
				}
			}

			if _, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: crew.ID, Text: "Use more red"}); err != nil {
				t.Fatal(err)
			}
			eventually(t, 10*time.Second, func() bool {
				msgs, err := f.agent.MessageList(ctx, protocol.MessageListParams{ThreadID: crew.ID})
				return err == nil && slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return m.Text == "Use more red" })
			}, "the crew never got the message")
			crewAgent := newAgentClient(t, c.srv, crew.ID)
			if res, err := crewAgent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.kirk.ID, Summary: c.title + " needs paint", State: "needs_you"}); err != nil {
				t.Fatal(err)
			} else if !strings.HasPrefix(res.Item.Title, "On its way") {
				t.Errorf("the report doesn't wait for the Captain's VM: %+v", res.Item)
			}
			f.waitKirkTold(t, c.title+" needs paint")

			// Another thread of the same machine stays out of reach.
			other, err := c.srv.Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Private"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.agent.ThreadGet(ctx, other.ID)
			wantRefusal(t, "read a thread that isn't crew", err, protocol.ErrCodeNotFound)
			_, err = f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: other.ID, Text: "hi"})
			wantRefusal(t, "write to a thread that isn't crew", err, protocol.ErrCodeNotFound)

			p = crewParams("Reviewer of " + c.title)
			p.ShareWith, p.WorktreeMode = crew.ID, "checkout"
			beside := f.start(t, p)
			if th, err := c.srv.Store().GetThread(ctx, beside.ID); err != nil || th.WorktreePath != row.WorktreePath {
				t.Errorf("the thread that shares the folder is %+v, %v", th, err)
			}
			if _, err := f.app.CaptainCrewMove(ctx, protocol.CaptainCrewMoveParams{ThreadID: beside.ID, FromCaptainID: f.kirk.ID, ToCaptainID: f.captain.ID}); err != nil {
				t.Errorf("move to a Captain on the hub: %v", err)
			}
			if list, err := f.app.CaptainCrewList(ctx, f.captain.ID); err != nil || len(list.Threads) != 1 || list.Threads[0].ID != beside.ID {
				t.Errorf("the crew of the Captain on the hub are %+v, %v", list, err)
			}
			if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{ThreadID: beside.ID, CaptainID: f.captain.ID}); err != nil {
				t.Errorf("take it out of the crew: %v", err)
			}
			p = crewParams("Careless " + c.title)
			p.HostID, p.WorktreeMode = c.machine, "checkout"
			_, err = f.agent.CaptainCrewStart(ctx, p)
			wantRefusal(t, "the project's own folder", err, protocol.ErrCodeInvalidRequest, "worktree of their own")

			if _, err := f.agent.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: crew.ID}); err != nil {
				t.Errorf("stop: %v", err)
			}
			if _, err := f.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: crew.ID, Value: true}); err != nil {
				t.Errorf("archive: %v", err)
			}
			if th, err := c.srv.Store().GetThread(ctx, crew.ID); err != nil || !th.Archived {
				t.Errorf("after archiving it is %+v, %v", th, err)
			}
		})
	}
	if f.adapter.nextSeq != made {
		t.Errorf("%d VMs were made", f.adapter.nextSeq-made)
	}

	p = crewParams("Nowhere")
	p.HostID = "attic"
	_, err = f.agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "an unknown machine", err, protocol.ErrCodeNotFound, `"attic"`)
	p.HostID = f.kirk.HostID
	_, err = f.agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "the Captain's own VM", err, protocol.ErrCodeForbidden, "own VM")
	p = crewParams("Left behind")
	p.HostID = workshop.ID
	left := f.start(t, p)
	if err := machine.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: left.ID, Text: "Still there?"})
	wantRefusal(t, "a message to a machine that is away", err, protocol.ErrCodeUnavailable, "workshop can't be reached")
	if err != nil && strings.Contains(err.Error(), strings.TrimPrefix(machine.URL(), "http://")) {
		t.Errorf("the VM learns the address: %v", err)
	}
	eventually(t, 20*time.Second, func() bool {
		h, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: workshop.ID})
		return err == nil && h.Status != protocol.HostStatusOnline
	}, "the hub never noticed that the machine went away")
	p.HostID = "workshop"
	_, err = f.agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "a machine that is away", err, protocol.ErrCodeUnavailable, "workshop isn't connected to the hub")
	if text, failed := f.tool(t, "crew_spawn", map[string]any{"title": "Late", "host_id": "workshop"}); !failed || !strings.Contains(text, "workshop isn't connected to the hub") {
		t.Errorf("crew_spawn on a machine that is away says %s", text)
	}
	if f.adapter.nextSeq != made {
		t.Error("a VM was made instead")
	}

	// By default it is a new VM.
	if th := f.start(t, crewParams("Painter")); f.adapter.nextSeq != made+1 || th.HostID == workshop.ID {
		t.Errorf("without a machine it runs on %s", th.HostID)
	}
}

// A VM that the user made is theirs: crew run there only when it is named, and
// it outlasts them.
func TestCrewOnAVMOfTheUser(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	made, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "notes"})
	if err != nil {
		t.Fatal(err)
	}
	notes := made.Host.ID
	onHub := f.crewFixture.agent(t, f.captain.ID)
	listed := func(cli *client.Client) (h protocol.Host, ok bool) {
		t.Helper()
		res, err := cli.HostList(ctx, protocol.HostListParams{ForCrew: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range res.Hosts {
			if h.ID == f.kirk.HostID {
				t.Error("the VM of a Captain is offered for crew")
			}
			if h.ID == notes {
				return h, true
			}
		}
		return h, false
	}
	for who, cli := range map[string]*client.Client{"on the hub": onHub, "on a VM": f.agent} {
		if h, ok := listed(cli); !ok || !h.NotMadeForCrew {
			t.Errorf("to the Captain %s the VM is %+v, %v", who, h, ok)
		}
	}
	if text, failed := f.tool(t, "host_list", map[string]any{}); failed || !strings.Contains(text, "notMadeForCrew") {
		t.Errorf("host_list doesn't mark it: %s", text)
	}

	p := crewParams("Librarian")
	p.HostID, p.WorktreeMode = "notes", "scratch"
	crew := f.start(t, p)
	if crew.HostID != notes {
		t.Fatalf("it runs on %s, want %s", crew.HostID, notes)
	}
	f.waitKirkTold(t, "Librarian")
	if h, ok := listed(f.agent); !ok || !h.NotMadeForCrew {
		t.Errorf("with crew there it is %+v, %v", h, ok)
	}
	if h, ok := listed(onHub); ok {
		t.Errorf("another Captain sees %+v", h)
	}
	p = crewParams("Intruder")
	p.HostID, p.WorktreeMode = notes, "scratch"
	_, err = onHub.CaptainCrewStart(ctx, p)
	wantRefusal(t, "a VM with crew of another Captain", err, protocol.ErrCodeForbidden, "another Captain")

	if _, err := f.agent.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: crew.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ThreadDelete(ctx, crew.ID); err != nil {
		t.Errorf("delete the last crew thread: %v", err)
	}
	time.Sleep(time.Second) // for a clean-up that shouldn't come
	if h, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: notes}); err != nil || h.Status != protocol.HostStatusOnline || f.adapter.stopCalls.Load()+f.adapter.deleteCalls.Load() != 0 {
		t.Errorf("after its last crew the VM is %+v, %v", h, err)
	}
	if _, ok := listed(onHub); !ok {
		t.Error("the VM stays hidden after its crew left")
	}

	// An archived Captain can come back, so its VM isn't for crew either.
	if _, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: f.kirk.ID, Value: true}); err != nil {
		t.Fatal(err)
	}
	p = crewParams("Squatter")
	p.HostID, p.WorktreeMode = f.kirk.HostID, "scratch"
	_, err = onHub.CaptainCrewStart(ctx, p)
	wantRefusal(t, "the VM of an archived Captain", err, protocol.ErrCodeForbidden, "Kirk")
}
