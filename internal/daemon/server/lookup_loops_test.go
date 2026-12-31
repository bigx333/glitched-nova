package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/daemon/captaintest"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// Hubs that are connected in circles answer soon that they don't have
// something, and still find what one of them has.
func TestLookupsEndHoweverHubsAreConnected(t *testing.T) {
	pair := [][2]int{{0, 1}, {1, 0}}
	for _, tc := range []struct {
		name    string
		hubs    int
		follows [][2]int
		old     bool // what tells the hubs of a loop gets lost, as in older ones
	}{
		{"two hubs both ways", 2, pair, false},
		{"ring of three", 3, [][2]int{{0, 1}, {1, 2}, {2, 0}}, false},
		{"three hubs all ways", 3, [][2]int{{0, 1}, {1, 0}, {1, 2}, {2, 1}, {2, 0}, {0, 2}}, false},
		{"two hubs that forget the way", 2, pair, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			wsURL := (*server.Server).WSURL
			if tc.old {
				wsURL = func(s *server.Server) string { return forgetfulLink(t, s) }
			}
			hubs := connectedHubs(t, ctx, tc.hubs, tc.follows, wsURL)
			last := hubs[len(hubs)-1]
			th, err := newConnectedClient(t, last, last.Tokens().Full, protocol.ScopeFull).ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "There", ProviderID: "mock"})
			if err != nil {
				t.Fatal(err)
			}

			cli := newConnectedClient(t, hubs[0], hubs[0].Tokens().Full, protocol.ScopeFull)
			for name, look := range map[string]func(context.Context) error{
				"thread":  func(ctx context.Context) error { _, err := cli.ThreadGet(ctx, "none"); return err },
				"project": func(ctx context.Context) error { _, err := cli.ProjectGet(ctx, "none"); return err },
				"request": func(ctx context.Context) error { _, err := cli.RequestGet(ctx, "none"); return err },
				"artifact": func(ctx context.Context) error {
					return cli.Call(ctx, protocol.MethodArtifactGet, protocol.ArtifactGetParams{ID: "none"}, nil)
				},
			} {
				soon, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := look(soon)
				cancel()
				var rpcErr *protocol.RPCError
				if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeNotFound {
					t.Errorf("%s that no hub has: %v", name, err)
				}
			}
			if !tc.old {
				soon, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if _, err := cli.DriveVolumeList(soon, protocol.DriveVolumeListParams{}); err != nil {
					t.Errorf("Drive volumes: %v", err)
				}
			}
			if got, err := cli.ThreadGet(ctx, th.ID); err != nil || got.Title != "There" {
				t.Errorf("thread of the last hub: %+v, %v", got, err)
			}
		})
	}
}

// Two hubs that remember each other as the way to a thread find it on the third.
func TestRoutesInACircleAreMended(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	hubs := connectedHubs(t, ctx, 3, [][2]int{{0, 1}, {1, 0}, {0, 2}, {1, 2}}, (*server.Server).WSURL)
	th, err := newConnectedClient(t, hubs[2], hubs[2].Tokens().Full, protocol.ScopeFull).ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "There", ProviderID: "mock"})
	if err != nil {
		t.Fatal(err)
	}
	hubs[0].RememberRoute(th.ID, hubs[1].HostID())
	hubs[1].RememberRoute(th.ID, hubs[0].HostID())
	cli := newConnectedClient(t, hubs[0], hubs[0].Tokens().Full, protocol.ScopeFull)
	soon, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	if got, err := cli.ThreadGet(soon, th.ID); err != nil || got.Title != "There" {
		t.Errorf("%+v, %v", got, err)
	}
}

// A hub that is asked by another one can need something that this one has, and
// connects to it again if it has to.
func TestCrewIsAddedThroughItsOwnHub(t *testing.T) {
	for name, connected := range map[string]bool{"connected": true, "connected again": false} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			hubs := connectedHubs(t, ctx, 2, [][2]int{{0, 1}, {1, 0}}, (*server.Server).WSURL)
			cli := newConnectedClient(t, hubs[0], hubs[0].Tokens().Full, protocol.ScopeFull)
			other := newConnectedClient(t, hubs[1], hubs[1].Tokens().Full, protocol.ScopeFull)
			project, err := other.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "App", RootPath: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			captain := captaintest.OnHub(t, hubs[1].Store(), protocol.CaptainCreateParams{Title: "Captain", ProviderID: "mock", ProjectID: project.ID})
			th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Crew", ProviderID: "mock"})
			if err != nil {
				t.Fatal(err)
			}
			if !connected {
				hubs[1].RememberRemoteThread(th.ID, hubs[0].HostID())
				if _, err := other.HostDisconnect(ctx, hubs[0].HostID()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := cli.CaptainCrewAdd(ctx, protocol.CaptainCrewParams{CaptainID: captain.ID, ThreadID: th.ID}); err != nil {
				t.Error(err)
			}
		})
	}
}

// forgetfulLink returns an address of s that drops the hubs a request passed.
func forgetfulLink(t *testing.T, s *server.Server) string {
	via := regexp.MustCompile(`,"via":\[[^\]]*\]`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" { // The questions before a login.
			to, err := url.Parse(strings.Replace(s.WSURL(), "ws", "http", 1))
			if err != nil {
				t.Error(err)
				return
			}
			to.Path = ""
			httputil.NewSingleHostReverseProxy(to).ServeHTTP(w, r)
			return
		}
		out, _, err := websocket.Dial(r.Context(), s.WSURL(), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": r.Header["Authorization"]}})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer out.CloseNow()
		in, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer in.CloseNow()
		in.SetReadLimit(-1)
		out.SetReadLimit(-1)
		go func() {
			defer in.CloseNow()
			for {
				typ, data, err := out.Read(r.Context())
				if err != nil || in.Write(r.Context(), typ, data) != nil {
					return
				}
			}
		}()
		for {
			typ, data, err := in.Read(r.Context())
			if err != nil || out.Write(r.Context(), typ, via.ReplaceAll(data, nil)) != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return strings.Replace(srv.URL, "http", "ws", 1)
}
