package server_test

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

func TestServer_ProviderRateLimitsRPCAndDelta(t *testing.T) {
	ctx := context.Background()
	srv := startTestServer(t)
	reg := srv.Engine().Registry()
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)

	// Nothing seen yet: an empty list, never a zeroed window.
	res, err := cli.ProviderRateLimits(ctx, protocol.ProviderRateLimitsParams{Refresh: true})
	if err != nil {
		t.Fatalf("ProviderRateLimits: %v", err)
	}
	if len(res.Providers) != 0 {
		t.Fatalf("expected no rate limits before any data, got %+v", res.Providers)
	}

	stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatalf("SubscribeEvents: %v", err)
	}
	defer stream.Cancel()

	reset := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	apply := func(used float64) {
		reg.RateLimits().Apply(provider.RateLimitUpdate{
			ProviderID: "claude",
			PlanLabel:  "Claude Max",
			Windows: []protocol.RateLimitWindow{{
				ID: "five_hour", Kind: protocol.RateLimitSession, Label: "Session (5h)",
				UsedPercent: &used, ResetsAt: &reset, WindowDurationMins: 300,
			}},
		})
	}

	// The subscription registers asynchronously: keep changing the value
	// until a delta arrives.
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	evCh := make(chan protocol.RealtimeEvent, 16)
	go func() {
		for {
			var ev protocol.RealtimeEvent
			ok, err := stream.NextContext(deadline, &ev)
			if err != nil || !ok {
				close(evCh)
				return
			}
			evCh <- ev
		}
	}()
	var got *protocol.ProviderRateLimits
	used := 40.0
	apply(used)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for got == nil {
		select {
		case ev, ok := <-evCh:
			if !ok {
				t.Fatal("no rate-limit delta")
			}
			if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaProviderRateLimits {
				got = ev.Delta.RateLimits
			}
		case <-tick.C:
			used++
			apply(used)
		}
	}
	if got == nil || got.ProviderID != "claude" || got.PlanLabel != "Claude Max" || len(got.Windows) != 1 {
		t.Fatalf("delta payload=%+v", got)
	}

	res, err = cli.ProviderRateLimits(ctx, protocol.ProviderRateLimitsParams{ProviderID: "claude"})
	if err != nil || len(res.Providers) != 1 {
		t.Fatalf("ProviderRateLimits after update: %+v err=%v", res, err)
	}
	rl := res.Providers[0]
	if rl.HostID != "local" || rl.UpdatedAt == nil || rl.Windows[0].UsedPercent == nil || *rl.Windows[0].UsedPercent != used {
		t.Fatalf("rate limits=%+v", rl)
	}
	if !rl.Windows[0].ResetsAt.Equal(reset) {
		t.Fatalf("resetsAt=%v want %v", rl.Windows[0].ResetsAt, reset)
	}

	res, err = cli.ProviderRateLimits(ctx, protocol.ProviderRateLimitsParams{ProviderID: "codex"})
	if err != nil || len(res.Providers) != 0 {
		t.Fatalf("filtered by provider: %+v err=%v", res, err)
	}
}
