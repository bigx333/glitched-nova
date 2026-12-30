package server_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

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

// Late reports for a Captain that is no longer on record go to no machine that
// only says it has it.
func TestLateReportsGoToNoClaimer(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	real, _, th := f.twoBoxes(t)
	f.listed(t, th.ID, "")
	f.claim(t, th)
	unseen := protocol.Thread{ID: "thr_unseen"}
	f.claim(t, unseen)
	var reports []store.CrewReport
	for _, id := range []string{th.ID, unseen.ID} {
		reports = append(reports, store.CrewReport{ID: "r_" + id, ThreadID: "thr_crew", TargetID: id, Payload: json.RawMessage(`{"message":{"summary":"Hi"}}`)})
	}
	if err := f.hub.Store().ReceiveCrewReports(ctx, reports); err != nil {
		t.Fatal(err)
	}
	got := func(vm int) int64 {
		rows, err := f.vms[vm].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `UPDATE crew_inbox SET target_id = target_id WHERE id LIKE 'r_thr_%'`}})
		if err != nil {
			t.Fatal(err)
		}
		return rows[0].Changes
	}
	eventually(t, 15*time.Second, func() bool { return got(1) == 1 }, "the report never went to "+real)
	eventually(t, 15*time.Second, func() bool {
		left, err := f.hub.Store().UndeliveredCrewReports(ctx)
		return err == nil && len(left) == 0
	}, "the report for the unknown Captain is still kept")
	if n := got(2); n != 0 {
		t.Errorf("the claimer got %d reports", n)
	}
}

// If two machines have a thread that the hub never saw, it doesn't guess.
func TestUnknownThreadOnTwoMachines(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	real, claimer, th := f.twoBoxes(t)
	eventually(t, 15*time.Second, func() bool {
		// The hub may be looking at one of the machines just then, and see it first.
		one, err := f.vms[1].Store().CreateThread(ctx, protocol.ThreadCreateParams{Title: "Mine", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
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
