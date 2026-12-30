package store

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The first machine on record for a thread stays there, with its chat, until the
// hub forgets the thread or the machine.
func TestThreadRecordStays(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, id := range []string{"real", "other"} {
		if _, err := s.UpsertHost(ctx, protocol.Host{ID: id, Name: id, Kind: protocol.HostKindMachine}); err != nil {
			t.Fatal(err)
		}
	}
	record := func(host, want string) {
		t.Helper()
		if got, err := s.RecordThreadHost(ctx, "th", host); err != nil || got != want {
			t.Errorf("recorded for %s: %q, %v, want %q", host, got, err, want)
		}
		if got, err := s.RecordedThreadHost(ctx, "th"); err != nil || got != want {
			t.Errorf("on record: %q, %v, want %q", got, err, want)
		}
	}
	page := protocol.MessageListParams{ThreadID: "th"}
	say := func(host, text string) {
		t.Helper()
		if err := s.UpsertRemoteThreadReplicaMeta(ctx, host, protocol.Thread{ID: "th", Title: text}); err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertRemoteThreadHistoryCache(ctx, host, page, protocol.MessageListResult{
			Messages: []protocol.Message{{ID: "msg", ThreadID: "th", Role: protocol.RoleUser, Text: text, CreatedAt: time.Now(), UpdatedAt: time.Now()}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	has := func(want string) {
		t.Helper()
		th, _, err := s.GetRemoteThreadReplica(ctx, "th")
		msgs, _, merr := s.GetRemoteThreadHistoryCache(ctx, page)
		if err != nil || merr != nil || th.Title != want || len(msgs.Messages) != 1 || msgs.Messages[0].Text != want {
			t.Errorf("kept %q with %+v, %v, %v, want %q", th.Title, msgs.Messages, err, merr, want)
		}
	}
	record("real", "real")
	say("real", "Mine")
	record("other", "real")
	say("other", "Claimed")
	has("Mine")
	if err := s.DeleteRemoteThreadHistoryCache(ctx, "other", "th"); err != nil {
		t.Fatal(err)
	}
	has("Mine")

	// A record can be left from a machine that the hub no longer knows.
	if err := s.DeleteHost(ctx, "real"); err != nil {
		t.Fatal(err)
	}
	record("other", "other")
	say("other", "Claimed")
	has("Claimed")
}
