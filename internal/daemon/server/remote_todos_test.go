package server_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// The to-dos of a thread on another machine reach the hub's clients as its
// agent changes them, and what a client ticks reaches that machine.
func TestTodosOfAThreadOnAnotherMachine(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hubs := connectedHubs(t, ctx, 2, [][2]int{{0, 1}}, (*server.Server).WSURL)
	hub, box := hubs[0], hubs[1]
	cli := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	onBox := newConnectedClient(t, box, box.Tokens().Full, protocol.ScopeFull)
	th, err := onBox.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Far", ProviderID: "mock", ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	events, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{Tables: []string{protocol.TableThreads}})
	if err != nil {
		t.Fatal(err)
	}
	// The change below comes over another connection, which doesn't wait for this
	// one to be subscribed.
	if _, err := cli.DaemonInfo(ctx); err != nil { // answered once subscribed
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

	// The agent added an item that the client has not seen: it stays.
	more := append(slices.Clone(todos), protocol.TodoItem{ID: "3", Title: "Test", Status: "pending"})
	if _, err := onBox.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, Todos: &more}); err != nil {
		t.Fatal(err)
	}
	ticked := slices.Clone(more)
	ticked[0].Status = "completed"
	got, err := cli.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, TodoChange: &protocol.TodoChange{Op: protocol.TodoChangeSet, Item: ticked[0]}})
	if err != nil || !got.TodoChangeDone || !slices.Equal(got.Todos, ticked) {
		t.Fatalf("the answer has %+v (%v), want %+v", got, err, ticked)
	}
	listed(ticked)
	if got, err := onBox.ThreadGet(ctx, th.ID); err != nil || !slices.Equal(got.Todos, ticked) {
		t.Errorf("the machine has %+v (%v), want %+v", got, err, ticked)
	}
}
