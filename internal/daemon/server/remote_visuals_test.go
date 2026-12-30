package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/visual"
)

// visualHub starts a hub on dir, which outlives it, so a test can restart it.
func visualHub(t *testing.T, ctx context.Context, dir string, boxes *sandbox.Registry) (*server.Server, *client.Client) {
	t.Helper()
	hub, err := server.New(server.Config{
		DataDir: dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: boxes, NovadBinaryPath: stubNovadBinary(t),
		SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	return hub, newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
}

// publishVisual publishes data as the agent of a thread on srv does, and
// records the turn item of the tool call that showed it.
func publishVisual(t *testing.T, ctx context.Context, srv *server.Server, threadID, id string, kind protocol.VisualKind, data []byte) protocol.VisualArtifact {
	t.Helper()
	var res protocol.VisualPublishResult
	if err := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent).Call(ctx, protocol.MethodVisualPublish, protocol.VisualPublishParams{
		ID: id, ThreadID: threadID, Kind: kind, Title: "Shown remotely", ContentBase64: base64.StdEncoding.EncodeToString(data),
	}, &res); err != nil {
		t.Fatalf("publish %s: %v", kind, err)
	}
	if _, err := srv.Store().UpsertTurnItem(ctx, protocol.TurnItem{
		ID: "ti_" + res.Artifact.ID, ThreadID: threadID, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone,
		ToolName: "show_image", OutputPreview: fmt.Sprintf(`{"id":"%s","version":%d}`, res.Artifact.ID, res.Artifact.Version),
	}); err != nil {
		t.Fatalf("UpsertTurnItem: %v", err)
	}
	return res.Artifact
}

func getVisual(t *testing.T, hub *server.Server, path string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, hub.URL()+path, nil)
	req.Header.Set("Authorization", "Bearer "+hub.Tokens().Full)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func wantHTTPError(t *testing.T, err error, code int, text string) {
	t.Helper()
	var httpErr *client.HubHTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != code || !strings.Contains(httpErr.Message, text) {
		t.Fatalf("got %v, want HTTP %d with %q", err, code, text)
	}
}

// waitVisualCopy waits until the hub has its own copy of a, as it is now.
func waitVisualCopy(t *testing.T, ctx context.Context, hub *server.Server, a protocol.VisualArtifact) *store.RemoteVisualRecord {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		c, err := hub.Store().GetRemoteVisual(ctx, a.ID)
		if err == nil && c.Version == a.Version && c.SHA256 == a.SHA256 {
			return c
		}
		if time.Now().After(end) {
			t.Fatalf("no copy of %s v%d: %+v %v", a.ID, a.Version, c, err)
		}
	}
}

// loseVisualCopies removes the files of the hub's copies.
func loseVisualCopies(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, "visuals")); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteVisualsLoadThroughHub(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	peer := startTestServer(t)
	// The peer sits behind an address that can go away while it keeps running.
	target, _ := url.Parse(peer.URL())
	front := httptest.NewServer(httputil.NewSingleHostReverseProxy(target))
	t.Cleanup(front.Close)

	dir := t.TempDir()
	hub, cli := visualHub(t, ctx, dir, nil)
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{
		Name: "build-box", Transport: protocol.HostTransportDirect, Address: front.URL, Token: peer.Tokens().Full,
	})
	if err != nil {
		t.Fatalf("HostAdd: %v", err)
	}
	if _, err := cli.HostConnect(ctx, host.ID); err != nil {
		t.Fatalf("HostConnect: %v", err)
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: host.ID, WorktreeMode: "scratch", Title: "On the box", ProviderID: "mock", ModelID: "mock-model"})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	sub, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableVisualArtifacts}})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Cancel()
	// Answered only once the subscription is registered.
	if _, err := cli.DaemonInfo(ctx); err != nil {
		t.Fatal(err)
	}
	waitHint := func(id string, op protocol.HintOp) {
		t.Helper()
		hctx, hcancel := context.WithTimeout(ctx, 5*time.Second)
		defer hcancel()
		for {
			var ev protocol.RealtimeEvent
			if ok, err := sub.NextContext(hctx, &ev); !ok {
				t.Fatalf("no %s hint for %s: %v", op, id, err)
			}
			if ev.Hint != nil && ev.Hint.EntityID == id && ev.Hint.Op == op && ev.Hint.Scopes.ThreadID == th.ID {
				return
			}
		}
	}

	page := []byte("<!doctype html><h1>remote page</h1>")
	widget := []byte(visual.DefaultWidgetExampleJSON())
	picture := makeTestPNGBytes(t, 24, 16)
	pages := publishVisual(t, ctx, peer, th.ID, "", protocol.VisualKindHTML, page)
	widgets := publishVisual(t, ctx, peer, th.ID, "", protocol.VisualKindWidget, widget)
	images := publishVisual(t, ctx, peer, th.ID, "", protocol.VisualKindImage, picture)
	for _, a := range []protocol.VisualArtifact{pages, widgets, images} {
		waitHint(a.ID, protocol.HintInsert)
	}

	check := func(when string, cli *client.Client, a protocol.VisualArtifact, want []byte, contentType string) {
		t.Helper()
		got, ct, err := cli.VisualDownload(ctx, a.ID, a.Version)
		if err != nil || !bytes.Equal(got, want) || ct != contentType {
			t.Fatalf("%s: %s v%d = %d bytes, %q, %v", when, a.Kind, a.Version, len(got), ct, err)
		}
	}
	checkAll := func(when string, cli *client.Client) {
		t.Helper()
		check(when, cli, pages, page, "text/html; charset=utf-8")
		check(when, cli, widgets, widget, "application/json; charset=utf-8")
		check(when, cli, images, picture, "image/png")
	}
	checkAll("just published", cli)

	// The same picture captured as an artifact finds its host by the thread in
	// its address.
	saved, err := newConnectedClient(t, peer, peer.Tokens().Agent, protocol.ScopeAgent).ArtifactSave(ctx, protocol.ArtifactSaveParams{
		ThreadID: th.ID, FileName: "picture.png", ContentBase64: base64.StdEncoding.EncodeToString(picture),
	})
	if err != nil {
		t.Fatal(err)
	}
	checkArtifact := func(when string, hub *server.Server) {
		t.Helper()
		if resp, got := getVisual(t, hub, saved.Artifact.APIURL); resp.StatusCode != http.StatusOK || !bytes.Equal(got, picture) {
			t.Fatalf("%s: artifact = HTTP %d, %d bytes", when, resp.StatusCode, len(got))
		}
	}
	checkArtifact("just published", hub)

	// The answer has the headers of a local visual, and nothing about the peer.
	for _, a := range []protocol.VisualArtifact{pages, images} {
		path := fmt.Sprintf("/api/visuals/%s?v=%d", a.ID, a.Version)
		fromHub, _ := getVisual(t, hub, path)
		fromPeer, _ := getVisual(t, peer, path)
		for _, h := range []string{"Content-Type", "Content-Length", "Content-Security-Policy", "X-Content-Type-Options", "Cache-Control"} {
			if fromHub.Header.Get(h) == "" || fromHub.Header.Get(h) != fromPeer.Header.Get(h) {
				t.Fatalf("%s %s: hub %q, peer %q", a.Kind, h, fromHub.Header.Get(h), fromPeer.Header.Get(h))
			}
		}
		if s := fmt.Sprint(fromHub.Header); strings.Contains(s, peer.Tokens().Full) || strings.Contains(s, front.URL) {
			t.Fatalf("the hub's answer exposes the peer: %s", s)
		}
	}
	// The peer's scoped token rules still hold at the hub.
	req, _ := http.NewRequest(http.MethodGet, hub.URL()+"/api/visuals/"+images.ID, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: %v %v", resp, err)
	}
	req.Header.Set("Authorization", "Bearer "+hub.Tokens().Agent)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("agent token: %v %v", resp, err)
	}

	// Metadata, and a widget's state, which goes to the peer and comes back.
	list, err := cli.VisualList(ctx, protocol.VisualListParams{ThreadID: th.ID})
	if err != nil || len(list.Visuals) != 3 {
		t.Fatalf("VisualList: %+v %v", list, err)
	}
	for _, a := range list.Visuals {
		if a.FileURL != "" {
			t.Fatalf("a path on the peer reaches the app: %q", a.FileURL)
		}
	}
	const uiState = `{"range":"7d"}`
	if res, err := cli.VisualUpdateState(ctx, protocol.VisualUpdateStateParams{ID: widgets.ID, UIStateJSON: uiState}); err != nil || !res.OK {
		t.Fatalf("VisualUpdateState: %+v %v", res, err)
	}
	waitHint(widgets.ID, protocol.HintUpdate)
	if rec, err := peer.Store().GetVisualArtifact(ctx, widgets.ID); err != nil || rec.UIStateJSON != uiState {
		t.Fatalf("state on the peer: %+v %v", rec, err)
	}
	if got, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: widgets.ID, IncludeContent: true}); err != nil ||
		got.Artifact.UIStateJSON != uiState || got.ContentBase64 != base64.StdEncoding.EncodeToString(widget) {
		t.Fatalf("VisualGet: %+v %v", got, err)
	}

	// A new version takes the old one's place.
	page = []byte("<!doctype html><h1>second</h1>")
	old := pages
	pages = publishVisual(t, ctx, peer, th.ID, pages.ID, protocol.VisualKindHTML, page)
	waitHint(pages.ID, protocol.HintUpdate)
	if pages.Version != 2 {
		t.Fatalf("version %d, want 2", pages.Version)
	}
	checkAll("updated", cli)
	for _, a := range []protocol.VisualArtifact{pages, widgets, images} {
		waitVisualCopy(t, ctx, hub, a)
	}
	checkAll("copied", cli)
	_, _, err = cli.VisualDownload(ctx, old.ID, old.Version)
	wantHTTPError(t, err, http.StatusNotFound, "visual version not found")
	_, _, err = cli.VisualDownload(ctx, "vis_image_nobody_has", 1)
	wantHTTPError(t, err, http.StatusNotFound, "visual not found")

	// A thread of the hub's own keeps its visuals, also under the same ID.
	local, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindThread, Title: "Here"})
	if err != nil {
		t.Fatal(err)
	}
	mine := publishVisual(t, ctx, hub, local.ID, "", protocol.VisualKindImage, picture)
	check("local", cli, mine, picture, "image/png")

	// After a restart a visual whose copy was lost comes from the machine.
	if _, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50}); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	loseVisualCopies(t, dir)
	hub, cli = visualHub(t, ctx, dir, nil)
	checkAll("restarted", cli)
	checkArtifact("restarted", hub)

	// Without the machine and a copy the app is told which one, and it works
	// again later.
	front.CloseClientConnections()
	front.Listener.Close()
	if _, err := cli.HostDisconnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	checkAll("away", cli)
	loseVisualCopies(t, dir)
	_, _, err = cli.VisualDownload(ctx, images.ID, images.Version)
	wantHTTPError(t, err, http.StatusServiceUnavailable, "Can't reach build-box")
	if strings.Contains(err.Error(), target.Host) || strings.Contains(err.Error(), front.Listener.Addr().String()) {
		t.Fatalf("the error has an address: %v", err)
	}
	_, err = cli.VisualUpdateState(ctx, protocol.VisualUpdateStateParams{ID: widgets.ID, UIStateJSON: uiState})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeUnavailable || !rpcErr.Retryable {
		t.Fatalf("state while the machine is away: %v", err)
	}
	addr, ws := peer.URL(), peer.WSURL()
	if _, err := cli.HostUpdate(ctx, protocol.HostUpdateParams{ID: host.ID, Address: &addr, HTTPURL: &addr, WSURL: &ws}); err != nil {
		t.Fatal(err)
	}
	checkAll("back", cli)

	// An ordinary computer can be removed although the hub has copies.
	if n, err := hub.Store().CountRemoteThreadReplicas(ctx, host.ID); err != nil || n == 0 {
		t.Fatalf("%d copies, %v; want some", n, err)
	}
	if _, err := cli.HostRemove(ctx, protocol.HostRemoveParams{ID: host.ID}); err != nil {
		t.Fatal(err)
	}
	checkAll("removed", cli)
	loseVisualCopies(t, dir)
	_, _, err = cli.VisualDownload(ctx, images.ID, images.Version)
	wantHTTPError(t, err, http.StatusServiceUnavailable, "was removed")
}

// The hub keeps visuals when their machine is destroyed, also those published
// while it wasn't connected, and drops them with their thread.
func TestRemoteVisualsSurviveTheirMachine(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	peerDir, hubDir := t.TempDir(), t.TempDir()
	peer, _ := visualHub(t, ctx, peerDir, nil)
	target, _ := url.Parse(peer.URL())
	proxy := httputil.NewSingleHostReverseProxy(target)
	var refused atomic.Int32
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/visuals/vis_flaky") && refused.Add(1) == 1 {
			http.Error(w, "busy", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)

	hub, cli := visualHub(t, ctx, hubDir, nil)
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{
		Name: "build-box", Transport: protocol.HostTransportDirect, Address: front.URL, Token: peer.Tokens().Full,
	})
	if err != nil {
		t.Fatal(err)
	}
	connect := func() {
		t.Helper()
		if _, err := cli.HostConnect(ctx, host.ID); err != nil {
			t.Fatal(err)
		}
	}
	connect()
	newThread := func(title string) protocol.Thread {
		t.Helper()
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: host.ID, WorktreeMode: "scratch", Title: title, ProviderID: "mock", ModelID: "mock-model"})
		if err != nil {
			t.Fatal(err)
		}
		return *th
	}
	kept, deleted := newThread("Kept"), newThread("Deleted")

	// Announced while connected. The first load of one fails, and is retried.
	picture := makeTestPNGBytes(t, 24, 16)
	widget := []byte(visual.DefaultWidgetExampleJSON())
	image := publishVisual(t, ctx, peer, kept.ID, "", protocol.VisualKindImage, picture)
	widgets := publishVisual(t, ctx, peer, kept.ID, "vis_flaky", protocol.VisualKindWidget, widget)
	gone := publishVisual(t, ctx, peer, deleted.ID, "", protocol.VisualKindImage, picture)
	waitVisualCopy(t, ctx, hub, image)
	waitVisualCopy(t, ctx, hub, widgets)
	file := waitVisualCopy(t, ctx, hub, gone).StoragePath
	if refused.Load() < 2 {
		t.Fatalf("vis_flaky loaded %d times, want a retry", refused.Load())
	}

	// Missed while disconnected: a new version, and a new visual.
	if _, err := cli.HostDisconnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	image = publishVisual(t, ctx, peer, kept.ID, image.ID, protocol.VisualKindImage, makeTestPNGBytes(t, 30, 20))
	page := []byte("<!doctype html><h1>missed</h1>")
	pages := publishVisual(t, ctx, peer, kept.ID, "", protocol.VisualKindHTML, page)
	connect()
	waitVisualCopy(t, ctx, hub, image)
	waitVisualCopy(t, ctx, hub, pages)

	// Deleting a thread deletes its copies.
	if _, err := cli.ThreadDelete(ctx, deleted.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Store().GetRemoteVisual(ctx, gone.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("copy of a deleted thread: %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file of a deleted thread: %v", err)
	}

	// Destroy the machine with its data.
	front.CloseClientConnections()
	front.Close()
	if err := peer.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(peerDir); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		for _, a := range []protocol.VisualArtifact{image, widgets, pages} {
			data, _, err := cli.VisualDownload(ctx, a.ID, a.Version)
			if sum := sha256.Sum256(data); err != nil || hex.EncodeToString(sum[:]) != a.SHA256 {
				t.Fatalf("%s: %s v%d: %d bytes, %v", when, a.Kind, a.Version, len(data), err)
			}
		}
		got, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: pages.ID, IncludeContent: true})
		if err != nil || got.ContentBase64 != base64.StdEncoding.EncodeToString(page) || got.Artifact.FileURL != "" {
			t.Fatalf("%s: VisualGet: %+v %v", when, got, err)
		}
		if list, err := cli.VisualList(ctx, protocol.VisualListParams{ThreadID: kept.ID}); err != nil || len(list.Visuals) != 3 {
			t.Fatalf("%s: VisualList: %+v %v", when, list, err)
		}
	}
	check("machine destroyed")
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	hub, cli = visualHub(t, ctx, hubDir, nil)
	check("hub restarted")
	if _, err := cli.HostRemove(ctx, protocol.HostRemoveParams{ID: host.ID}); err != nil {
		t.Fatal(err)
	}
	check("host removed")

	// Nobody else has the widget now, so its state is kept here.
	const uiState = `{"range":"7d"}`
	if _, err := cli.VisualUpdateState(ctx, protocol.VisualUpdateStateParams{ID: widgets.ID, UIStateJSON: uiState}); err != nil {
		t.Fatal(err)
	}
	if got, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: widgets.ID}); err != nil || got.Artifact.UIStateJSON != uiState {
		t.Fatalf("state: %+v %v", got, err)
	}
}

// A visual on a sleeping machine says so, and leaves it asleep.
func TestRemoteVisualDoesNotWakeSandbox(t *testing.T) {
	t.Parallel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderDocker} {
		t.Run(string(providerID), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			peer := startTestServer(t)
			adapter := newMockSandboxAdapter(t, providerID, peer)
			dir := t.TempDir()
			creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
			if providerID == protocol.SandboxProviderBoat {
				seedMockBoatOAuth(t, creds, "boat_visuals")
			} else if err := creds.Set(providerID, map[string]string{sandbox.CredAPIKey: "key"}); err != nil {
				t.Fatal(err)
			}
			hub, cli := visualHub(t, ctx, dir, sandbox.NewRegistry(creds, adapter))
			box, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: providerID, Name: "sleepy"})
			if err != nil || box.Host == nil {
				t.Fatalf("SandboxCreate: %+v %v", box, err)
			}
			th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: box.Host.ID, WorktreeMode: "scratch", Title: "In the box", ProviderID: "mock", ModelID: "mock-model"})
			if err != nil {
				t.Fatal(err)
			}
			picture := makeTestPNGBytes(t, 8, 8)
			art := publishVisual(t, ctx, peer, th.ID, "", protocol.VisualKindImage, picture)
			waitVisualCopy(t, ctx, hub, art)
			if got, _, err := cli.VisualDownload(ctx, art.ID, 1); err != nil || !bytes.Equal(got, picture) {
				t.Fatalf("awake: %d bytes, %v", len(got), err)
			}
			if _, err := cli.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: providerID, SandboxID: box.Sandbox.ID, HostID: box.Host.ID}); err != nil {
				t.Fatal(err)
			}
			before := adapter.startCalls.Load()
			if got, _, err := cli.VisualDownload(ctx, art.ID, 1); err != nil || !bytes.Equal(got, picture) {
				t.Fatalf("copy, asleep: %d bytes, %v", len(got), err)
			}
			loseVisualCopies(t, dir)
			_, _, err = cli.VisualDownload(ctx, art.ID, 1)
			wantHTTPError(t, err, http.StatusServiceUnavailable, "is asleep")
			for name, call := range map[string]func() error{
				"get": func() error {
					_, err := cli.VisualGet(ctx, protocol.VisualGetParams{ID: art.ID, IncludeContent: true})
					return err
				},
				"updateState": func() error {
					_, err := cli.VisualUpdateState(ctx, protocol.VisualUpdateStateParams{ID: art.ID, UIStateJSON: "{}"})
					return err
				},
			} {
				if err := call(); err == nil || !strings.Contains(err.Error(), "is asleep") {
					t.Fatalf("%s: %v", name, err)
				}
			}
			if got := adapter.startCalls.Load(); got != before {
				t.Fatalf("looking at a visual woke the machine (%d starts)", got-before)
			}
			// Once the user wakes it, the same request works.
			if _, err := cli.HostConnect(ctx, box.Host.ID); err != nil {
				t.Fatalf("wake: %v", err)
			}
			if got, _, err := cli.VisualDownload(ctx, art.ID, 1); err != nil || !bytes.Equal(got, picture) {
				t.Fatalf("woken: %d bytes, %v", len(got), err)
			}
		})
	}
}

// stoppingBoat is a Boat provider whose machines take until finish to stop.
type stoppingBoat struct {
	*mockSandboxAdapter
	stopping, finish chan struct{}
}

func (a *stoppingBoat) Stop(ctx context.Context, creds map[string]string, id string) (protocol.SandboxInstance, error) {
	close(a.stopping)
	select {
	case <-a.finish:
	case <-ctx.Done():
	}
	return a.mockSandboxAdapter.Stop(ctx, creds, id)
}

// After a restart the hub looks for a visual on the hosts whose threads mention
// it. One that is just being stopped doesn't hold up the one that has it.
func TestRemoteVisualLoadsWhileAnotherHostStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	owner, other := startTestServer(t), startTestServer(t)
	boat := &stoppingBoat{mockSandboxAdapter: newMockSandboxAdapter(t, protocol.SandboxProviderBoat, other), stopping: make(chan struct{}), finish: make(chan struct{})}
	dir := t.TempDir()
	creds := sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: dir, DisableKeychain: true, DisableEnv: true})
	seedMockBoatOAuth(t, creds, "boat_stopping")
	boxes := sandbox.NewRegistry(creds, boat)
	hub, cli := visualHub(t, ctx, dir, boxes)

	host, err := cli.HostAdd(ctx, protocol.HostAddParams{Name: "build-box", Transport: protocol.HostTransportDirect, Address: owner.URL(), Token: owner.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	box, err := cli.SandboxCreate(ctx, protocol.SandboxCreateParams{ProviderID: protocol.SandboxProviderBoat, Name: "sleepy"})
	if err != nil || box.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", box, err)
	}
	newThread := func(hostID string) string {
		t.Helper()
		th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{HostID: hostID, WorktreeMode: "scratch", Title: "Remote", ProviderID: "mock", ModelID: "mock-model"})
		if err != nil {
			t.Fatal(err)
		}
		return th.ID
	}
	published, mentions := newThread(host.ID), newThread(box.Host.ID)
	picture := makeTestPNGBytes(t, 24, 16)
	art := publishVisual(t, ctx, owner, published, "", protocol.VisualKindImage, picture)
	if _, err := other.Store().UpsertTurnItem(ctx, protocol.TurnItem{
		ID: "ti_mention", ThreadID: mentions, Kind: protocol.TurnItemMCPTool, Phase: protocol.TurnPhaseDone,
		ToolName: "thread_get", OutputPreview: `{"id":"` + art.ID + `"}`,
	}); err != nil {
		t.Fatal(err)
	}
	waitVisualCopy(t, ctx, hub, art)
	for _, id := range []string{published, mentions} {
		if _, err := cli.MessageList(ctx, protocol.MessageListParams{ThreadID: id, Limit: 50}); err != nil {
			t.Fatal(err)
		}
	}

	// Restart without the copy, as if it had not been made yet.
	if _, err := hub.Store().WriteTx(ctx, []sqlite.Statement{{SQL: `DELETE FROM remote_visuals_replica`}}); err != nil {
		t.Fatal(err)
	}
	_ = cli.Close()
	if err := hub.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	hub, cli = visualHub(t, ctx, dir, boxes)
	if found, err := hub.Store().RemoteThreadsMentioningVisual(ctx, art.ID); err != nil || len(found) != 2 || found[0][0] != mentions {
		t.Fatalf("threads mentioning the visual: %v %v", found, err)
	}
	stopped := make(chan error, 1)
	stopper := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	go func() {
		_, err := stopper.SandboxStop(ctx, protocol.SandboxActionParams{ProviderID: protocol.SandboxProviderBoat, SandboxID: box.Sandbox.ID, HostID: box.Host.ID})
		stopped <- err
	}()
	select {
	case <-boat.stopping:
	case err := <-stopped:
		t.Fatalf("SandboxStop returned early: %v", err)
	}
	start := time.Now()
	got, _, err := cli.VisualDownload(ctx, art.ID, art.Version)
	if err != nil || !bytes.Equal(got, picture) {
		t.Errorf("while another host stops: %d bytes, %v after %v", len(got), err, time.Since(start).Round(time.Millisecond))
	}
	close(boat.finish)
	if err := <-stopped; err != nil {
		t.Fatalf("SandboxStop: %v", err)
	}
}
