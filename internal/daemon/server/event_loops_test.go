package server_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// However hubs are connected, a change on any of them reaches the clients of
// each hub that follows it, directly or through others, exactly once.
func TestEventsReachClientsOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hubs    int
		follows [][2]int // the first hub has the second as a host
	}{
		{"two hubs both ways", 2, [][2]int{{0, 1}, {1, 0}}},
		{"ring of three", 3, [][2]int{{0, 1}, {1, 2}, {2, 0}}},
		{"three hubs all ways", 3, [][2]int{{0, 1}, {1, 0}, {1, 2}, {2, 1}, {2, 0}, {0, 2}}},
		{"two ways to one hub", 4, [][2]int{{0, 1}, {0, 2}, {1, 3}, {2, 3}}},
		{"two machines deep", 3, [][2]int{{0, 1}, {1, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			hubs := make([]*server.Server, tc.hubs)
			for i := range hubs {
				hubs[i] = startTestServer(t)
			}
			follows := make([]map[int]bool, tc.hubs)
			for i := range follows {
				follows[i] = map[int]bool{i: true}
			}
			for _, f := range tc.follows {
				follows[f[0]][f[1]] = true
				host := hubs[f[1]]
				cli := newConnectedClient(t, hubs[f[0]], hubs[f[0]].Tokens().Full, protocol.ScopeFull)
				h, err := cli.HostAdd(ctx, protocol.HostAddParams{ID: host.HostID(), Name: host.HostID(), Transport: protocol.HostTransportDirect, HTTPURL: host.URL(), WSURL: host.WSURL(), Token: host.Tokens().Full})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := cli.HostConnect(ctx, h.ID); err != nil {
					t.Fatal(err)
				}
			}
			for range hubs {
				for _, set := range follows {
					for j := range set {
						for k := range follows[j] {
							set[k] = true
						}
					}
				}
			}

			streams := make([]chan protocol.RealtimeEvent, tc.hubs)
			for i, hub := range hubs {
				cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
				stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableTags}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := cli.DaemonInfo(ctx); err != nil { // answered once subscribed
					t.Fatal(err)
				}
				ch := make(chan protocol.RealtimeEvent, 1000)
				streams[i] = ch
				go func() {
					for {
						var ev protocol.RealtimeEvent
						if ok, _ := stream.NextContext(ctx, &ev); !ok {
							return
						}
						select {
						case ch <- ev:
						default:
						}
					}
				}()
			}

			// The last change shows when each client has all that it will get
			// of the ones before it.
			names := []string{"first", "second", "last"}
			for from, hub := range hubs {
				for _, name := range names {
					hub.Engine().EmitHint(ctx, protocol.TableTags, protocol.HintInsert, hub.HostID()+name, protocol.HintScopes{})
				}
				for to, ch := range streams {
					if !follows[to][from] {
						continue
					}
					got := map[string]int{}
					for got[hub.HostID()+"last"] == 0 {
						select {
						case ev := <-ch:
							got[ev.Hint.EntityID]++
						case <-ctx.Done():
							t.Fatalf("hub %d didn't hear of hub %d: %v", to, from, got)
						}
					}
				}
			}
			// Copies on a longer way come right behind.
			time.Sleep(300 * time.Millisecond)
			for to, ch := range streams {
				if n := len(ch); n > 0 {
					t.Errorf("client of hub %d got %d more events", to, n)
				}
			}
		})
	}
}
