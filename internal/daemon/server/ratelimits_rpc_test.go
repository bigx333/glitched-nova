package server_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"glitched-nova/internal/daemon/accountpool"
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
	return limitResumeFixtureAfter(t, 300*time.Millisecond, autoResume, runErr)
}

func limitResumeFixtureAfter(t *testing.T, resetsIn time.Duration, autoResume *bool, runErr string) (*provider.MockAdapter, func() []string, func(string)) {
	t.Helper()
	ctx := context.Background()
	// The provider reports the session window as exhausted, resetting soon.
	reset := time.Now().Add(time.Second + resetsIn)
	used := 100.0
	limits := &provider.RateLimitUpdate{
		ProviderID: provider.MockDriverID,
		Windows: []protocol.RateLimitWindow{{
			ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: &used, ResetsAt: &reset,
			Status: protocol.RateLimitStatusRejected,
		}},
	}
	first := provider.MockTurnScript{Error: runErr}
	if runErr == limitHitError {
		first.Limits = limits
	}
	mock := provider.NewMockAdapter(
		first,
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
	srv.Engine().SetLimitGrace(50 * time.Millisecond)
	srv.Engine().Registry().RateLimits().Apply(*limits)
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
		return len(texts) == 2 && texts[1] == protocol.LimitContinuePrompt
	}, "thread was not resumed after the limit reset")
}

// The machine can sleep through the limit's end before the run is over.
func TestServer_AutoResumeAfterALimitThatEndedMeanwhile(t *testing.T) {
	_, sent, _ := limitResumeFixtureAfter(t, -time.Minute, nil, limitHitError)
	waitFor(t, func() bool {
		texts := sent()
		return len(texts) == 2 && texts[1] == protocol.LimitContinuePrompt
	}, "thread was not resumed though its limit is over")
}

func TestServer_AutoResumeCanBeDisabled(t *testing.T) {
	off := false
	_, sent, _ := limitResumeFixture(t, &off, limitHitError)
	time.Sleep(1800 * time.Millisecond)
	if texts := sent(); len(texts) != 1 {
		t.Fatalf("auto-resume must not fire when disabled; turns=%q", texts)
	}
}

// An app chooses for one run. It can be behind, and is told so.
func TestServer_LimitResetChoice(t *testing.T) {
	ctx := t.Context()
	reset := time.Now().Add(time.Hour)
	used := 100.0
	srv := startTestServer(t, provider.NewMockAdapter(provider.MockTurnScript{Error: limitHitError, Limits: &provider.RateLimitUpdate{
		ProviderID: provider.MockDriverID,
		Windows:    []protocol.RateLimitWindow{{ID: "five_hour", Kind: protocol.RateLimitSession, UsedPercent: &used, ResetsAt: &reset, Status: protocol.RateLimitStatusRejected}},
	}}))
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	th, err := cli.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Limited", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Do the work"}); err != nil {
		t.Fatal(err)
	}
	limit := func() protocol.RunLimit {
		t.Helper()
		waitFor(t, func() bool {
			got, err := cli.ThreadGet(ctx, th.ID)
			return err == nil && got.LastRunLimit != nil
		}, "the thread doesn't tell of its limit")
		got, err := cli.ThreadGet(ctx, th.ID)
		if err != nil {
			t.Fatal(err)
		}
		return *got.LastRunLimit
	}
	before := limit()
	if before.Then != protocol.LimitContinues {
		t.Fatalf("the limit is %+v", before)
	}
	for goOn, want := range map[bool]protocol.LimitThen{false: protocol.LimitWaits, true: protocol.LimitContinues} {
		if err := cli.Call(ctx, protocol.MethodThreadAtLimitReset, protocol.ThreadAtLimitResetParams{ThreadID: th.ID, RunID: before.RunID, Continue: goOn}, nil); err != nil {
			t.Fatal(err)
		}
		if got := limit().Then; got != want {
			t.Errorf("after the choice %v it is %q", goOn, got)
		}
	}
	if err := cli.Call(ctx, protocol.MethodThreadAtLimitReset, protocol.ThreadAtLimitResetParams{ThreadID: th.ID, RunID: "another"}, nil); err == nil {
		t.Error("a choice for another run is taken")
	}
}

func TestServer_AutoResumeSkippedAfterUserMessage(t *testing.T) {
	_, sent, send := limitResumeFixture(t, nil, limitHitError)
	waitFor(t, func() bool { return len(sent()) == 1 }, "first turn did not run")
	time.Sleep(60 * time.Millisecond) // let the failed run settle
	send("I'll take it from here")
	time.Sleep(1800 * time.Millisecond)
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
	time.Sleep(1800 * time.Millisecond)
	if texts := sent(); len(texts) != 1 {
		t.Fatalf("auto-resume must only follow a usage-limit failure; turns=%q", texts)
	}
}

// The hub tells clients with full access the usage of its pool's accounts.
func TestServer_RateLimitsOfPooledAccounts(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv, err := server.New(server.Config{
		DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		AccountPool: accountpool.ServiceOptions{Getenv: func(string) string { return "" }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	stream, err := cli.SubscribeEvents(ctx, protocol.SubscribeEventsParams{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Cancel()

	var added protocol.PoolAccountAddResult
	if err := cli.Call(ctx, protocol.MethodPoolAccountAdd, protocol.PoolAccountAddParams{
		Provider: protocol.PoolProviderClaude, SourceKind: protocol.PoolAccountSourceAPIKey, APIKey: "sk-fake", Label: "dev@example.com",
	}, &added); err != nil {
		t.Fatal(err)
	}
	res, err := cli.ProviderRateLimits(ctx, protocol.ProviderRateLimitsParams{})
	if err != nil || len(res.Providers) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	if rl := res.Providers[0]; rl.HostID != "local" || rl.PoolAccountID != added.Account.ID || rl.AccountName != "dev@example.com" || rl.Unavailable == "" {
		t.Errorf("%+v", rl)
	}
	// The names are often email addresses.
	if res, err := newConnectedClient(t, srv, srv.Tokens().Agent, protocol.ScopeAgent).ProviderRateLimits(ctx, protocol.ProviderRateLimitsParams{}); err == nil {
		t.Errorf("an agent got %+v", res)
	}

	// Every client gets the event, so it may not have the usage in it.
	for {
		var ev protocol.RealtimeEvent
		if ok, err := stream.NextContext(ctx, &ev); err != nil || !ok {
			t.Fatalf("no event about the pool's usage: %v", err)
		}
		if ev.Delta != nil && ev.Delta.Kind == protocol.DeltaProviderRateLimits {
			if ev.Delta.RateLimits != nil || len(ev.Delta.Payload) > 0 {
				t.Errorf("event = %+v", ev.Delta)
			}
			break
		}
	}

	// A session's report about an account that the pool doesn't have any more.
	used := 40.0
	srv.Engine().Registry().RateLimits().Apply(provider.RateLimitUpdate{
		ProviderID: "codex", AccountKey: "gone", Pooled: true, Windows: []protocol.RateLimitWindow{{ID: "primary", UsedPercent: &used}},
	})
	if err := cli.Call(ctx, protocol.MethodPoolAccountDisable, protocol.PoolAccountIDParams{ID: added.Account.ID}, nil); err != nil {
		t.Fatal(err)
	}
	if res, err := cli.ProviderRateLimits(ctx, protocol.ProviderRateLimitsParams{}); err != nil || len(res.Providers) != 0 {
		t.Errorf("with the account off: %+v, %v", res, err)
	}
}
