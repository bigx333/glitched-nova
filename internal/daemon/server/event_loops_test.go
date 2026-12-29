package server_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// connectedHubs starts n hubs. The first hub of each pair has the second as a
// host, at the address that wsURL gives.
func connectedHubs(t *testing.T, ctx context.Context, n int, follows [][2]int, wsURL func(*server.Server) string) []*server.Server {
	t.Helper()
	hubs := make([]*server.Server, n)
	for i := range hubs {
		hubs[i] = startTestServer(t)
	}
	for _, f := range follows {
		host := hubs[f[1]]
		cli := newConnectedClient(t, hubs[f[0]], hubs[f[0]].Tokens().Full, protocol.ScopeFull)
		h, err := cli.HostAdd(ctx, protocol.HostAddParams{ID: host.HostID(), Name: host.HostID(), Transport: protocol.HostTransportDirect, HTTPURL: host.URL(), WSURL: wsURL(host), Token: host.Tokens().Full})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cli.HostConnect(ctx, h.ID); err != nil {
			t.Fatal(err)
		}
	}
	return hubs
}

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
			hubs := connectedHubs(t, ctx, tc.hubs, tc.follows, (*server.Server).WSURL)
			follows := make([]map[int]bool, tc.hubs)
			for i := range follows {
				follows[i] = map[int]bool{i: true}
			}
			for _, f := range tc.follows {
				follows[f[0]][f[1]] = true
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

			streams := make([]*client.Stream, tc.hubs)
			for i, hub := range hubs {
				cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
				stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableTags}})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := cli.DaemonInfo(ctx); err != nil { // answered once subscribed
					t.Fatal(err)
				}
				streams[i] = stream
			}

			// Once a later change of a hub arrived, so has all that the hub
			// passed on before it. A copy can take one round for each hub.
			got := make([]map[string]int, tc.hubs)
			for i := range got {
				got[i] = map[string]int{}
			}
			for round := range tc.hubs + 1 {
				for from, hub := range hubs {
					id := fmt.Sprintf("round %d from hub %d", round, from)
					hub.Engine().EmitHint(ctx, protocol.TableTags, protocol.HintInsert, id, protocol.HintScopes{})
					for to, stream := range streams {
						for follows[to][from] && got[to][id] == 0 {
							var ev protocol.RealtimeEvent
							if ok, err := stream.NextContext(ctx, &ev); !ok {
								t.Fatalf("hub %d didn't hear of %s: %v", to, id, err)
							}
							got[to][ev.Hint.EntityID]++
							if n := got[to][ev.Hint.EntityID]; n > 1 {
								t.Fatalf("client of hub %d got %s %d times", to, ev.Hint.EntityID, n)
							}
						}
					}
				}
			}
		})
	}
}

// Events that a hub sends again after a reconnect are known by their content.
func TestReplayedEventIsKnown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	srv := startTestServer(t)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	live := srv.Engine().Hub().Subscribe(orchestrator.EventFilter{})
	defer live.Close()
	events := func(after int64) []store.StoredEvent {
		stored, _, err := srv.Store().EventSink().ListEventsAfter(ctx, "", after, 1000, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	next := func(sub *orchestrator.EventSubscription) (ev protocol.RealtimeEvent, seq int64) {
		select {
		case ev = <-sub.Events():
		case <-ctx.Done():
			t.Fatal("no more events")
		}
		if ev.Hint != nil {
			return ev, ev.Hint.Seq
		}
		return ev, ev.Delta.Seq
	}
	var before int64 // the server's own start may have been sent already
	if stored := events(0); len(stored) > 0 {
		before = stored[len(stored)-1].Seq
	}
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Replay", ProviderID: "mock"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "hi"}); err != nil {
		t.Fatal(err)
	}
	sent := map[int64]bool{}
	for ended := false; !ended; {
		ev, seq := next(live)
		sent[seq] = true
		ended = ev.Delta != nil && ev.Delta.Kind == protocol.DeltaRunEnd
	}
	kinds := map[protocol.RealtimeEventKind]int{}
	replayed := map[int64]bool{}
	var replay []protocol.RealtimeEvent
	for _, se := range events(before) {
		if ev, ok := orchestrator.StoredEventToRealtime(se); ok {
			for !sent[se.Seq] { // events are stored before they are sent, and not sent in order
				_, seq := next(live)
				sent[seq] = true
			}
			kinds[ev.Type]++
			replayed[se.Seq] = true
			replay = append(replay, ev)
		}
	}
	if kinds[protocol.RealtimeHint] == 0 || kinds[protocol.RealtimeDelta] == 0 {
		t.Fatalf("stored events: %v", kinds)
	}
	again := srv.Engine().Hub().Subscribe(orchestrator.EventFilter{})
	defer again.Close()
	for _, ev := range replay {
		srv.Engine().Hub().PublishRelayed(ev)
	}
	srv.Engine().Hub().PublishHint(protocol.HintEvent{Table: "end"})
	for {
		ev, seq := next(again)
		if ev.Hint != nil && ev.Hint.Table == "end" {
			break
		}
		if replayed[seq] {
			t.Errorf("sent again: %+v %+v", ev.Hint, ev.Delta)
		}
	}
}
