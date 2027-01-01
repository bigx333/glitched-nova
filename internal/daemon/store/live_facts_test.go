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
	live := protocol.Thread{ID: "t", Title: "Kept",
		Retry: &protocol.ProviderRetry{Attempt: 1}, WaitsForUpdate: true, Background: []protocol.BackgroundTask{{Name: "suite", StartedAt: time.Now()}}}
	addHosts(t, s, "box")
	if err := s.UpsertRemoteThreadReplicaMeta(ctx, "box", live); err != nil {
		t.Fatal(err)
	}
	if th, ok, err := s.GetRemoteThreadReplica(ctx, "t"); err != nil || !ok || th.Title != "Kept" || th.Retry != nil || th.WaitsForUpdate || th.Background != nil {
		t.Errorf("the copy is %+v (%v, %v)", th, ok, err)
	}
	if _, err := s.UpsertHost(ctx, protocol.Host{ID: "box", Name: "Box", Sandbox: &protocol.HostSandboxMeta{CachedThreads: []protocol.Thread{live}}}); err != nil {
		t.Fatal(err)
	}
	h, err := s.GetHost(ctx, "box")
	if err != nil || h.Sandbox == nil || len(h.Sandbox.CachedThreads) != 1 {
		t.Fatalf("the machine is %+v (%v)", h, err)
	}
	if th := h.Sandbox.CachedThreads[0]; th.Title != "Kept" || th.Retry != nil || th.WaitsForUpdate || th.Background != nil {
		t.Errorf("the machine's copy is %+v", th)
	}
}
