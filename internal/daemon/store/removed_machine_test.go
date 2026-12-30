package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// A message of the same text doesn't show that a queued one was sent: its files can differ.
func TestLastCopyKeepsQueuedMessages(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	at := time.Now().UTC()
	queued := func(id string) protocol.QueuedMessage {
		return protocol.QueuedMessage{ID: id, ThreadID: "thr", Text: "text of " + id, CreatedAt: at}
	}
	p := protocol.MessageListParams{ThreadID: "thr"}
	if err := s.UpsertRemoteThreadHistoryCache(ctx, "host", p, protocol.MessageListResult{HighSeq: 1, Queue: []protocol.QueuedMessage{queued("lost"), queued("listed")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddToRemoteThreadHistoryCache(ctx, "host", p, protocol.MessageListResult{
		HighSeq:  2,
		Messages: []protocol.Message{{ID: "msg", ThreadID: "thr", Role: protocol.RoleUser, Text: "text of lost", CreatedAt: at.Add(time.Second)}},
		Queue:    []protocol.QueuedMessage{queued("listed")},
	}); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.GetRemoteThreadHistoryCache(ctx, p)
	if err != nil || len(got.Queue) != 2 || got.Queue[0].ID != "listed" || got.Queue[1].ID != "lost" {
		t.Fatalf("queue = %+v, %v", got.Queue, err)
	}
}

func TestOpenReplicasLetsVisualsIn(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	save := func(thread string) error {
		return s.SaveRemoteVisual(ctx, RemoteVisualRecord{HostID: "host", VisualRecord: VisualRecord{
			ID: "vis_" + thread, ThreadID: thread, Kind: protocol.VisualKindHTML, Version: 1, StoragePath: "/x", CreatedAt: time.Now(), UpdatedAt: time.Now(),
		}})
	}
	for host, thread := range map[string]string{"host": "back", "other": "deleted"} {
		if err := s.UpsertRemoteThreadReplicaMeta(ctx, host, protocol.Thread{ID: thread}); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRemoteThreadHistoryCache(ctx, thread); err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteRemoteThreadHistoryCache(ctx, thread); err != nil { // As a subagent, say.
			t.Fatal(err)
		}
		if err := save(thread); !errors.Is(err, ErrNotFound) {
			t.Fatalf("a visual of a deleted thread: %v", err)
		}
	}
	s.OpenReplicas("host")
	if err := save("back"); err != nil {
		t.Error(err)
	}
	if err := save("deleted"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a visual of a thread deleted elsewhere: %v", err)
	}
}
