package server_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

// checkSays wants why in what was stored of a failure, and none of the addresses.
func checkSays(t *testing.T, what string, stored any, why string, addresses ...string) {
	t.Helper()
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), why) {
		t.Errorf("the %s doesn't say %q: %s", what, why, raw)
	}
	for _, address := range addresses {
		_, port, _ := strings.Cut(strings.TrimPrefix(address, "http://"), ":")
		if strings.Contains(string(raw), ":"+port) {
			t.Errorf("the %s has the address %s: %s", what, address, raw)
		}
	}
}

// The error of a failed start says why, but not how the hub reaches the machine:
// neither in the launch, nor in the news to the Captain, the thread or the crew list.
func TestAFailedStartHidesTheAddress(t *testing.T) {
	ctx := t.Context()
	limit := sandbox.BootstrapHealthTimeout
	t.Cleanup(func() { sandbox.BootstrapHealthTimeout = limit }) // After the servers of the fixture have stopped.
	sandbox.BootstrapHealthTimeout = 3 * time.Second
	f := newVMCaptainFixture(t, 1)
	address := f.adapter.edgeEndpoint(f.vms[1].URL()).HTTPURL
	f.adapter.edgesMu.Lock()
	f.adapter.edges[f.vms[1].URL()].Close()
	f.adapter.edgesMu.Unlock()
	res, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter"))
	if err != nil {
		t.Fatal(err)
	}
	launch := waitLaunch(t, f.app, "crew_Painter", protocol.LaunchFailed)
	const why = "can't be reached"
	f.waitKirkTold(t, "Painter", why)
	th, err := f.agent.ThreadGet(ctx, res.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID)
	if err != nil {
		t.Fatal(err)
	}
	items, err := f.vms[0].Store().ListTurnItems(ctx, f.kirk.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	checkSays(t, "launch", launch, why+": connection refused", address)
	checkSays(t, "thread", th, why, address)
	checkSays(t, "crew list", crew, why, address)
	checkSays(t, "chat of the Captain", items, why, address)
}

// The user's own start on a machine that is away, or that answers with an error.
func TestAFailedStartOnTheUsersMachine(t *testing.T) {
	ctx := t.Context()
	f := newCrewFixture(t, 0)
	machine := startTestServer(t)
	there := newConnectedClient(t, machine, machine.Tokens().Full, protocol.ScopeFull)
	pair, err := there.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})
	if err != nil {
		t.Fatal(err)
	}
	host, err := f.app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: machine.URL(), PairCode: pair.Code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	start := func(id string) protocol.Launch {
		t.Helper()
		startLaunch(t, f.app, protocol.LaunchStartParams{ID: id, Title: id, Thread: &protocol.ThreadCreateParams{HostID: host.ID, WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-model"}})
		return waitLaunch(t, f.app, id, protocol.LaunchFailed)
	}
	const own = "no such table: main.http://10.1.2.3:4000/x"
	if _, err := machine.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER fail BEFORE INSERT ON threads BEGIN INSERT INTO "http://10.1.2.3:4000/x" VALUES (1); END`}}); err != nil {
		t.Fatal(err)
	}
	checkSays(t, "launch that the machine refuses", start("refused").Error, own)

	other := startTestServer(t)
	if _, err := f.app.HostDisconnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	move := func(from, to string) {
		t.Helper()
		sql := `UPDATE hosts SET address = replace(address, ?1, ?2), http_url = replace(http_url, ?1, ?2), ws_url = replace(ws_url, ?1, ?2) WHERE id = ?3`
		if _, err := f.hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: sql, Args: []any{strings.TrimPrefix(from, "http://"), strings.TrimPrefix(to, "http://"), host.ID}}}); err != nil {
			t.Fatal(err)
		}
	}
	move(machine.URL(), other.URL())
	checkSays(t, "launch on another machine at its address", start("another").Error, "workshop answers as another machine", other.URL())
	move(other.URL(), machine.URL())

	address := machine.URL()
	if err := machine.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkSays(t, "launch without the machine", start("away"), "workshop can't be reached from the hub", address)
}
