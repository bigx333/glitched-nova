package server_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The to-dos of a thread on another machine reach the hub's clients as its
// agent changes them, and what a client ticks reaches that machine.
func TestTodosOfAThreadOnAnotherMachine(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hub, box := startTestServer(t), startTestServer(t)
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	host, err := cli.HostAdd(ctx, protocol.HostAddParams{ID: box.HostID(), Name: "box", Transport: protocol.HostTransportDirect, HTTPURL: box.URL(), WSURL: wsURL(box), Token: box.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.HostConnect(ctx, host.ID); err != nil {
		t.Fatal(err)
	}
	onBox := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	th, err := onBox.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Far", ProviderID: "mock", ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	events, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableThreads}})
	if err != nil {
		t.Fatal(err)
	}
	// listed waits for the hub to tell of a change and reads the list, as the
	// app does, until it has want.
	listed := func(want []protocol.TodoItem) {
		t.Helper()
		for {
			var ev protocol.RealtimeEvent
			if ok, err := events.NextContext(ctx, &ev); err != nil || !ok {
				t.Fatalf("no event brought %+v: %v", want, err)
			}
			res, err := cli.ThreadList(ctx, protocol.ThreadListParams{Limit: 500})
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(res.Threads, func(l protocol.Thread) bool { return l.ID == th.ID && slices.Equal(l.Todos, want) }) {
				return
			}
		}
	}

	todos := []protocol.TodoItem{{ID: "1", Title: "Look", Status: "in_progress"}, {ID: "2", Title: "Fix", Status: "pending"}}
	if _, err := onBox.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Todos: &todos}); err != nil {
		t.Fatal(err)
	}
	listed(todos)

	ticked := slices.Clone(todos)
	ticked[0].Status = "completed"
	if _, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Todos: &ticked}); err != nil {
		t.Fatal(err)
	}
	listed(ticked)
	if got, err := onBox.ThreadGet(ctx, th.ID); err != nil || !slices.Equal(got.Todos, ticked) {
		t.Errorf("the machine has %+v (%v), want %+v", got, err, ticked)
	}
}
