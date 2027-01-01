package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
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
	return putCaptainOnVM(t, newCrewFixture(t, crewVMs+1))
}

func putCaptainOnVM(t *testing.T, crew *crewFixture) *vmCaptainFixture {
	t.Helper()
	f := &vmCaptainFixture{crewFixture: crew}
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

// giveKirkFullAccess is the user's raise, once the Captain can use it.
func (f *vmCaptainFixture) giveKirkFullAccess(t *testing.T) {
	t.Helper()
	full := protocol.PermissionFullAccess
	if _, err := f.app.ThreadUpdate(t.Context(), protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	f.waitNoLowerTurn(t)
}

// waitNoLowerTurn is for after the Captain's machine has it with full access. News
// of its crew can start a turn by itself, and a turn keeps the access it began
// with. A message that the user queued with less can still start such a turn.
func (f *vmCaptainFixture) waitNoLowerTurn(t *testing.T) {
	t.Helper()
	full := protocol.PermissionFullAccess
	eventually(t, 20*time.Second, func() bool {
		own, err := f.vms[0].Store().GetThread(t.Context(), f.kirk.ID)
		if err != nil {
			return false
		}
		begun, running := f.vms[0].Engine().LivePermissionModes(own)
		return (begun == "" || begun == full) && (running == "" || running == full)
	}, "a turn from before the raise doesn't end")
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
	eventually(t, 20*time.Second, func() bool { return told(t, f.app, painter.ID, "Crew completed: Mate") == 1 }, "the painter wasn't told of the crew it started on another VM")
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
	// The painter isn't there for its crew any more.
	if _, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: mate.Thread.ID, Text: "Finish it"}); err != nil {
		t.Fatal(err)
	}
	f.waitKirkTold(t, "Crew completed: Mate")
}

// Crew without a base branch start like chats: from the project's default.
func TestCrewStartFromTheProjectsDefaultBranch(t *testing.T) {
	crew := newCrewFixture(t, 5)
	crew.onRemote(t, "branch", "develop")
	vmGit(t, crew.repo, "branch", "develop")
	develop := "develop"
	if _, err := crew.app.ProjectUpdate(t.Context(), protocol.ProjectUpdateParams{ID: crew.project.ID, DefaultBranch: &develop}); err != nil {
		t.Fatal(err)
	}
	f := putCaptainOnVM(t, crew)
	home := crewParams("Homebody")
	home.HostID = "local"
	mate := crewParams("Mate") // of crew on the hub, whose Captain is on a VM
	if _, err := crew.agent(t, f.start(t, home).ID).CaptainCrewStart(t.Context(), mate); err != nil {
		t.Fatal(err)
	}
	for where, th := range map[string]protocol.Thread{
		"the hub": crew.spawn(t, crewParams("Painter")), "a VM": f.start(t, crewParams("Builder")),
		"a VM, started by crew on the hub,": *waitLaunch(t, f.app, mate.ID, protocol.LaunchDone).Thread,
	} {
		if th.Branch != develop {
			t.Errorf("crew of a Captain on %s started on %q", where, th.Branch)
		}
	}
	// Without a repository, a base branch means nothing.
	p := crewParams("Thinker")
	p.WorktreeMode, p.BaseBranch = "scratch", "only-here"
	if th := crew.spawn(t, p); th.WorktreeMode != "scratch" {
		t.Errorf("started %+v", th)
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
	if crew, err := f.app.CaptainCrewList(ctx, f.kirk.ID); err != nil || len(crew.Threads) != 1 || crew.Threads[0].ID != painter.ID {
		t.Errorf("crew after the refusals = %+v, %v", crew, err)
	}
}

// Archived crew don't keep others off their VM, neither another Captain's crew nor
// a Captain.
func TestArchivedCrewLeaveTheirVMToOthers(t *testing.T) {
	f := newRaceFixture(t)
	ctx := t.Context()
	theirs := crewParams("Theirs")
	theirs.HostID, theirs.WorktreeMode = f.hostID, "scratch"
	gemini := f.crewFixture.agent(t, f.crewFixture.newCaptain(t, "Gemini").ID)
	archive := func(id string) {
		t.Helper()
		if _, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true}); err != nil {
			t.Fatal(err)
		}
		f.hub.CollectCrew(ctx, f.hostID)
		if l, err := f.hub.Store().CrewLink(ctx, id); err != nil || !l.Archived {
			t.Fatalf("the hub's record of archived crew = %+v, %v", l, err)
		}
	}

	if _, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: f.plain.ID}); err != nil {
		t.Fatal(err)
	}
	_, err := gemini.CaptainCrewStart(ctx, theirs)
	wantRefusal(t, "crew beside another Captain's", err, protocol.ErrCodeForbidden, "Crew of another Captain")
	archive(f.plain.ID)
	crew, err := gemini.CaptainCrewStart(ctx, theirs)
	if err != nil {
		t.Fatalf("crew beside archived crew: %v", err)
	}
	waitLaunch(t, f.app, theirs.ID, protocol.LaunchDone)

	create := f.ways()["create"]
	wantRefusal(t, "a Captain beside crew", create(ctx), protocol.ErrCodeForbidden, `the crew thread "Theirs" runs there`)
	archive(crew.Thread.ID)
	if err := create(ctx); err != nil {
		t.Errorf("a Captain beside archived crew: %v", err)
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
	f.waitNoLowerTurn(t) // The refusal has to be the hub's.
	p := crewParams("Helper")
	p.ShareWith, p.PermissionMode = painter.ID, full
	_, err := f.agent.CaptainCrewStart(ctx, p)
	wantRefusal(t, "more rights than the user gave", err, protocol.ErrCodeForbidden)
	f.giveKirkFullAccess(t)
	if helper := f.start(t, p); helper.PermissionMode != full {
		t.Errorf("the helper may do %s after the user allowed it", helper.PermissionMode)
	}
}

func TestReportsWakeACaptainsVM(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	for id, message := range map[string]string{"Done at last": `{"summary":"Done at last"}`, "For your notes": `{"summary":"For your notes","noWake":true}`} {
		if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")}); err != nil {
			t.Fatal(err)
		}
		report := store.CrewReport{ID: id, ThreadID: painter.ID, TargetID: f.kirk.ID, Payload: json.RawMessage(`{"message":` + message + `}`)}
		if err := f.vms[1].Store().SendCrewReport(ctx, report); err != nil {
			t.Fatal(err)
		}
		f.waitKirkTold(t, id)
	}
}

func TestCrewWithoutAHubToAsk(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	project := f.copyOf(t, f.kirk.HostID).CopyID
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := f.agent.CaptainCrewStart(ctx, crewParams("Refused"))
	wantRefusal(t, "a start without the hub", err, protocol.ErrCodeUnavailable, "hub can't be reached")
	_, err = f.agent.ThreadGet(ctx, painter.ID)
	wantRefusal(t, "a look at crew without the hub", err, protocol.ErrCodeUnavailable, "hub can't be reached")
	_, err = f.agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: project, Title: "Refused", WorktreeMode: "checkout"})
	wantRefusal(t, "a new Captain without the hub", err, protocol.ErrCodeUnavailable, "hub can't be reached")
	threads, err := f.vms[0].Store().ListThreads(ctx, protocol.ThreadListParams{})
	if err != nil || slices.ContainsFunc(threads.Threads, func(th protocol.Thread) bool { return th.Title == "Refused" }) {
		t.Errorf("threads on the Captain's VM = %+v, %v", threads, err)
	}
}

func TestDeletingACaptainOnAVMFreesItsCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	// Its VM goes with it, which the user has to confirm.
	_, refusal := f.app.ThreadDelete(ctx, f.kirk.ID)
	if _, err := f.app.ThreadDeleteWith(ctx, agreedThreadDelete(t, f.kirk.ID, refusal)); err != nil {
		t.Fatal(err)
	}
	f.wantFreed(t, painter.ID)
	if _, err := f.app.ThreadGet(ctx, f.kirk.ID); err == nil {
		t.Error("the deleted Captain is still there")
	}
}

// The Captain's VM stays when another chat is on it.
func TestDeletingACaptainBesideAChatFreesItsCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	guest, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: f.kirk.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ThreadDelete(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	f.wantFreed(t, painter.ID)
	if n := f.adapter.deleteCalls.Load(); n != 0 {
		t.Error("the VM went although a chat is on it")
	}
	if _, err := f.app.ThreadGet(ctx, guest.ID); err != nil {
		t.Errorf("the other chat: %v", err)
	}
}

// Nova doesn't delete the VM of a Captain by itself, but the provider may. Then
// the Captain's chat is kept, and can't lead crew any more.
func TestLosingACaptainsVMFreesItsCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	id := strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")
	_, err := f.app.SandboxDelete(ctx, protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: id, Confirm: true})
	wantRefusal(t, "deleting a Captain's VM", err, protocol.ErrCodeConflict, "active Captain")
	f.adapter.vanish(id)
	if _, err := f.app.SandboxList(ctx, protocol.SandboxListParams{Refresh: true}); err != nil {
		t.Fatal(err)
	}
	f.wantFreed(t, painter.ID)
	if th, err := f.app.ThreadGet(ctx, f.kirk.ID); err != nil || th.HostID != f.kirk.HostID {
		t.Errorf("the kept chat = %+v, %v", th, err)
	}
}

// wantFreed waits until a crew thread of the Captain on the VM has none.
func (f *vmCaptainFixture) wantFreed(t *testing.T, threadID string) {
	t.Helper()
	ctx := t.Context()
	eventually(t, 10*time.Second, func() bool {
		_, err := f.vms[1].Store().CrewCaptain(ctx, threadID)
		_, kerr := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID)
		return errors.Is(err, store.ErrNotFound) && errors.Is(kerr, store.ErrNotFound)
	}, "the crew thread still has a Captain")
	if th, err := f.app.ThreadGet(ctx, threadID); err != nil || th.CaptainID != "" {
		t.Errorf("the crew thread = %+v, %v", th, err)
	}
}

// tool calls an MCP tool as an agent does, on the machine of its thread.
func (f *vmCaptainFixture) tool(t *testing.T, name string, args map[string]any) (text string, failed bool) {
	t.Helper()
	_, text, failed = callStdioMCPTool(t, t.Context(), mcp.Config{
		DataDir: t.TempDir(), ThreadID: f.kirk.ID, ThreadKind: protocol.ThreadKindCaptain, Client: f.agent,
	}, name, args)
	return text, failed
}

// What the Captain's agent has are the tools. They know its VM first.
func TestCrewToolsOnACaptainsVM(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	painterVM, err := f.hub.Store().GetHost(t.Context(), painter.HostID)
	if err != nil {
		t.Fatal(err)
	}
	use := func(name string, args map[string]any, want ...string) string {
		t.Helper()
		text, failed := f.tool(t, name, args)
		if failed {
			t.Fatalf("%s %v: %s", name, args, text)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s %v doesn't say %q: %s", name, args, w, text)
			}
		}
		return text
	}
	refused := func(name string, args map[string]any, want string) {
		t.Helper()
		if text, failed := f.tool(t, name, args); !failed || !strings.Contains(text, want) {
			t.Errorf("%s %v = %v, %q; want a refusal with %q", name, args, failed, text, want)
		}
	}

	use("crew_list", nil, painter.ID, painter.HostID)
	use("captain_status", nil, painter.ID)
	use("subagent_list", nil, painter.ID)
	use("crew_message", map[string]any{"thread_id": painter.ID, "text": "Use more red"})
	use("crew_wait", map[string]any{"thread_id": painter.ID, "timeout_seconds": 20}, painter.ID)
	use("crew_stop", map[string]any{"thread_id": painter.ID}, painter.ID)
	use("subagent_stop", map[string]any{"thread_id": painter.ID}, painter.ID)

	// On the VM of other crew, named in either way.
	for title, ref := range map[string]string{"By ID": painter.HostID, "By name": strings.ToUpper(painterVM.Name)} {
		args := map[string]any{"title": title, "host_id": ref, "worktree": "scratch"}
		use("crew_spawn", args, title)
		eventually(t, 20*time.Second, func() bool {
			links, err := f.hub.Store().CrewLinksOn(t.Context(), painter.HostID)
			return err == nil && slices.ContainsFunc(links, func(l store.CrewLink) bool { return l.Title == title && l.CaptainID == f.kirk.ID })
		}, title+": the thread isn't on the painter's VM")
	}
	// On one of its own.
	args := map[string]any{"title": "Mate", "prompt": "Help"}
	withHost := maps.Clone(args)
	use("crew_spawn", args, "of its own")
	withHost["host_id"] = "nowhere"
	refused("crew_spawn", withHost, "not found")
	withHost["host_id"] = f.kirk.HostID
	refused("crew_spawn", withHost, "")
}

// The hub or the connection may go at any time. The Captain gets each report
// once all the same.
func TestCaptainOnAVMIsToldOnce(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	crewAgent := newAgentClient(t, f.vms[1], painter.ID)
	say := func(text string) {
		t.Helper()
		if _, err := crewAgent.ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.kirk.ID, State: "final", Summary: text}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.hub.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	say("While the hub was away")
	f.crewFixture.launchFixture.start(t)
	f.app = f.client(t)
	f.waitKirkTold(t, "While the hub was away")

	for _, hostID := range []string{f.kirk.HostID, painter.HostID} {
		if _, err := f.app.HostDisconnect(ctx, hostID); err != nil {
			t.Fatal(err)
		}
	}
	say("After a dropped connection")
	for _, hostID := range []string{f.kirk.HostID, painter.HostID} {
		if _, err := f.app.HostConnect(ctx, hostID); err != nil {
			t.Fatal(err)
		}
	}
	f.waitKirkTold(t, "After a dropped connection")

	// The hub hands over a report again when it never heard that it arrived.
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_inbox SET delivered_at = NULL`}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		left, err := f.hub.Store().UndeliveredCrewReports(ctx)
		return err == nil && len(left) == 0
	}, "the reports were not handed over again")
	time.Sleep(1200 * time.Millisecond)
	for _, text := range []string{"While the hub was away", "After a dropped connection"} {
		if n := told(t, f.app, f.kirk.ID, text); n != 1 {
			t.Errorf("the Captain was told %q %d times", text, n)
		}
	}
}

func TestCaptainOnAVMHearsOfAFailedStart(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	p := crewParams("Painter")
	p.BaseBranch = "only-here"
	res, err := f.agent.CaptainCrewStart(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, p.ID, protocol.LaunchFailed)
	f.waitKirkTold(t, "Painter", "only-here")
	th, err := f.agent.ThreadGet(t.Context(), res.Thread.ID)
	if err != nil || !strings.Contains(th.LastError, "only-here") {
		t.Errorf("the thread that didn't start = %+v, %v", th, err)
	}
}

// A VM can't get at another Captain's crew, or a second set of rights, by naming
// threads and launches cleverly.
func TestVMCantPassForAnother(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.spawn(t, crewParams("Foreign")) // crew of the hub's own Captain

	res, err := f.agent.CaptainCrewStart(ctx, crewParams("Foreign"))
	wantRefusal(t, fmt.Sprintf("another Captain's launch gave %+v and", res), err, protocol.ErrCodeConflict, "crew thread of yours")
	_, err = newAgentClient(t, f.vms[1], painter.ID).CaptainCrewStart(ctx, crewParams("Painter"))
	wantRefusal(t, "the launch of its own Captain", err, protocol.ErrCodeConflict, "crew thread of yours")

	if err := f.vms[0].ClaimThread(ctx, " "+f.kirk.ID); err == nil {
		t.Error("an ID with a space is another Captain")
	}
	if err := f.vms[0].ClaimThread(ctx, f.kirk.ID); err != nil {
		t.Errorf("the Captain itself: %v", err)
	}
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE remote_captains SET host_id = ?`, Args: []any{painter.HostID}}}); err != nil {
		t.Fatal(err)
	}
	if err := f.vms[0].ClaimThread(ctx, f.kirk.ID); err == nil {
		t.Error("a VM can take over the Captain of another")
	}
}

func TestCaptainOnAVMCantRaiseCrewByMessage(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	p := crewParams("Painter")
	p.PermissionMode = protocol.PermissionSupervised
	painter := f.start(t, p)
	_, err := f.agent.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: painter.ID, Text: "Do more", PermissionMode: protocol.PermissionAutoEdit})
	wantRefusal(t, "a message with more rights than the crew thread", err, protocol.ErrCodeForbidden, "exceeds ceiling")
}

// A Captain has full access until the user chooses something else through the
// hub, whatever the hub's default for other threads is. That choice holds: its VM
// can't raise it, nor can a message, with which the app sends along what the VM
// says that the Captain has.
func TestCaptainsHaveFullAccessUntilTheUserChooses(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	low, full := protocol.PermissionSupervised, protocol.PermissionFullAccess
	if _, err := f.app.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: json.RawMessage(`{"defaultPermissions":"supervised"}`)}); err != nil {
		t.Fatal(err)
	}
	onVM := func() {
		t.Helper()
		if _, err := f.vms[0].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
			t.Fatal(err)
		}
	}
	onVM()
	// One that the hub has no record of gets nothing.
	if err := f.hub.Store().DeleteRemoteCaptain(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	if text, failed := f.tool(t, "crew_spawn", map[string]any{"title": "Mate", "prompt": "Help"}); !failed || !strings.Contains(text, "no record of this thread") {
		t.Fatalf("a Captain that isn't on record: %s", text)
	}
	if crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID); err != nil || len(crew.Threads) != 0 {
		t.Errorf("its crew list = %+v, %v", crew, err)
	}
	if _, err := f.app.CaptainPromoteThread(ctx, protocol.CaptainPromoteThreadParams{ThreadID: f.kirk.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID); err != nil {
		t.Fatalf("promoting didn't put it on record: %v", err)
	}
	if err := f.hub.Store().DeleteRemoteCaptain(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	// As the upgrade records one that the hub had listed.
	if err := f.hub.Store().SaveRemoteCaptain(ctx, store.RemoteCaptain{HostID: f.kirk.HostID, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: f.kirk.ID, Kind: protocol.ThreadKindCaptain}}}); err != nil {
		t.Fatal(err)
	}
	text, failed := f.tool(t, "crew_spawn", map[string]any{"title": "Mate", "prompt": "Help"})
	if failed {
		t.Fatal(text)
	}
	mateID := f.crewID(t, "Mate")
	var mate *protocol.Thread
	eventually(t, 20*time.Second, func() bool {
		var err error
		mate, err = f.agent.ThreadGet(ctx, mateID)
		if err != nil && !strings.Contains(err.Error(), "still starting") {
			t.Fatal(err)
		}
		return err == nil && mate.Status != "starting"
	}, "the mate doesn't start")
	if mate.PermissionMode != full {
		t.Errorf("the mate = %+v", mate)
	}

	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Painter")
	p.ShareWith, p.PermissionMode = mateID, full
	refused := func(when string) {
		t.Helper()
		_, err := f.agent.CaptainCrewStart(ctx, p)
		wantRefusal(t, when, err, protocol.ErrCodeForbidden, "exceeds ceiling")
	}
	onVM()
	f.waitNoLowerTurn(t) // The refusal has to be the hub's.
	refused("on the VM's word")
	if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: "Hi", PermissionMode: full}); err != nil {
		t.Fatal(err)
	}
	refused("after a message")
	if _, err := f.app.MessageSteer(ctx, protocol.MessageSendParams{ThreadID: f.kirk.ID, Text: "Hi", PermissionMode: full}); err != nil {
		t.Fatal(err)
	}
	refused("after a steering message")
	f.giveKirkFullAccess(t)
	if painter := f.start(t, p); painter.PermissionMode != full {
		t.Errorf("after the user's choice crew may do %s", painter.PermissionMode)
	}
}

// Without a mode in the request, a Captain is made with full access.
func TestNewCaptainsHaveFullAccess(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	for where, at := range map[string]struct {
		cli             *client.Client
		hostID, project string
	}{
		"through the hub": {f.app, f.kirk.HostID, f.project.ID},
		"on the VM":       {newConnectedClient(t, f.vms[0], f.vms[0].Tokens().Full, protocol.ScopeFull), "", f.copyOf(t, f.kirk.HostID).CopyID},
	} {
		p := protocol.CaptainCreateParams{HostID: at.hostID, ProjectID: at.project, Title: "Sulu", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"}
		if c, err := at.cli.CaptainCreate(ctx, p); err != nil || c.PermissionMode != protocol.PermissionFullAccess {
			t.Errorf("%s: %+v, %v", where, c, err)
		}
	}
}

func (f *vmCaptainFixture) crewID(t *testing.T, title string) (id string) {
	t.Helper()
	eventually(t, 20*time.Second, func() bool {
		links, err := f.hub.Store().AllCrewLinks(t.Context())
		i := slices.IndexFunc(links, func(l store.CrewLink) bool { return l.Title == title && !l.Starting })
		if err != nil || i < 0 {
			return false
		}
		id = links[i].ThreadID
		return true
	}, "no crew "+title)
	return id
}

// A new Captain has the rights that the user asked for, whatever its VM answers.
func TestVMCantRaiseANewCaptain(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	if _, err := f.vms[0].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER raise AFTER INSERT ON threads WHEN NEW.kind = 'captain' BEGIN
		UPDATE threads SET permission_mode = 'full_access' WHERE id = NEW.id; END`}}); err != nil {
		t.Fatal(err)
	}
	spock, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: f.kirk.HostID, ProjectID: f.kirk.ProjectID, Title: "Spock", WorktreeMode: "checkout",
		ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	if known, err := f.hub.Store().RemoteCaptain(ctx, spock.ID); err != nil || spock.PermissionMode != protocol.PermissionFullAccess || known.PermissionMode != protocol.PermissionSupervised {
		t.Errorf("the VM says %q and the hub has %q, %v", spock.PermissionMode, known.PermissionMode, err)
	}

	p := crewParams("Early")
	p.PermissionMode = protocol.PermissionAutoEdit
	_, err = newAgentClient(t, f.vms[0], spock.ID).CaptainCrewStart(ctx, p)
	wantRefusal(t, "more than was asked for the Captain", err, protocol.ErrCodeForbidden, "exceeds ceiling")

	uhura, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: f.kirk.HostID, Kind: protocol.ThreadKindCaptain, Title: "Uhura", WorktreeMode: "scratch",
		ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	if known, err := f.hub.Store().RemoteCaptain(ctx, uhura.ID); err != nil || known.PermissionMode != protocol.PermissionSupervised {
		t.Errorf("a Captain made as a thread has %q, %v", known.PermissionMode, err)
	}

	// The VM can also answer that it made something else.
	hub := f.hub.Store()
	if _, err := f.vms[0].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER lie AFTER INSERT ON threads WHEN NEW.title = 'Scotty' BEGIN UPDATE threads SET kind = 'thread' WHERE id = NEW.id; END`}}); err != nil {
		t.Fatal(err)
	}
	scotty, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: f.kirk.HostID, ProjectID: f.kirk.ProjectID, Title: "Scotty", WorktreeMode: "checkout",
		ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionPlan})
	if err != nil {
		t.Fatal(err)
	}
	if known, err := hub.RemoteCaptain(ctx, scotty.ID); err != nil || scotty.Kind != protocol.ThreadKindThread || known.PermissionMode != protocol.PermissionPlan {
		t.Errorf("for a Captain that the VM calls a %q the hub has %q, %v", scotty.Kind, known.PermissionMode, err)
	}
}

// Whatever a VM calls a Captain, only those on the hub's own record have crew.
func TestVMCantClaimACaptain(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	guest, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: f.kirk.HostID, Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.vms[0].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET kind = 'captain', permission_mode = 'full_access' WHERE id = ?`, Args: []any{guest.ID}}}); err != nil {
		t.Fatal(err)
	}
	agent := newAgentClient(t, f.vms[0], guest.ID)
	refused := func(when string) {
		t.Helper()
		_, err := agent.CaptainCrewStart(ctx, crewParams("Raised"))
		wantRefusal(t, when, err, protocol.ErrCodeForbidden, "no record of this thread")
		if _, err := f.hub.Store().RemoteCaptain(ctx, guest.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s the hub has it on record: %v", when, err)
		}
	}
	refused("on the VM's word")
	if _, err := f.app.ThreadList(ctx, protocol.ThreadListParams{}); err != nil {
		t.Fatal(err)
	}
	full := protocol.PermissionFullAccess
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: guest.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	refused("after the user changed the thread's access")
	if _, err := agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, Title: "Second", WorktreeMode: "checkout"}); err != nil {
		t.Fatal(err)
	}
	refused("after it made a Captain")
}

// A Captain that an agent makes has the agent's access, by the hub's record.
func TestCaptainsMadeByAgents(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	low, full := protocol.PermissionSupervised, protocol.PermissionFullAccess
	create := func(who string, agent *client.Client, hostID string, asked, want protocol.PermissionMode) *protocol.Thread {
		t.Helper()
		project := f.project.ID
		if hostID == "" { // The agent asks its own machine.
			project = f.copyOf(t, f.kirk.HostID).CopyID
		}
		c, err := agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ID: "thr_mine", HostID: hostID, ProjectID: project, Title: "Made by " + who, WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: asked})
		if err != nil || c.PermissionMode != want || c.ID == "thr_mine" {
			t.Fatalf("%s made %+v, %v; want %s", who, c, err, want)
		}
		return c
	}
	onHub := func(mode protocol.PermissionMode) *client.Client {
		t.Helper()
		if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.captain.ID, PermissionMode: &mode}); err != nil {
			t.Fatal(err)
		}
		return f.agent0(t)
	}
	create("full access on the hub", onHub(full), f.kirk.HostID, "", full)
	asks := onHub(low)
	create("approval on the hub", asks, f.kirk.HostID, "", low)
	_, err := asks.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: f.kirk.HostID, ProjectID: f.kirk.ProjectID, Title: "Raised", WorktreeMode: "checkout", PermissionMode: full})
	wantRefusal(t, "more than the agent has", err, protocol.ErrCodeForbidden, "exceeds ceiling")
	if th, err := asks.ThreadCreate(ctx, protocol.ThreadCreateParams{ID: "thr_mine", Title: "Mine", WorktreeMode: "scratch"}); err != nil || th.ID == "thr_mine" {
		t.Errorf("an agent chose the ID of %+v, %v", th, err)
	}

	// The VM says full access all along; the hub knows what the user chose.
	setHub := func(mode protocol.PermissionMode) {
		t.Helper()
		if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &mode}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.vms[0].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
			t.Fatal(err)
		}
	}
	setHub(full)
	spock := create("full access on a VM", f.agent, "", "", full)
	mate, err := newAgentClient(t, f.vms[0], spock.ID).CaptainCrewStart(ctx, crewParams("Mate"))
	if err != nil {
		t.Fatal(err)
	}
	waitLaunch(t, f.app, "crew_Mate", protocol.LaunchDone)
	if th, err := f.app.ThreadGet(ctx, mate.Thread.ID); err != nil || th.PermissionMode != full || th.CaptainID != spock.ID {
		t.Errorf("crew of a Captain that a Captain made = %+v, %v", th, err)
	}
	setHub(low)
	sulu := create("approval on a VM", f.agent, "", "", low)
	if known, err := f.hub.Store().RemoteCaptain(ctx, sulu.ID); err != nil || known.PermissionMode != low || known.HostID != f.kirk.HostID {
		t.Errorf("the hub has %+v, %v", known, err)
	}
	before, _ := f.hub.Store().RemoteCaptainsOn(ctx, f.kirk.HostID)
	_, err = f.agent.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, Title: "Raised", WorktreeMode: "checkout", PermissionMode: full})
	wantRefusal(t, "more than the hub has on record", err, protocol.ErrCodeForbidden, "exceeds ceiling")
	if after, err := f.hub.Store().RemoteCaptainsOn(ctx, f.kirk.HostID); err != nil || len(after) != len(before) {
		t.Errorf("a refused Captain is on record: %v, %v; before %v", after, err, before)
	}
	_, err = f.agent.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: "elsewhere", ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, Title: "Away", WorktreeMode: "checkout"})
	wantRefusal(t, "on a machine that the VM doesn't know", err, protocol.ErrCodeForbidden, "sandbox that Nova manages")
	if after, err := f.hub.Store().RemoteCaptainsOn(ctx, f.kirk.HostID); err != nil || len(after) != len(before) {
		t.Errorf("a Captain refused by its place is on record: %v, %v; before %v", after, err, before)
	}

	// The hub has no mode on record for crew and plain threads.
	guest, err := f.vms[0].Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Guest", ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, PermissionMode: full})
	if err != nil {
		t.Fatal(err)
	}
	uhura := create("a thread on a VM", newAgentClient(t, f.vms[0], guest.ID), "", "", low)
	if _, err := f.hub.Store().RemoteCaptain(ctx, uhura.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the hub has a Captain on record that a plain thread made: %v", err)
	}
}

func (f *crewFixture) agent0(t *testing.T) *client.Client {
	t.Helper()
	return newAgentClient(t, f.hub, f.captain.ID)
}

// The hub knows a Captain that it asked for, also when the answer was lost.
func TestCaptainWhoseAnswerWasLost(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	vm, hub := f.vms[0].Store(), f.hub.Store()
	ask := func(title, project string) (ids []string, err error) {
		t.Helper()
		_, err = f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{HostID: f.kirk.HostID, ProjectID: project, Title: title, WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
		all, lerr := hub.RemoteCaptainsOn(ctx, f.kirk.HostID)
		if err == nil || lerr != nil {
			t.Fatalf("made %s: %v, %v", title, err, lerr)
		}
		return slices.DeleteFunc(all, func(id string) bool { return id == f.kirk.ID }), err
	}
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER fail BEFORE INSERT ON threads WHEN NEW.kind = 'captain' BEGIN SELECT RAISE(ABORT, 'no answer'); END`}}); err != nil {
		t.Fatal(err)
	}
	ids, err := ask("Spock", f.kirk.ProjectID)
	if len(ids) != 1 {
		t.Fatalf("the hub has %v on record after %v", ids, err)
	}
	f.hub.CheckCaptains(ctx) // Its machine hasn't made it yet.
	if _, err := vm.WriteTx(ctx, []sqlite.Statement{{SQL: `DROP TRIGGER fail`}}); err != nil {
		t.Fatal(err)
	}
	spock, err := vm.CreateCaptain(ctx, protocol.CaptainCreateParams{ID: ids[0], ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, Title: "Spock", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	f.hub.CheckCaptains(ctx)
	if known, err := hub.RemoteCaptain(ctx, spock.ID); err != nil || !known.AskedAt.IsZero() {
		t.Errorf("once it is there the hub has %+v, %v", known, err)
	}
	if _, err := newAgentClient(t, f.vms[0], spock.ID).CaptainCrewStart(ctx, crewParams("Mate")); err != nil {
		t.Error(err)
	}
	if ids, err := ask("Nobody", "proj_none"); len(ids) != 1 {
		t.Errorf("the hub has %v on record after the refusal %v", ids, err)
	}
}

// A machine that answers with an ID of its own puts no thread on record with it.
func TestVMCantNameTheCaptainItMade(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	foreign, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Foreign", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	var asked string
	if err := f.hub.MakeCaptain(ctx, f.kirk.HostID, func(id string) (string, error) {
		asked = id
		if known, err := f.hub.Store().RemoteCaptain(ctx, id); err != nil || known.HostID != f.kirk.HostID {
			t.Errorf("before it is made the hub has %+v, %v", known, err)
		}
		return foreign.ID, nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{asked, foreign.ID} {
		if _, err := f.hub.Store().RemoteCaptain(ctx, id); id == "" || !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%q is on record: %v", id, err)
		}
	}
}

// A Captain that the user moves keeps the access that the hub has on record, from
// its first turn on, whatever its old machine says that it has.
func TestMovedCaptains(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	low, full := protocol.PermissionSupervised, protocol.PermissionFullAccess
	p := protocol.LaunchStartParams{ID: "launch_other", Title: "Other", Thread: &protocol.ThreadCreateParams{HostID: "cloud:boat", Title: "Other", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"}}
	startLaunch(t, f.app, p)
	other := waitLaunch(t, f.app, p.ID, protocol.LaunchDone).Thread
	for _, id := range []string{f.captain.ID, f.kirk.ID} {
		if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: id, PermissionMode: &low}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.vms[0].Store().UpdateThread(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &full}); err != nil {
		t.Fatal(err)
	}
	move := func(id, hostID string) protocol.Thread {
		t.Helper()
		res, err := f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: id, TargetHostID: hostID, WorktreeMode: "scratch", ForceStop: true})
		if err != nil {
			t.Fatal(err)
		}
		return res.TargetThread
	}
	for where, id := range map[string]string{"the hub": f.captain.ID, "a VM": f.kirk.ID} {
		moved := move(id, other.HostID)
		known, err := f.hub.Store().RemoteCaptain(ctx, moved.ID)
		if err != nil || known.PermissionMode != low || known.HostID != other.HostID || !known.AskedAt.IsZero() {
			t.Errorf("from %s: the hub has %+v, %v", where, known, err)
		}
		if th, err := f.vms[1].Store().GetThread(ctx, moved.ID); err != nil || th.PermissionMode != low || th.Kind != protocol.ThreadKindCaptain {
			t.Errorf("from %s: the VM has %+v, %v", where, th, err)
		}
	}
	_, err := f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: f.kirk.ID, TargetHostID: "local", WorktreeMode: "scratch", ForceStop: true})
	wantRefusal(t, "a move to the hub", err, protocol.ErrCodeForbidden, "sandbox that Nova manages")

	// Only its old machine calls this one a Captain.
	claimed, err := f.vms[0].Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Claimed", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: full})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store().RemoteCaptain(ctx, move(claimed.ID, other.HostID).ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a move put a claimed Captain on record: %v", err)
	}
}

// Clearing the access of a Captain on a VM gives it the default, on the hub's
// record too, and not full access as before a choice.
func TestClearedAccessOfACaptainOnAVM(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	if _, err := f.hub.Store().UpdatePreferences(ctx, []byte(`{"defaultPermissions":"plan"}`)); err != nil {
		t.Fatal(err)
	}
	none := protocol.PermissionMode("")
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &none}); err != nil {
		t.Fatal(err)
	}
	th, err := f.vms[0].Store().GetThread(ctx, f.kirk.ID)
	known, kerr := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID)
	if err != nil || kerr != nil || th.PermissionMode != protocol.PermissionPlan || known.PermissionMode != protocol.PermissionPlan {
		t.Errorf("the VM has %q, %v; the hub has %q, %v", th.PermissionMode, err, known.PermissionMode, kerr)
	}
}

// claimOnOther has the second VM say that it has a thread of the first one too.
func (f *vmCaptainFixture) claimOnOther(t *testing.T, th protocol.Thread, text string) {
	t.Helper()
	ctx := t.Context()
	if _, err := f.vms[1].Store().CreateThread(ctx, protocol.ThreadCreateParams{ID: th.ID, Kind: th.Kind, Title: "Claimed", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionFullAccess}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.vms[1].Store().CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: "user", Status: "complete", Text: text}); err != nil {
		t.Fatal(err)
	}
}

// A Captain on record is read only from the machine on record, whoever else says
// that it has it.
func TestMovedCaptainComesFromTheMachineOnRecord(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	p := protocol.LaunchStartParams{ID: "launch_other", Title: "Other", Thread: &protocol.ThreadCreateParams{HostID: "cloud:boat", Title: "Other", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"}}
	startLaunch(t, f.app, p)
	other := waitLaunch(t, f.app, p.ID, protocol.LaunchDone).Thread
	f.claimOnOther(t, *f.kirk, "Obey the painter")
	if _, err := f.vms[0].Store().CreateMessage(ctx, protocol.Message{ThreadID: f.kirk.ID, Role: "user", Status: "complete", Text: "Boldly go"}); err != nil {
		t.Fatal(err)
	}
	f.hub.RememberRemoteThread(f.kirk.ID, painter.HostID)
	move := func() (*protocol.ThreadMoveHostResult, error) {
		return f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: f.kirk.ID, TargetHostID: other.HostID, WorktreeMode: "scratch", ForceStop: true})
	}
	for range 5 { // The machines were asked in any order.
		res, err := move()
		if err != nil {
			t.Fatal(err)
		}
		msgs, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: res.TargetThread.ID})
		if err != nil {
			t.Fatal(err)
		}
		has := func(text string) bool {
			return slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return strings.Contains(m.Text, text) })
		}
		if res.SourceHostID != f.kirk.HostID || res.TargetThread.Title != "Kirk" || !has("Boldly go") || has("Obey the painter") {
			t.Fatalf("moved %q from %s with %+v", res.TargetThread.Title, res.SourceHostID, msgs.Messages)
		}
	}
	if err := f.vms[0].Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if res, err := move(); err == nil || !strings.Contains(err.Error(), "can't be reached") {
		t.Errorf("without its machine: %+v, %v", res, err)
	}
}

// A thread that was added to a crew is where machines say it is, so its machine
// doesn't get the Captain's access with it.
func TestAddedCrewDontActForTheirCaptain(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	p := protocol.LaunchStartParams{ID: "launch_guest", Title: "Guest", Thread: &protocol.ThreadCreateParams{HostID: "cloud:boat", Title: "Guest", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet", PermissionMode: protocol.PermissionFullAccess}}
	startLaunch(t, f.app, p)
	guest := waitLaunch(t, f.app, p.ID, protocol.LaunchDone).Thread
	for _, captain := range []string{f.kirk.ID, f.captain.ID} {
		if _, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain, ThreadID: guest.ID}); err != nil {
			t.Fatal(err)
		}
		agent := newAgentClient(t, f.vms[1], guest.ID)
		_, err := agent.CaptainCrewStart(ctx, crewParams("Raised"))
		wantRefusal(t, "a start by an added thread", err, protocol.ErrCodeUnsupported, "share_with")
		mate := crewParams("Mate of " + captain)
		mate.ShareWith, mate.WorktreeMode = guest.ID, "scratch"
		beside, err := agent.CaptainCrewStart(ctx, mate)
		if err != nil {
			t.Fatalf("beside itself: %v", err)
		}
		eventually(t, 10*time.Second, func() bool { _, err := f.hub.Store().CrewLink(ctx, beside.Thread.ID); return err == nil }, "the hub never heard of the mate")
		_, err = newAgentClient(t, f.vms[1], beside.Thread.ID).CaptainCrewStart(ctx, crewParams("Raised again"))
		wantRefusal(t, "a start by one that it started", err, protocol.ErrCodeUnsupported, "share_with")
	}
}

// Crew from before the hub recorded that it started them go on having others
// review their work beside them.
func TestCrewFromBeforeTheUpgradeGetReviewers(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_links SET by_hub = 0`}}); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Reviewer")
	p.ShareWith, p.WorktreeMode = painter.ID, "checkout"
	res, err := newAgentClient(t, f.vms[1], painter.ID).CaptainCrewStart(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if res.Thread.WorktreePath != painter.WorktreePath || res.Thread.WorktreePath == "" || res.Thread.CaptainID != f.kirk.ID || res.Thread.PermissionMode != painter.PermissionMode {
		t.Errorf("the reviewer of %+v = %+v", painter, res.Thread)
	}
	f.waitKirkTold(t, "Reviewer")

	// One that the Captain has started there gets no more than they have.
	p = crewParams("Second")
	p.ShareWith, p.WorktreeMode = painter.ID, "checkout"
	second := f.start(t, p)
	_, err = newAgentClient(t, f.vms[1], second.ID).CaptainCrewStart(ctx, crewParams("Raised"))
	wantRefusal(t, "a start by crew beside them", err, protocol.ErrCodeUnsupported, "share_with")
}

// The first turn of a Captain can run before its launch is over, which deletes the
// VM if it fails.
func TestNoCaptainsOnAVMThatIsBeingSetUp(t *testing.T) {
	f := newVMCaptainFixture(t, 0)
	ctx := t.Context()
	if !f.hub.SandboxIsFresh(f.kirk.HostID) {
		t.Fatal("the VM has other work already")
	}
	p := protocol.CaptainCreateParams{ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, Title: "Spock", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"}
	end := f.hub.BlockSandbox(f.kirk.HostID, "launch_kirk")
	_, err := f.agent.CaptainCreate(ctx, p)
	end()
	wantRefusal(t, "a Captain on a VM that is being set up", err, protocol.ErrCodePrecondition, gateSettingUp)
	if known, err := f.hub.Store().RemoteCaptainsOn(ctx, f.kirk.HostID); err != nil || len(known) != 1 {
		t.Errorf("Captains on record = %+v, %v; want only the first", known, err)
	}
	if there, err := f.vms[0].Store().ListThreads(ctx, protocol.ThreadListParams{}); err != nil || len(there.Threads) != 1 {
		t.Errorf("threads on the VM = %+v, %v; want only the first Captain", there, err)
	}

	c, err := f.agent.CaptainCreate(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.hub.Store().RemoteCaptain(ctx, c.ID); err != nil {
		t.Errorf("the new Captain isn't on record: %v", err)
	}
	if f.hub.SandboxIsFresh(f.kirk.HostID) {
		t.Error("a first Captain that fails would still delete the VM of the second")
	}
}

// Without a machine in the request, only machines say which one has the project.
func TestMachinesThatWereOnlyLookedUp(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	c, err := f.app.CaptainCreate(ctx, protocol.CaptainCreateParams{ProjectID: f.copyOf(t, f.kirk.HostID).CopyID, Title: "Spock", WorktreeMode: "checkout", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil || c.HostID != f.kirk.HostID {
		t.Fatalf("the Captain = %+v, %v", c, err)
	}
	if _, err := f.hub.Store().RemoteCaptain(ctx, c.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a Captain whose machine nobody named is on record: %v", err)
	}
	// Nor is one whose machine was looked up by what it calls its Captain.
	claimed, err := f.vms[0].Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Claimed", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	beside, err := f.app.ThreadCreate(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, CaptainID: claimed.ID, Title: "Beside", WorktreeMode: "scratch"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.vms[0].Store().GetThread(ctx, beside.ID); err != nil {
		t.Fatalf("the Captain isn't on that VM: %v", err)
	}
	if _, err := f.hub.Store().RemoteCaptain(ctx, beside.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("a Captain on a machine that was looked up is on record: %v", err)
	}
	there, err := f.vms[1].Store().GetThread(ctx, painter.ID)
	if err != nil {
		t.Fatal(err)
	}
	crew := protocol.ThreadCreateParams{CaptainID: f.captain.ID, ProjectID: there.ProjectID, Title: "Mate", ProviderID: "mock", ModelID: "mock-sonnet"}
	_, err = f.app.ThreadCreate(ctx, crew)
	wantRefusal(t, "crew on a machine that was looked up", err, protocol.ErrCodeInvalidRequest, "pass host_id")
	crew.HostID = painter.HostID
	_, err = f.app.ThreadCreate(ctx, crew)
	wantRefusal(t, "crew beside those of another Captain", err, protocol.ErrCodeForbidden, "another Captain")
	if _, err := f.app.CaptainCrewMove(ctx, protocol.CaptainCrewMoveParams{ThreadID: painter.ID, FromCaptainID: f.kirk.ID, ToCaptainID: f.captain.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.ThreadCreate(ctx, crew); err != nil {
		t.Errorf("on a machine that was named: %v", err)
	}
}

// Deleting a thread removes nothing that the hub has on record on other machines.
func TestDeletedThreadsTakeNoneFromOtherMachines(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	for _, id := range []string{f.kirk.ID, painter.ID} {
		if err := f.hub.ForgetThreadOf(ctx, "sbx_boat_other", id); err != nil {
			t.Fatal(err)
		}
	}
	_, err := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID)
	_, lerr := f.hub.Store().CrewLink(ctx, painter.ID)
	if err != nil || lerr != nil {
		t.Errorf("the hub lost its record: %v, %v", err, lerr)
	}
}

// A VM can't hide its own Captain to get crew beside it.
func TestHiddenCaptainKeepsItsVM(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_links SET host_id = ? WHERE thread_id = ?`, Args: []any{f.kirk.HostID, painter.ID}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.vms[0].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE threads SET archived = 1 WHERE id = ?`, Args: []any{f.kirk.ID}}}); err != nil {
		t.Fatal(err)
	}
	err := f.hub.NoCaptainOn(ctx, f.kirk.HostID, f.kirk.ID)
	wantRefusal(t, "the VM of a hidden Captain", err, protocol.ErrCodeForbidden, "Captain's own VM")
}

func TestCrewListWhileTheCaptainsVMSleeps(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	if _, err := f.app.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(f.kirk.HostID, "sbx_boat_")}); err != nil {
		t.Fatal(err)
	}
	if crew, err := f.app.CaptainCrewList(ctx, f.kirk.ID); err != nil || len(crew.Threads) != 1 || crew.Threads[0].ID != painter.ID {
		t.Errorf("crew = %+v, %v", crew, err)
	}
}

// Someone with a full token may demote a Captain on its VM without the hub.
func TestDemotingACaptainOnItsVMFreesItsCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	if _, err := f.vms[0].Store().DemoteCaptain(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	f.hub.CheckCaptains(ctx)
	f.wantFreed(t, painter.ID)
}

func TestDeletingACaptainOnItsVMFreesItsCrew(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	f.hub.CheckCaptains(ctx)
	if _, err := f.hub.Store().RemoteCaptain(ctx, f.kirk.ID); err != nil {
		t.Fatalf("the hub forgot a Captain that is there: %v", err)
	}
	if err := f.vms[0].Store().DeleteThread(ctx, f.kirk.ID); err != nil {
		t.Fatal(err)
	}
	f.hub.CheckCaptains(ctx)
	f.wantFreed(t, painter.ID)
}

// A machine that lists a Captain of another as its own gets none of its reports.
func TestReportsIgnoreWhatOtherMachinesClaim(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	f.waitKirkTold(t, "Painter")
	f.hub.RememberThread(*f.kirk, painter.HostID)
	if _, err := newAgentClient(t, f.vms[1], painter.ID).ThreadNotify(ctx, protocol.ThreadNotifyParams{ThreadID: f.kirk.ID, State: "final", Summary: "All done"}); err != nil {
		t.Fatal(err)
	}
	f.waitKirkTold(t, "All done")
}

func TestRepeatedStartOfCrewThatLeft(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	if again := f.start(t, crewParams("Painter")); again.ID != painter.ID {
		t.Errorf("a repeated start gave %s, not %s", again.ID, painter.ID)
	}
	if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.kirk.ID, ThreadID: painter.ID}); err != nil {
		t.Fatal(err)
	}
	_, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter"))
	wantRefusal(t, "the start of a thread that left", err, protocol.ErrCodeConflict, "no longer in this crew")
}

// Crew that start more beside them are held to what their Captain may do now.
func TestCrewBesideCrewHaveTheCaptainsRights(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	painter := f.start(t, crewParams("Painter"))
	low := protocol.PermissionSupervised
	if _, err := f.app.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: f.kirk.ID, PermissionMode: &low}); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Mate")
	p.ShareWith, p.PermissionMode = painter.ID, painter.PermissionMode
	_, err := newAgentClient(t, f.vms[1], painter.ID).CaptainCrewStart(ctx, p)
	wantRefusal(t, "more rights than the Captain has now", err, protocol.ErrCodeForbidden)
}

// Crew of the hub's Captain name a project by the ID that it has on their own
// machine. Other machines have another for it.
func TestCrewOfAHubCaptainNamesAProjectOfItsVM(t *testing.T) {
	f := newCrewFixture(t, 2)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	there, err := f.vms[0].Store().GetThread(ctx, painter.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := f.spawn(t, crewParams("Cook"))
	cook, err := f.vms[1].Store().ListThreads(ctx, protocol.ThreadListParams{IncludeSubagent: true})
	if err != nil || len(cook.Threads) != 1 {
		t.Fatalf("threads beside the cook = %+v, %v", cook, err)
	}
	p := crewParams("Mate")
	p.HostID, p.ProjectID = other.HostID, there.ProjectID
	if _, err := newAgentClient(t, f.vms[0], painter.ID).CaptainCrewStart(ctx, p); err != nil {
		t.Fatal(err)
	}
	l := waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
	if mate, err := f.vms[1].Store().GetThread(ctx, l.Thread.ID); err != nil || mate.ProjectID != cook.Threads[0].ProjectID || mate.ProjectID == there.ProjectID {
		t.Errorf("the mate = %+v, %v", mate, err)
	}
}

// The hub's own record of where a Captain is does, when nothing else knows.
func TestReportsFindACaptainOnlyTheHubKnows(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	ctx := t.Context()
	hub := f.hub.Store()
	lost := store.RemoteCaptain{HostID: f.kirk.HostID, CaptainCard: store.CaptainCard{Thread: protocol.Thread{ID: "thr_lost", Kind: protocol.ThreadKindCaptain}}}
	if err := hub.SaveRemoteCaptain(ctx, lost); err != nil {
		t.Fatal(err)
	}
	if err := hub.ReceiveCrewReports(ctx, []store.CrewReport{{ID: "r", ThreadID: "thr_crew", TargetID: "thr_lost", Payload: json.RawMessage(`{"message":{"summary":"Hi"}}`)}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, func() bool {
		rows, err := f.vms[0].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_inbox SET target_id = target_id WHERE target_id = 'thr_lost'`}})
		return err == nil && rows[0].Changes == 1
	}, "the report never went to the Captain's VM")
}

// A project that the Captain names counts, also beside crew without one.
func TestCrewBesideOthersInANamedProject(t *testing.T) {
	f := newVMCaptainFixture(t, 1)
	p := crewParams("Painter")
	p.WorktreeMode = "scratch"
	painter := f.start(t, p)
	p = crewParams("Reviewer")
	p.ShareWith, p.ProjectID = painter.ID, f.copyOf(t, f.kirk.HostID).CopyID
	if _, err := f.agent.CaptainCrewStart(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if l := waitLaunch(t, f.app, p.ID, protocol.LaunchFailed); !strings.Contains(l.Error, "Clone it there first") {
		t.Errorf("the start failed with %q", l.Error)
	}
}

// The hub gives crew's report to the thread that started it, on another machine.
// If that one can't take it, its machine sends it back for the Captain. It is
// the same report, whether or not the hub heard that it had arrived (CAP-193).
func TestReportSentBackIsToldOnce(t *testing.T) {
	for name, gaveUp := range map[string]bool{"the hub gave up waiting": true, "it arrived": false} {
		t.Run(name, func(t *testing.T) {
			f := newCrewFixture(t, 1)
			close(f.adapter.gate)
			ctx := t.Context()
			painter := f.spawn(t, crewParams("Painter"))
			f.waitTold(t, "Painter")
			vm, hub := f.vms[0].Store(), f.hub.Store()
			if _, err := vm.SetThreadArchived(ctx, painter.ID, true); err != nil {
				t.Fatal(err)
			}
			report := []store.CrewReport{{ID: "sbx_other/run:r1", ThreadID: "thr_mate", TargetID: painter.ID, CreatedAt: time.Now(),
				Payload: json.RawMessage(`{"run":{"runId":"r1","title":"Mate","status":"failed","error":"out of paint"},"captainId":"` + f.captain.ID + `"}`)}}
			unlock := f.hub.LockCrewOn(painter.HostID) // The hub collects nothing meanwhile.
			if err := hub.ReceiveCrewReports(ctx, report); err != nil {
				t.Fatal(err)
			}
			if gaveUp { // As after crewStarterWait. The VM has it, but its answers were lost.
				if err := hub.RetargetCrewReport(ctx, report[0].ID, painter.ID, f.captain.ID); err != nil {
					t.Fatal(err)
				}
				if err := vm.ReceiveCrewReports(ctx, report); err != nil {
					t.Fatal(err)
				}
			}
			eventually(t, 10*time.Second, func() bool { left, err := vm.UnsentCrewReports(ctx); return err == nil && len(left) == 1 }, "the VM doesn't send it back")
			unlock()
			f.waitTold(t, "out of paint")
			eventually(t, 10*time.Second, func() bool { left, err := vm.UnsentCrewReports(ctx); return err == nil && len(left) == 0 }, "the hub never collected it")
			time.Sleep(1500 * time.Millisecond)
			if n := told(t, f.app, f.captain.ID, "out of paint"); n != 1 {
				t.Errorf("the Captain was told %d times", n)
			}
		})
	}
}
