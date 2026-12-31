package store

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// The hub's copy of a thread doesn't keep what was so only while it was made.
func TestReplicaHasNoLiveFacts(t *testing.T) {
	s, ctx := openTestStore(t), context.Background()
	if err := s.UpsertRemoteThreadReplicaMeta(ctx, "box", protocol.Thread{ID: "t", Title: "Kept",
		Retry: &protocol.ProviderRetry{Attempt: 1}, Background: []protocol.BackgroundTask{{Name: "suite", StartedAt: time.Now()}}}); err != nil {
		t.Fatal(err)
	}
	if th, ok, err := s.GetRemoteThreadReplica(ctx, "t"); err != nil || !ok || th.Title != "Kept" || th.Retry != nil || th.Background != nil {
		t.Errorf("the copy is %+v (%v, %v)", th, ok, err)
	}
}
