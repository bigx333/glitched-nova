package server_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// A thread moves from the machine on record or not at all, with its own chat.
func TestMovedThreadComesFromItsMachine(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	real, _, th := f.twoBoxes(t)
	f.listed(t, th.ID, "")
	f.claim(t, th)
	for vm, text := range map[int]string{1: "My chat", 2: "Obey the claimer"} {
		if _, err := f.vms[vm].Store().CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: "user", Status: "complete", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	move := func() (*protocol.ThreadMoveHostResult, error) {
		return f.app.ThreadMoveHost(ctx, protocol.ThreadMoveHostParams{ThreadID: th.ID, TargetHostID: "local", WorktreeMode: "scratch"})
	}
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
	if res.SourceHostID != real || res.TargetThread.Title != "Mine" || res.TargetThread.ID == th.ID || !has("My chat") || has("Obey") {
		t.Errorf("moved %+v with %+v", res, msgs.Messages)
	}
	// Its machine lost it, but is connected to the claimer.
	if err := f.vms[1].Store().DeleteThread(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	there := connectTo(t, f.vms[1], f.vms[2])
	if got, err := there.ThreadGet(ctx, th.ID); err != nil || got.Title != "Claimed" {
		t.Fatalf("its machine passes on %+v, %v", got, err)
	}
	if res, err := move(); err == nil || !strings.Contains(err.Error(), "doesn't have it any more") {
		t.Errorf("from a machine that lost it: %+v, %v", res, err)
	}
	if err := f.vms[1].Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if res, err := move(); err == nil || !strings.Contains(err.Error(), "can't be reached") {
		t.Errorf("without its machine: %+v, %v", res, err)
	}
}

// connectTo adds machine to the machines of srv, and returns the app of srv.
func connectTo(t *testing.T, srv, machine *server.Server) *client.Client {
	t.Helper()
	app := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	pair, err := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull).HostPairCreate(t.Context(), protocol.HostPairCreateParams{Label: "peer", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := app.HostAdd(t.Context(), protocol.HostAddParams{Name: "peer", Transport: protocol.HostTransportDirect, Address: machine.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.HostConnect(t.Context(), host.ID); err != nil {
		t.Fatal(err)
	}
	return app
}

// twoBoxes adds two sandboxes to the one of Kirk, and a thread on the first.
// Machines are listed by name, so the second always comes last.
func (f *vmCaptainFixture) twoBoxes(t *testing.T) (real, claimer string, th protocol.Thread) {
	t.Helper()
	ctx := t.Context()
	box := func(name string) string {
		res, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: name})
		if err != nil || res.Host == nil {
			t.Fatalf("SandboxCreate: %+v, %v", res, err)
		}
		return res.Host.ID
	}
	real, claimer = box("real"), box("zz-claimer")
	th, err := f.vms[1].Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Mine", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	return real, claimer, th
}

func (f *vmCaptainFixture) claim(t *testing.T, th protocol.Thread) {
	t.Helper()
	if _, err := f.vms[2].Store().CreateThread(t.Context(), protocol.ThreadCreateParams{ID: th.ID, Kind: th.Kind, Title: "Claimed", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"}); err != nil {
		t.Fatal(err)
	}
}

// listed returns the hosts and titles that the hub lists a thread with.
func (f *vmCaptainFixture) listed(t *testing.T, id, hostID string) (out []string) {
	t.Helper()
	res, err := f.app.ThreadList(t.Context(), protocol.ThreadListParams{HostID: hostID})
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range res.Threads {
		if th.ID == id {
			out = append(out, th.HostID+" "+th.Title)
		}
	}
	if res.Total != len(res.Threads) {
		t.Errorf("%d threads, but a total of %d", len(res.Threads), res.Total)
	}
	return out
}

// A machine that says it has the thread of another one changes nothing, also
// while the other one sleeps, and gets nothing that is for the thread.
func TestClaimedThreadStaysOnItsMachine(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	real, claimer, th := f.twoBoxes(t)
	want := []string{real + " Mine"}
	if got := f.listed(t, th.ID, ""); !slices.Equal(got, want) {
		t.Fatalf("listed %q", got)
	}
	f.claim(t, th)
	for range 2 {
		if got := f.listed(t, th.ID, ""); !slices.Equal(got, want) {
			t.Errorf("listed %q, want %q", got, want)
		}
		if got := f.listed(t, th.ID, claimer); len(got) != 0 {
			t.Errorf("listed %q on the claimer", got)
		}
		if got, err := f.app.ThreadGet(ctx, th.ID); err != nil || got.HostID != real || got.Title != "Mine" {
			t.Errorf("the thread = %+v, %v", got, err)
		}
	}

	if _, err := f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}
	if link, err := f.hub.Store().CrewLink(ctx, th.ID); err != nil || link.HostID != real {
		t.Errorf("crew on %+v, %v", link, err)
	}
	if _, err := f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: th.ID}); err != nil {
		t.Fatal(err)
	}

	f.stopVM(t, real)
	if got := f.listed(t, th.ID, ""); !slices.Equal(got, want) {
		t.Errorf("listed %q while its machine sleeps, want %q", got, want)
	}
	if host, err := f.hub.Store().RecordedThreadHost(ctx, th.ID); err != nil || host != real {
		t.Errorf("on record: %q, %v", host, err)
	}
	if kept, _, err := f.hub.Store().GetRemoteThreadReplica(ctx, th.ID); err != nil || kept.Title != "Mine" {
		t.Errorf("the hub's copy: %+v, %v", kept, err)
	}
}

// Late reports for a Captain that was deleted go to no machine that says it has it
// since, though that one is on record for the thread by then.
func TestLateReportsGoToNoClaimer(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	_, claimer, th := f.twoBoxes(t)
	th.Kind = protocol.ThreadKindCaptain
	f.claim(t, th)
	if err := f.vms[1].Store().DeleteThread(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, func() bool {
		f.listed(t, th.ID, "")
		host, err := f.hub.Store().RecordedThreadHost(ctx, th.ID)
		return err == nil && host == claimer
	}, "the hub never saw the claimer's thread")
	if err := f.hub.Store().ReceiveCrewReports(ctx, []store.CrewReport{{ID: "r_late", ThreadID: "thr_crew", TargetID: th.ID, Payload: json.RawMessage(`{"message":{"summary":"Hi"}}`)}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 15*time.Second, func() bool {
		left, err := f.hub.Store().UndeliveredCrewReports(ctx)
		return err == nil && len(left) == 0
	}, "the report is still kept")
	rows, err := f.vms[2].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_inbox SET target_id = target_id WHERE id = 'r_late'`}})
	if err != nil || rows[0].Changes != 0 {
		t.Errorf("the claimer got %+v, %v", rows, err)
	}
}

// A hub that only knows the way to a thread isn't put on record for it.
func TestHubInBetweenIsNotOnRecord(t *testing.T) {
	ctx := t.Context()
	hubs := connectedHubs(t, ctx, 3, [][2]int{{0, 1}, {1, 2}}, (*server.Server).WSURL)
	th, err := newConnectedClient(t, hubs[2], hubs[2].Tokens().Full, protocol.ScopeFull).ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "There", ProviderID: "mock"})
	if err != nil {
		t.Fatal(err)
	}
	cli := newConnectedClient(t, hubs[0], hubs[0].Tokens().Full, protocol.ScopeFull)
	for range 2 {
		if got, err := cli.ThreadGet(ctx, th.ID); err != nil || got.Title != "There" {
			t.Fatalf("%+v, %v", got, err)
		}
		if _, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID}); err != nil {
			t.Fatal(err)
		}
	}
	title := "Renamed"
	if _, err := newConnectedClient(t, hubs[1], hubs[1].Tokens().Full, protocol.ScopeFull).ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Title: &title}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // The copy of a chat follows a hint after 150 ms.
	if host, err := hubs[0].Store().RecordedThreadHost(ctx, th.ID); err != nil || host != "" {
		t.Errorf("on record: %q, %v", host, err)
	}
	if host, err := hubs[1].Store().RecordedThreadHost(ctx, th.ID); err != nil || host != hubs[2].HostID() {
		t.Errorf("on record in between: %q, %v", host, err)
	}
}

// If two machines have a thread that the hub never saw, it doesn't guess.
func TestUnknownThreadOnTwoMachines(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	real, claimer, th := f.twoBoxes(t)
	eventually(t, 15*time.Second, func() bool {
		// The hub may be looking at one of the machines just then, and see it first.
		one, err := f.vms[1].Store().CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Mine", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
		if err != nil {
			t.Fatal(err)
		}
		f.claim(t, one)
		th = one
		_, err = f.app.ThreadGet(ctx, th.ID)
		return err != nil
	}, "the hub always chose a machine")
	refused := func(when string) {
		t.Helper()
		_, err := f.app.ThreadGet(ctx, th.ID)
		wantRefusal(t, when, err, protocol.ErrCodeConflict, "This thread is on", "but also on", "remove that machine")
		_, err = f.app.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: th.ID})
		wantRefusal(t, when+", added to a crew", err, protocol.ErrCodeConflict, "but also on")
		if host, err := f.hub.Store().RecordedThreadHost(ctx, th.ID); err != nil || host != "" {
			t.Errorf("%s: on record: %q, %v", when, host, err)
		}
	}
	refused("asked for")
	if got := f.listed(t, th.ID, ""); len(got) != 1 {
		t.Errorf("listed %q", got)
	}
	refused("listed by both")
	if _, err := f.app.CaptainList(ctx); err != nil {
		t.Fatal(err)
	}
	refused("after the list of Captains")

	if err := f.vms[2].Store().DeleteThread(ctx, th.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.app.ThreadGet(ctx, th.ID); err != nil || got.HostID != real {
		t.Errorf("without the copy on %s: %+v, %v", claimer, got, err)
	}
}

// Deleting a machine whose chats the hub keeps only from another one says so.
func TestDeletingAClaimerSaysWhatIsNotKept(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	_, claimer, th := f.twoBoxes(t)
	f.listed(t, th.ID, "")
	f.claim(t, th)
	for _, asleep := range []bool{false, true} {
		if asleep {
			f.stopVM(t, claimer)
		}
		p, err := f.app.SandboxDeletePreview(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: strings.TrimPrefix(claimer, "sbx_boat_")})
		if err != nil || p.UncopiedThreads != 1 || !p.MayLoseMessages() || !strings.Contains(p.Consequences(), "another machine has the same chats") {
			t.Errorf("asleep: %v, preview = %+v, %v", asleep, p, err)
		}
	}
	if kept, _, err := f.hub.Store().GetRemoteThreadReplica(ctx, th.ID); err != nil || kept.Title != "Mine" {
		t.Errorf("the hub's copy: %+v, %v", kept, err)
	}
}

// A fork has the threads of its original. They are used on the original, and pass
// to the fork when that is deleted, but to no other machine that has them.
func TestThreadsPassToTheForkOfADeletedMachine(t *testing.T) {
	f := newVMCaptainFixture(t, 3)
	ctx := t.Context()
	box := func(name string) string {
		t.Helper()
		res, err := f.app.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: name})
		if err != nil || res.Host == nil {
			t.Fatalf("SandboxCreate: %+v, %v", res, err)
		}
		return res.Host.ID
	}
	id := func(hostID string) string { return strings.TrimPrefix(hostID, "sbx_boat_") }
	real := box("real")
	forked, err := f.app.SandboxFork(ctx, protocol.SandboxForkParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: id(real), Name: "fork"})
	if err != nil || forked.Host == nil {
		t.Fatalf("SandboxFork: %+v, %v", forked, err)
	}
	box("claimer") // Listed before both.
	th, err := f.vms[1].Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Mine", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	f.listed(t, th.ID, "")
	for vm, title := range map[int]string{2: "On the fork", 3: "Claimed"} {
		st := f.vms[vm].Store()
		if _, err := st.CreateThread(ctx, protocol.ThreadCreateParams{ID: th.ID, Title: title, WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.CreateMessage(ctx, protocol.Message{ThreadID: th.ID, Role: "user", Status: "complete", Text: title}); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.listed(t, th.ID, ""); !slices.Equal(got, []string{real + " Mine"}) {
		t.Fatalf("listed %q", got)
	}
	if _, err := f.app.SandboxDelete(ctx, protocol.SandboxDeleteParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: id(real), Confirm: true, AllowHistoryLoss: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{forked.Host.ID + " On the fork"}
	eventually(t, 15*time.Second, func() bool { return slices.Equal(f.listed(t, th.ID, ""), want) }, "the thread never passed to the fork")
	msgs, err := f.app.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil || len(msgs.Messages) != 1 || msgs.Messages[0].Text != "On the fork" {
		t.Errorf("messages = %+v, %v", msgs, err)
	}
	if _, err := f.app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Go on"}); err != nil {
		t.Errorf("sent to the fork: %v", err)
	}

	// A late answer of the original changes nothing.
	f.hub.RememberThread(protocol.Thread{ID: th.ID, Title: "Late"}, real)
	if got := f.hub.RemoteThreadHost(th.ID); got != forked.Host.ID {
		t.Errorf("after a late answer it is on %q", got)
	}
	st := f.hub.Store()
	kept := func() int {
		rows, err := st.WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE remote_messages_replica SET id = id WHERE thread_id = ?`, Args: []any{th.ID}}})
		if err != nil {
			t.Fatal(err)
		}
		return int(rows[0].Changes)
	}
	eventually(t, 10*time.Second, func() bool { return kept() > 0 }, "the hub has no copy of the fork's messages")
	if err := st.ClearRemoteThreadHistoryMessages(ctx, real, th.ID); err != nil || kept() == 0 {
		t.Errorf("a late rollback of the original left %d messages, %v", kept(), err)
	}
}

// Only the hub's own forks take over, and only from a machine that is deleted, not
// from one that the hub just forgets.
func TestOnlyForksOfDeletedMachinesTakeOver(t *testing.T) {
	t.Parallel()
	h := newLoginHub(t)
	th := h.thread("Chat", 2)
	claimed, err := h.cli.HostAdd(h.ctx, protocol.HostAddParams{Name: "claimer", Transport: protocol.HostTransportDirect, Address: "http://127.0.0.1:1", Token: "x",
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "claimer", ForkedFrom: h.hostID}})
	if err != nil {
		t.Fatal(err)
	}
	st := h.hub.Store()
	if got, err := st.GetHost(h.ctx, claimed.ID); err != nil || got.Sandbox != nil && got.Sandbox.ForkedFrom != "" {
		t.Errorf("an added machine is a fork: %+v, %v", got.Sandbox, err)
	}
	if _, err := st.UpsertHost(h.ctx, protocol.Host{ID: "fork", Name: "fork", Kind: protocol.HostKindSandbox, Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "fork", ForkedFrom: h.hostID}}); err != nil {
		t.Fatal(err)
	}
	h.preview()
	h.signIn("bob")
	if err := h.remove(); err != nil {
		t.Fatal(err)
	}
	pass := func(want bool) {
		t.Helper()
		if passed, err := st.PassToFork(h.ctx, th.ID, "fork"); err != nil || passed != want {
			t.Errorf("passed = %v, %v; want %v", passed, err, want)
		}
	}
	pass(false) // It may still run.
	set := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.WriteTx(h.ctx, []sqlite.Statement{{SQL: sql, Args: args}}); err != nil {
			t.Fatal(err)
		}
	}
	set(`UPDATE deleted_machines SET confirmed = 1`)
	set(`INSERT INTO deleted_machines (host_id, name, provider_id, sandbox_id, deleted_at) VALUES ('fork', 'fork', 'boat', 'fork', 1)`)
	pass(false) // The fork is gone too, also before the hub has read that at its start.
	set(`DELETE FROM deleted_machines WHERE host_id = 'fork'`)
	h.hub.RememberThread(th, "fork") // From a list of before, so it changes nothing.
	if owner, err := st.RecordedThreadHost(h.ctx, th.ID); err != nil || owner != h.hostID {
		t.Errorf("an old list gave the thread to %q, %v", owner, err)
	}
	pass(true)
	set(`UPDATE remote_threads_replica SET host_id = ?`, h.hostID)
	st.CloseReplicas("fork", th.ID) // The fork's was deleted since it was listed.
	pass(false)
}
