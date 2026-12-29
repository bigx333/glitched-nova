package server_test

import (
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// The thread's access is lowered while an agent's message waits in its queue.
func TestAgentsQueuedMessageRunsWithTheLoweredAccess(t *testing.T) {
	ctx := t.Context()
	script := provider.MockTurnScript{TextChunks: []string{"a", "b", "c"}, StepDelay: 200 * time.Millisecond}
	adapter := provider.NewMockAdapter(script, script)
	e := newAgentAccessEnvOn(t, startTestServer(t, adapter))
	th := e.thread(t, protocol.PermissionFullAccess)
	if _, err := e.user.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
		t.Fatal(err)
	}
	res, err := newAgentClient(t, e.srv, th.ID).MessageSend(ctx, protocol.MessageSendParams{
		ThreadID: th.ID, Text: "next", Delivery: "queue", PermissionMode: protocol.PermissionFullAccess,
	})
	if err != nil || res.Queued == nil {
		t.Fatalf("the agent's message: %+v, %v", res, err)
	}
	plan := protocol.PermissionPlan
	if _, err := e.user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: th.ID, PermissionMode: &plan}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 10*time.Second, func() bool {
		for _, s := range adapter.Sessions() {
			for _, in := range s.SentTurns() {
				if in.Text != "next" {
					continue
				}
				if got := s.Request().PermissionMode; got != plan {
					t.Fatalf("it runs with %s", got)
				}
				return true
			}
		}
		return false
	}, "the queued message never ran")
}
