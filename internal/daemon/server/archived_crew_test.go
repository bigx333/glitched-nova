package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// The apps ask all machines for a Captain's archived crew. That wakes no VM, and a
// machine that doesn't answer neither empties the list nor holds it up for long.
func TestArchivedCrewElsewhereIsListedAndDeleted(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 2)
	close(f.adapter.gate)
	machine, link := startTestServer(t), newSilentLink(t)
	there := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	go link.serve(strings.TrimPrefix(machine.URL(), "http://"))
	pair, err := there.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	workshop, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: "http://" + link.Addr().String(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(ctx, workshop.ID); err != nil {
		t.Fatal(err)
	}

	p := crewParams("Builder")
	p.HostID, p.WorktreeMode = workshop.ID, "scratch"
	builder, painter, tester := f.spawn(t, p), f.spawn(t, crewParams("Painter")), f.spawn(t, crewParams("Tester"))
	for _, id := range []string{builder.ID, painter.ID, tester.ID} {
		_, err := f.app.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: id, Value: true})
		wantOK(t, "archiving", err)
	}
	asleep := func() bool {
		h, err := f.hub.Store().GetHost(ctx, painter.HostID)
		return err == nil && h.Status == protocol.HostStatusStopped
	}
	if !asleep() {
		t.Fatal("the VM of archived crew doesn't sleep")
	}
	archived := func(when string, want ...string) {
		t.Helper()
		res, err := f.app.ThreadList(ctx, protocol.ThreadListParams{CaptainID: f.captain.ID, IncludeArchived: true, IncludeSubagent: true})
		wantOK(t, when, err)
		var got []string
		for _, th := range res.Threads {
			got = append(got, th.ID)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s the archived crew are %v, want %v", when, got, want)
		}
	}
	archived("while the machine answers", builder.ID, painter.ID, tester.ID)

	link.hold.Lock()
	began := time.Now()
	archived("without an answer", builder.ID, painter.ID, tester.ID)
	took := time.Since(began)
	link.hold.Unlock()
	if took > 10*time.Second { // The app gives up after 15.
		t.Errorf("a machine that doesn't answer held the list up for %v", took)
	}
	if !asleep() {
		t.Error("listing archived crew woke their VM")
	}

	if h, err := f.app.HostDisconnect(ctx, workshop.ID); err != nil || h.Status == protocol.HostStatusOnline {
		t.Fatalf("disconnecting it: %+v, %v", h, err)
	}
	archived("while the machine is away", builder.ID, painter.ID, tester.ID)
	if _, err := f.app.HostConnect(ctx, workshop.ID); err != nil {
		t.Fatal(err)
	}

	// Its VM sleeps, and so hears of it later: only the hub knows.
	_, err = f.app.CaptainCrewRemove(ctx, protocol.CaptainCrewParams{CaptainID: f.captain.ID, ThreadID: tester.ID})
	wantOK(t, "taking one out of the crew", err)
	archived("after one has left", builder.ID, painter.ID)
	seen := map[string]bool{}
	for i := range 3 {
		res, err := f.app.ThreadList(ctx, protocol.ThreadListParams{CaptainID: f.captain.ID, IncludeArchived: true, IncludeSubagent: true, Limit: 1, Offset: i})
		if err != nil || res.Total != 2 || len(res.Threads) != min(1, 2-i) {
			t.Fatalf("page %d = %+v, %v", i, res, err)
		}
		for _, th := range res.Threads {
			seen[th.ID] = true
		}
	}
	if !seen[builder.ID] || !seen[painter.ID] {
		t.Errorf("the pages have %v", seen)
	}

	captainOf := func(id string) string {
		t.Helper()
		all, err := f.app.ThreadList(ctx, protocol.ThreadListParams{IncludeArchived: true, IncludeSubagent: true})
		wantOK(t, "listing all threads", err)
		i := slices.IndexFunc(all.Threads, func(th protocol.Thread) bool { return th.ID == id })
		if i < 0 {
			t.Fatalf("%s is in no list", id)
		}
		return all.Threads[i].CaptainID
	}
	on := func(hostID string, want int) {
		t.Helper()
		res, err := f.app.ThreadList(ctx, protocol.ThreadListParams{HostID: hostID, CaptainID: f.captain.ID, IncludeArchived: true, IncludeSubagent: true})
		if err != nil || len(res.Threads) != want || res.Total != want {
			t.Errorf("the crew on %s are %+v, %v, want %d", hostID, res, err, want)
		}
	}
	if got := captainOf(painter.ID); got != f.captain.ID {
		t.Errorf("the Captain of crew is %q", got)
	}
	if got := captainOf(tester.ID); got != "" {
		t.Errorf("the thread that left still has the Captain %q", got)
	}
	on(painter.HostID, 1)
	on(tester.HostID, 0)
	on(workshop.ID, 1)

	del := protocol.ThreadDeleteParams{ID: painter.ID}
	refusal := f.app.Call(ctx, protocol.MethodThreadDelete, del, nil)
	wantRefusal(t, "deleting it with its VM", refusal, protocol.ErrCodeConflict, "would also delete the sandbox")
	del = agreedThreadDelete(t, del.ID, refusal)
	wantOK(t, "deleting it as the user confirms", f.app.Call(ctx, protocol.MethodThreadDelete, del, nil))
	archived("after deleting one", builder.ID)
	if left, err := f.adapter.List(ctx, nil); err != nil || len(left) != 1 {
		t.Errorf("VMs left: %+v, %v, want the one of who has left", left, err)
	}
	wantOK(t, "taking the last out of the crew", f.hub.Store().LeaveCrewLink(ctx, builder.ID, f.captain.ID)) // Its machine wasn't told.
	archived("after the last has left")
	on(workshop.ID, 0)
	if got := captainOf(builder.ID); got != "" {
		t.Errorf("the last that left still has the Captain %q", got)
	}
}

// A sandbox can stop just after the hub looked up which machines are online.
func TestAListWakesNoSandboxThatJustStopped(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	adapter := newMockSandboxAdapter(t, protocol.SandboxProviderDocker, startTestServer(t))
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	if err := creds.Set(protocol.SandboxProviderDocker, map[string]string{sandbox.CredAPIKey: "key"}); err != nil {
		t.Fatal(err)
	}
	hub, cli := visualHub(t, ctx, dir, sandbox.NewRegistry(creds, adapter))
	box, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderDocker, Name: "sleepy"})
	if err != nil || box.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", box, err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: box.Host.ID, WorktreeMode: "scratch", Title: "In the box", ProviderID: "mock", ModelID: "mock-model"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderDocker, SandboxID: box.Sandbox.ID, HostID: box.Host.ID}); err != nil {
		t.Fatal(err)
	}
	if err := hub.Store().UpdateHostStatus(ctx, box.Host.ID, protocol.HostStatusOnline, "", 0, nil); err != nil {
		t.Fatal(err)
	}
	before := adapter.startCalls.Load()
	res, err := cli.ThreadList(ctx, protocol.ThreadListParams{})
	if err != nil || !slices.ContainsFunc(res.Threads, func(l protocol.Thread) bool { return l.ID == th.ID }) {
		t.Errorf("the list has lost the thread: %+v, %v", res, err)
	}
	if woken := adapter.startCalls.Load() - before; woken != 0 {
		t.Errorf("a list woke the sandbox %d times", woken)
	}
}
