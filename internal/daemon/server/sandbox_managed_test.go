package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/cliupdate"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// Put a running machine in the account without asking Nova to make it.
func listedBoat(t *testing.T, url string, peer *server.Server) (*server.Server, *client.Client, *gatedBoat, protocol.SandboxInstance) {
	t.Helper()
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "listed")
	boat := &gatedBoat{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, peer)}
	boat.sandboxes["other"] = protocol.SandboxInstance{
		ID: "other", ProviderID: boat.ID(), State: sandbox.StateRunning, HTTPURL: url,
	}
	hub := startGitEnvServer(t, server.Config{
		DataDir: dir, Sandboxes: sandbox.NewRegistry(creds, boat), NovadBinaryPath: stubNovadBinary(t),
		SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	sb := refreshBoat(t, cli)
	if peer != nil {
		// The test peer already runs novad and accepts this login.
		if _, err := hub.Store().ChangeHost(t.Context(), sb.HostID, func(h *protocol.Host) (func() error, error) {
			h.WSURL = peer.WSURL()
			h.ExtraHeaders = map[string]string{"X-Nova-Token": peer.Tokens().Full}
			return nil, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return hub, cli, boat, sb
}

func refreshBoat(t *testing.T, cli *client.Client) protocol.SandboxInstance {
	t.Helper()
	list, err := cli.SandboxList(t.Context(), protocol.SandboxListParams{ProviderID: protocol.SandboxProviderBoat, Refresh: true})
	if err != nil || len(list.Sandboxes) != 1 || list.Sandboxes[0].HostID == "" {
		t.Fatalf("listed sandboxes: %+v, %v", list, err)
	}
	return list.Sandboxes[0]
}

func TestListedBoatIsLeftAlone(t *testing.T) {
	for _, pass := range []string{"auto-sleep off", "longer idle time", "idle stop", "old novad", "meet", "restart"} {
		t.Run(pass, func(t *testing.T) {
			ctx := t.Context()
			var probes atomic.Int32
			// Even an idle novad that answers doesn't belong to the hub.
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				probes.Add(1)
				_ = json.NewEncoder(w).Encode(protocol.HealthStatus{Ready: true, HostID: "other"})
			}))
			defer peer.Close()
			hub, cli, boat, _ := listedBoat(t, peer.URL, nil)
			now := time.Now().Add(time.Hour)
			switch pass {
			case "auto-sleep off", "longer idle time":
				patch := json.RawMessage(`{"sandboxAutoSleepMinutes":0}`)
				if pass == "longer idle time" {
					patch = json.RawMessage(`{"sandboxAutoSleepMinutes":15}`)
				}
				if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: patch}); err != nil {
					t.Fatal(err)
				}
				hub.RenewBoatsForTest(ctx, now)
			case "idle stop":
				hub.ReapIdleSandboxesOnceForTest(ctx, now)
			case "old novad":
				hub.FindOldNovadsForTest(ctx)
			case "meet":
				hub.MeetSandboxesForTest(ctx)
			case "restart":
				hub.RestartDeadNovadsForTest(ctx, time.Now)
			}
			if probes.Load()+boat.keepAlives.Load()+boat.stopCalls.Load()+boat.execCalls.Load() != 0 {
				t.Errorf("probes %d, renewals %d, stops %d, commands %d", probes.Load(), boat.keepAlives.Load(), boat.stopCalls.Load(), boat.execCalls.Load())
			}
		})
	}
}

func TestListedBoatFirstUse(t *testing.T) {
	for _, use := range []string{"connect", "thread", "start", "command", "snapshot", "label", "delete"} {
		t.Run(use, func(t *testing.T) {
			ctx := t.Context()
			peer := startTestSandbox(t)
			hub, cli, boat, sb := listedBoat(t, peer.URL(), peer)
			p := protocol.SandboxActionParams{ProviderID: boat.ID(), SandboxID: sb.ID}
			check := func(want bool) {
				t.Helper()
				refreshBoat(t, cli)
				h, err := hub.Store().GetHost(ctx, sb.HostID)
				if err != nil || h.Sandbox == nil || h.Sandbox.Managed != want {
					t.Fatalf("want managed %v, got %+v, %v", want, h.Sandbox, err)
				}
			}
			check(false)
			switch use {
			case "connect":
				if _, err := cli.HostConnect(ctx, sb.HostID); err != nil {
					t.Fatal(err)
				}
			case "thread":
				if _, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: sb.HostID, WorktreeMode: "scratch", Title: "first"}); err != nil {
					t.Fatal(err)
				}
			case "start":
				if _, err := cli.SandboxStop(ctx, p); err != nil {
					t.Fatal(err)
				}
				check(false)
				boat.starting = make(chan struct{}, 1)
				boat.finish = make(chan error, 1)
				boat.finish <- nil
				if _, err := cli.SandboxStart(ctx, p); err != nil {
					t.Fatal(err)
				}
			case "command":
				if _, err := cli.SandboxExec(ctx, protocol.SandboxExecParams{HostID: sb.HostID, Command: "pwd"}); err != nil {
					t.Fatal(err)
				}
			case "snapshot":
				if _, err := cli.SandboxSnapshotCreate(ctx, protocol.SandboxSnapshotCreateParams{HostID: sb.HostID, Name: "copy"}); err != nil {
					t.Fatal(err)
				}
			case "label":
				setLabel := func(label string) {
					boat.mu.Lock()
					defer boat.mu.Unlock()
					other := boat.sandboxes[sb.ID]
					other.Labels = map[string]string{sandbox.LabelManaged: label}
					boat.sandboxes[sb.ID] = other
				}
				setLabel("false")
				check(false)
				setLabel("true")
				check(true)
				setLabel("")
			case "delete":
				if _, err := cli.SandboxDeletePreview(ctx, p); err != nil {
					t.Fatal(err)
				}
				check(false)
				if _, err := cli.SandboxDelete(ctx, protocol.SandboxDeleteParams{ProviderID: boat.ID(), SandboxID: sb.ID, Confirm: true, AllowHistoryLoss: true}); err != nil || boat.deleteCalls.Load() != 1 {
					t.Fatalf("delete: %v, calls %d", err, boat.deleteCalls.Load())
				}
				return
			}
			check(true)
		})
	}
}

func TestPreviouslyUsedBoatsStayManaged(t *testing.T) {
	h := newSandboxHub(t, protocol.SandboxProviderBoat, false)
	for _, evidence := range []string{"listed", "cached", "replica", "label", "fork", "idle"} {
		sb, err := h.adapter.Create(h.ctx, nil, protocol.SandboxCreateParams{Name: evidence})
		if err != nil {
			t.Fatal(err)
		}
		sb.HostID = evidence
		meta := &protocol.HostSandboxMeta{ProviderID: sb.ProviderID, SandboxID: sb.ID, SandboxState: sb.State}
		host := protocol.Host{ID: sb.HostID, Name: evidence, Kind: protocol.HostKindSandbox, Enabled: true, Sandbox: meta}
		switch evidence {
		case "listed":
			now := time.Now()
			host.LastSeenAt = &now // A passive connection for a delete preview.
		case "cached":
			meta.CachedThreads = []protocol.Thread{{ID: "asleep"}}
			meta.SandboxState, sb.State = sandbox.StateStopped, sandbox.StateStopped
		case "label":
			sb.Labels = map[string]string{sandbox.LabelManaged: "true"}
		case "fork":
			meta.ForkedFrom = h.hostID
		case "idle":
			meta.AutoStopIdleExplicit, meta.AutoStopIdleMs = true, 60_000
		}
		if _, err := h.hub.Store().UpsertSandbox(h.ctx, sb); err != nil {
			t.Fatal(err)
		}
		if _, err := h.hub.Store().UpsertHost(h.ctx, host); err != nil {
			t.Fatal(err)
		}
		if evidence == "replica" {
			if err := h.hub.Store().UpsertRemoteThreadReplicaMeta(h.ctx, sb.HostID, protocol.Thread{ID: "chat"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.restart()
	for _, id := range []string{h.hostID, "listed", "cached", "replica", "label", "fork", "idle"} {
		got, err := h.hub.Store().GetHost(h.ctx, id)
		if err != nil || got.Sandbox == nil || got.Sandbox.Managed != (id != "listed") {
			t.Errorf("%s after restart: %+v, %v", id, got.Sandbox, err)
		}
	}
}

// A passive read, such as the delete preview, can have left a peer online.
// Only after Connect should the default update check include this sandbox.
func TestListedBoatUpdateCheck(t *testing.T) {
	ctx := t.Context()
	peer := startTestServer(t, &fakeCLIAdapter{id: "codex", available: true, binaryPath: stubNovadBinary(t), version: "1.2.3"})
	peer.SetCLIChecker(cliupdate.NewChecker(&fakeCLILookup{}, ""))
	hub, cli, _, sb := listedBoat(t, peer.URL(), peer)
	if _, err := hub.Hosts().NoWakePeerClient(ctx, sb.HostID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{0, 1} {
		if want == 1 {
			if _, err := cli.HostConnect(ctx, sb.HostID); err != nil {
				t.Fatal(err)
			}
		}
		res, err := cli.CheckCLIUpdates(ctx, protocol.ProviderCheckUpdatesParams{})
		if err != nil || len(res.Updates) != want {
			t.Fatalf("want %d updates, got %+v, %v", want, res, err)
		}
	}
}
