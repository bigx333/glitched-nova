package server_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

func TestServer_ProviderRateLimitsRPCAndDelta(t *testing.T) {
	t.Parallel()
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

func limitResumeFixture(t *testing.T, autoResume *bool, runErr string) (*provider.MockAdapter, func() []string, func(string)) {
	t.Helper()
	return limitResumeFixtureAfter(t, 10*time.Millisecond, autoResume, runErr)
}

func limitResumeFixtureAfter(t *testing.T, settle time.Duration, autoResume *bool, runErr string) (*provider.MockAdapter, func() []string, func(string)) {
	t.Helper()
	t.Cleanup(server.SetLimitResumeTimingForTest(settle, 50*time.Millisecond))
	ctx := context.Background()
	mock := provider.NewMockAdapter(
		provider.MockTurnScript{Error: runErr},
		provider.MockTurnScript{TextChunks: []string{"resumed"}},
	)
	srv := startTestServer(t, mock)
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	if autoResume != nil {
		patch := fmt.Sprintf(`{"autoResumeAfterLimit":%t}`, *autoResume)
		if _, err := cli.SettingsUpdate(ctx, protocol.SettingsUpdateParams{Patch: []byte(patch)}); err != nil {
			t.Fatalf("SettingsUpdate: %v", err)
		}
	}
	// The provider reports the session window as exhausted, resetting soon.
	reset := time.Now().Add(300 * time.Millisecond)
	used := 100.0
	srv.Engine().Registry().RateLimits().Apply(provider.RateLimitUpdate{
		ProviderID: provider.MockDriverID,
		Windows: []protocol.RateLimitWindow{{
			ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: &used, ResetsAt: &reset,
			Status: protocol.RateLimitStatusRejected,
		}},
	})
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Limited", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatalf("ThreadCreate: %v", err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Do the work"}); err != nil {
		t.Fatalf("MessageSend: %v", err)
	}
	sent := func() []string {
		var texts []string
		for _, s := range mock.Sessions() {
			for _, turn := range s.SentTurns() {
				texts = append(texts, turn.Text)
			}
		}
		return texts
	}
	send := func(text string) {
		if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: text}); err != nil {
			t.Fatalf("MessageSend: %v", err)
		}
	}
	return mock, sent, send
}

func TestServer_AutoResumeAfterLimitResets(t *testing.T) {
	_, sent, _ := limitResumeFixture(t, nil, limitHitError)
	waitFor(t, func() bool {
		texts := sent()
		return len(texts) == 2 && texts[1] == server.LimitResumePrompt
	}, "thread was not resumed after the limit reset")
}

// The machine can sleep through the limit's end before anything is planned.
func TestServer_AutoResumeAfterALimitThatEndedMeanwhile(t *testing.T) {
	_, sent, _ := limitResumeFixtureAfter(t, 600*time.Millisecond, nil, limitHitError)
	waitFor(t, func() bool {
		texts := sent()
		return len(texts) == 2 && texts[1] == server.LimitResumePrompt
	}, "thread was not resumed though its limit is over")
}

func TestServer_AutoResumeCanBeDisabled(t *testing.T) {
	off := false
	_, sent, _ := limitResumeFixture(t, &off, limitHitError)
	time.Sleep(800 * time.Millisecond)
	if texts := sent(); len(texts) != 1 {
		t.Fatalf("auto-resume must not fire when disabled; turns=%q", texts)
	}
}

func TestServer_AutoResumeSkippedAfterUserMessage(t *testing.T) {
	_, sent, send := limitResumeFixture(t, nil, limitHitError)
	waitFor(t, func() bool { return len(sent()) == 1 }, "first turn did not run")
	time.Sleep(60 * time.Millisecond) // let the failed run settle
	send("I'll take it from here")
	time.Sleep(800 * time.Millisecond)
	texts := sent()
	if len(texts) != 2 || texts[1] != "I'll take it from here" {
		t.Fatalf("auto-resume must not fire after the user moved on; turns=%q", texts)
	}
}

const limitHitError = "You've hit your session limit"

func TestServer_AutoResumeIgnoresUnrelatedFailure(t *testing.T) {
	// The window is exhausted, but the run failed for another reason.
	_, sent, _ := limitResumeFixture(t, nil, "tool crashed: exit status 2")
	waitFor(t, func() bool { return len(sent()) == 1 }, "first turn did not run")
	time.Sleep(800 * time.Millisecond)
	if texts := sent(); len(texts) != 1 {
		t.Fatalf("auto-resume must only follow a usage-limit failure; turns=%q", texts)
	}
}
