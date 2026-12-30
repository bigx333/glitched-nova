package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The apps ask all machines for a Captain's archived crew. That wakes no VM, and a
// machine that doesn't answer neither empties the list nor holds it up for long.
func TestArchivedCrewElsewhereIsListedAndDeleted(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 1)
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
	builder, painter := f.spawn(t, p), f.spawn(t, crewParams("Painter"))
	for _, id := range []string{builder.ID, painter.ID} {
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
			if th.Archived && th.CaptainID == f.captain.ID {
				got = append(got, th.ID)
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s the archived crew are %v, want %v", when, got, want)
		}
	}
	archived("while the machine answers", builder.ID, painter.ID)

	link.hold.Lock()
	began := time.Now()
	archived("without an answer", builder.ID, painter.ID)
	took := time.Since(began)
	link.hold.Unlock()
	if took > 10*time.Second { // The app gives up after 15.
		t.Errorf("a machine that doesn't answer held the list up for %v", took)
	}
	if !asleep() {
		t.Error("listing archived crew woke their VM")
	}

	del := protocol.ThreadDeleteParams{ID: painter.ID}
	wantRefusal(t, "deleting it with its VM", f.app.Call(ctx, protocol.MethodThreadDelete, del, nil), protocol.ErrCodeConflict, "would also delete the sandbox")
	del.DeleteSandbox, del.AllowHistoryLoss = true, true
	wantOK(t, "deleting it as the user confirms", f.app.Call(ctx, protocol.MethodThreadDelete, del, nil))
	archived("after deleting one", builder.ID)
	if left, err := f.adapter.List(ctx, nil); err != nil || len(left) != 0 {
		t.Errorf("VMs left: %+v, %v", left, err)
	}
}
