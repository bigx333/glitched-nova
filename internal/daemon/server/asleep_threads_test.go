package server_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// A Boat machine can go to sleep by itself, before the hub hears that the work
// on it ended.
func TestNobodyWorksOnAMachineThatSleeps(t *testing.T) {
	agent := provider.NewMockAdapter(provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	f := newCrewFixture(t, 1, agent)
	close(f.adapter.gate)
	ctx := t.Context()
	painter := f.spawn(t, crewParams("Painter"))
	lists := func() map[string]protocol.Thread {
		out := map[string]protocol.Thread{}
		find := func(name string, all []protocol.Thread, err error) {
			i := slices.IndexFunc(all, func(th protocol.Thread) bool { return th.ID == painter.ID })
			if err != nil || i < 0 {
				t.Fatalf("%s: no painter in %+v, %v", name, all, err)
			}
			out[name] = all[i]
		}
		crew, err := f.app.CaptainCrewList(ctx, f.captain.ID)
		find("crew list", crew.Threads, err)
		all, err := f.app.ThreadList(ctx, protocol.ThreadListParams{Kind: protocol.ThreadKindSubagent, IncludeSubagent: true})
		find("subagent list", all.Threads, err)
		th, err := f.app.ThreadGet(ctx, painter.ID)
		if err != nil {
			t.Fatal(err)
		}
		out["thread"] = *th
		return out
	}
	eventually(t, 20*time.Second, func() bool { return lists()["crew list"].Status == protocol.ThreadStatusWorking }, "the painter never worked")

	id := strings.TrimPrefix(painter.HostID, "sbx_boat_")
	f.adapter.mu.Lock()
	box := f.adapter.sandboxes[id]
	box.State = sandbox.StateStopped
	f.adapter.sandboxes[id] = box
	f.adapter.mu.Unlock()
	f.hub.ReapIdleSandboxesOnceForTest(ctx, time.Now())
	if h, err := f.app.HostGet(ctx, protocol.HostGetParams{ID: painter.HostID}); err != nil || h.Status != protocol.HostStatusStopped {
		t.Fatalf("the machine is %+v, %v", h, err)
	}
	for name, th := range lists() {
		if th.AtWork() {
			t.Errorf("%s: the painter is %s with run %q on a machine that sleeps", name, th.Status, th.ActiveRunID)
		}
	}
}
