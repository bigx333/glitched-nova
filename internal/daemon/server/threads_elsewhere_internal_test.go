package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

type fakePeerRPC func(ctx context.Context, req protocol.Request) (any, error)

var dropPeerReply = errors.New("drop the connection instead of replying")

// startFakePeerWS starts a minimal Nova peer HTTP/WS server for testing
// multi-host hub behavior against slow, wedged, or instrumented peers.
func startFakePeerWS(t *testing.T, hostID string, handler fakePeerRPC) (httpURL, token string) {
	t.Helper()
	token = "tok-" + hostID
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ready":true,"version":"test"}`))
			return
		case "/ws":
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			conn.SetReadLimit(DefaultReadLimit)

			var writeMu sync.Mutex
			send := func(resp protocol.Response) {
				b, err := json.Marshal(resp)
				if err != nil {
					return
				}
				b = append(b, '\n')
				writeMu.Lock()
				defer writeMu.Unlock()
				_ = conn.Write(r.Context(), websocket.MessageText, b)
			}

			var cancelMu sync.Mutex
			cancels := make(map[uint64]context.CancelFunc)
			var wg sync.WaitGroup
			defer func() {
				cancelMu.Lock()
				for _, c := range cancels {
					c()
				}
				cancelMu.Unlock()
				wg.Wait()
			}()

			for {
				_, data, err := conn.Read(r.Context())
				if err != nil {
					return
				}
				for _, line := range bytes.Split(data, []byte("\n")) {
					line = bytes.TrimSpace(line)
					if len(line) == 0 {
						continue
					}
					var req protocol.Request
					if json.Unmarshal(line, &req) != nil {
						continue
					}
					if req.Cancel {
						cancelMu.Lock()
						if c, ok := cancels[req.ID]; ok {
							c()
							delete(cancels, req.ID)
						}
						cancelMu.Unlock()
						continue
					}
					if req.Method == protocol.MethodSubscribeEvents {
						// Keep stream open until connection closes or cancel arrives.
						_, c := context.WithCancel(r.Context())
						cancelMu.Lock()
						cancels[req.ID] = c
						cancelMu.Unlock()
						continue
					}
					reqCtx, cancel := context.WithCancel(r.Context())
					cancelMu.Lock()
					cancels[req.ID] = cancel
					cancelMu.Unlock()

					wg.Add(1)
					go func(req protocol.Request) {
						defer wg.Done()
						defer func() {
							cancelMu.Lock()
							delete(cancels, req.ID)
							cancelMu.Unlock()
							cancel()
						}()
						var res any
						var err error
						if req.Method == protocol.MethodDaemonInfo {
							res = protocol.DaemonInfo{Version: "test", HostID: hostID}
						} else if handler != nil {
							res, err = handler(reqCtx, req)
						}
						if reqCtx.Err() != nil {
							return
						}
						if err == dropPeerReply {
							conn.CloseNow()
							return
						}
						if err != nil {
							send(protocol.NewErrorResponse(req.ID, mapRPCError(err)))
							return
						}
						frame, merr := protocol.NewOKResponse(req.ID, res)
						if merr != nil {
							send(protocol.NewErrorResponse(req.ID, protocol.NewRPCError(protocol.ErrCodeInternal, merr.Error(), false)))
							return
						}
						send(frame)
					}(req)
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, token
}

func startInternalHub(t *testing.T) (*Server, *client.Client) {
	t.Helper()
	hub, err := New(Config{
		DataDir:                 t.TempDir(),
		ListenAddr:              "127.0.0.1:0",
		Registry:                provider.NewRegistry(provider.NewMockAdapter()),
		SkipLock:                true,
		SkipWriteFiles:          true,
		DisableCLIUpdateChecker: true,
		SandboxIdleCheckInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New hub: %v", err)
	}
	if err := hub.Start(t.Context()); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })

	cli, err := client.New(client.Options{
		Bootstrap: func(context.Context) (protocol.BootstrapConfig, error) {
			return protocol.BootstrapConfig{
				HTTPURL: hub.URL(),
				WSURL:   hub.WSURL(),
				Token:   hub.Tokens().Full,
				Scope:   protocol.ScopeFull,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	if err := cli.Connect(t.Context()); err != nil {
		t.Fatalf("cli.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	return hub, cli
}

func connectFakePeer(t *testing.T, cli *client.Client, name, httpURL, token string) string {
	t.Helper()
	h, err := cli.HostAdd(t.Context(), protocol.HostAddParams{
		Name:      name,
		Transport: protocol.HostTransportDirect,
		HTTPURL:   httpURL,
		Token:     token,
	})
	if err != nil {
		t.Fatalf("HostAdd %s: %v", name, err)
	}
	if _, err := cli.HostConnect(t.Context(), h.ID); err != nil {
		t.Fatalf("HostConnect %s: %v", name, err)
	}
	return h.ID
}

func TestThreadsElsewhereConcurrentAndBoundedPerHostTimeout(t *testing.T) {
	t.Parallel()

	hub, cli := startInternalHub(t)
	hub.threadsElsewhereTimeout = 250 * time.Millisecond

	now := time.Now().UTC()
	fastThread := protocol.Thread{
		ID:        "thr-fast-cap",
		Kind:      protocol.ThreadKindCaptain,
		Title:     "Healthy Captain",
		Status:    protocol.ThreadStatusIdle,
		CreatedAt: now,
		UpdatedAt: now,
	}

	// Peer 1: fast healthy peer.
	fastURL, fastTok := startFakePeerWS(t, "peer-fast", func(_ context.Context, req protocol.Request) (any, error) {
		if req.Method == protocol.MethodThreadList {
			return protocol.ThreadListResult{Threads: []protocol.Thread{fastThread}, Total: 1}, nil
		}
		return protocol.OKResult{OK: true}, nil
	})
	// Peer 2: wedged peer whose thread.list hangs until canceled.
	wedgedCanceled := make(chan struct{}, 2)
	wedgedURL, wedgedTok := startFakePeerWS(t, "peer-wedged", func(ctx context.Context, req protocol.Request) (any, error) {
		if req.Method == protocol.MethodThreadList {
			<-ctx.Done()
			select {
			case wedgedCanceled <- struct{}{}:
			default:
			}
			return nil, ctx.Err()
		}
		return protocol.OKResult{OK: true}, nil
	})

	fastHostID := connectFakePeer(t, cli, "fast-host", fastURL, fastTok)
	connectFakePeer(t, cli, "wedged-host", wedgedURL, wedgedTok)

	// Both thread.list and captain.list must finish within the bounded timeout
	// and still return fast-host's threads/captains.
	start := time.Now()
	tlist, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ThreadList: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ThreadList took %v; wedged peer should have timed out after ~250ms", elapsed)
	}
	found := false
	for _, th := range tlist.Threads {
		if th.ID == fastThread.ID && th.HostID == fastHostID {
			found = true
		}
	}
	if !found {
		t.Fatalf("ThreadList missing fast host thread %q: %+v", fastThread.ID, tlist.Threads)
	}

	start = time.Now()
	clist, err := cli.CaptainList(t.Context())
	elapsed = time.Since(start)
	if err != nil {
		t.Fatalf("CaptainList: %v", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("CaptainList took %v; wedged peer should have timed out after ~250ms", elapsed)
	}
	foundCap := false
	for _, c := range clist.Captains {
		if c.ID == fastThread.ID && c.HostID == fastHostID {
			foundCap = true
		}
	}
	if !foundCap {
		t.Fatalf("CaptainList missing fast host captain %q: %+v", fastThread.ID, clist.Captains)
	}

	select {
	case <-wedgedCanceled:
	case <-time.After(time.Second):
		t.Fatal("expected wedged peer thread.list to receive cancellation after per-host timeout")
	}
}

func TestThreadsElsewhereRunsHostsConcurrently(t *testing.T) {
	t.Parallel()

	hub, cli := startInternalHub(t)
	hub.threadsElsewhereTimeout = 2 * time.Second

	// Barrier verifies both peers' thread.list RPCs are in-flight simultaneously.
	var mu sync.Mutex
	inFlight := 0
	bothConcurrent := make(chan struct{})
	var once sync.Once

	makePeer := func(id string) (string, string) {
		return startFakePeerWS(t, id, func(ctx context.Context, req protocol.Request) (any, error) {
			if req.Method != protocol.MethodThreadList {
				return protocol.OKResult{OK: true}, nil
			}
			mu.Lock()
			inFlight++
			if inFlight >= 2 {
				once.Do(func() { close(bothConcurrent) })
			}
			mu.Unlock()
			defer func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
			select {
			case <-bothConcurrent:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return protocol.ThreadListResult{
				Threads: []protocol.Thread{{ID: "thr-" + id, Title: strings.ToUpper(id), UpdatedAt: time.Now().UTC()}},
				Total:   1,
			}, nil
		})
	}

	u1, t1 := makePeer("peer-a")
	u2, t2 := makePeer("peer-b")
	connectFakePeer(t, cli, "peer-a", u1, t1)
	connectFakePeer(t, cli, "peer-b", u2, t2)

	res, err := cli.ThreadList(t.Context(), protocol.ThreadListParams{})
	if err != nil {
		t.Fatalf("ThreadList: %v", err)
	}
	if len(res.Threads) != 2 {
		t.Fatalf("expected 2 threads from concurrent peers, got %d (%+v)", len(res.Threads), res.Threads)
	}
}
