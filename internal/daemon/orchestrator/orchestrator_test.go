package orchestrator

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"capy/internal/daemon/provider"
	"capy/internal/daemon/store"
	"capy/internal/protocol"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), store.Options{
		DataDir:              t.TempDir(),
		JournalFlushInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestEventPubSub_SubscribeBeforeSnapshotAndCoalescer(t *testing.T) {
	hub := NewEventPubSub(40 * time.Millisecond)
	defer hub.Close()

	// Verify SubscribeBeforeSnapshot captures live events published DURING the
	// snapshot load, skips persisted events <= highWaterSeq, coalesces rapid
	// text_delta bursts, and flushes immediately on lifecycle events.
	sub, err := hub.SubscribeBeforeSnapshot(context.Background(), EventFilter{ThreadID: "t1"}, func(ctx context.Context) (int64, []protocol.RealtimeEvent, error) {
		// Simulate concurrent commits during SQLite snapshot read:
		// seq 5 (already covered by highWater=5 -> must be skipped)
		hub.PublishHint(protocol.HintEvent{
			Seq:      5,
			Table:    protocol.TableMessages,
			Op:       protocol.HintInsert,
			EntityID: "old-msg",
			Scopes:   protocol.HintScopes{ThreadID: "t1"},
		})
		// seq 6 (strictly > highWater=5 -> must be delivered!)
		hub.PublishHint(protocol.HintEvent{
			Seq:      6,
			Table:    protocol.TableMessages,
			Op:       protocol.HintInsert,
			EntityID: "new-msg",
			Scopes:   protocol.HintScopes{ThreadID: "t1"},
		})
		return 5, []protocol.RealtimeEvent{
			{
				Type: protocol.RealtimeHint,
				Hint: &protocol.HintEvent{
					Seq:      5,
					Table:    protocol.TableThreads,
					Op:       protocol.HintUpdate,
					EntityID: "t1",
					Scopes:   protocol.HintScopes{ThreadID: "t1"},
				},
			},
		}, nil
	})
	if err != nil {
		t.Fatalf("SubscribeBeforeSnapshot: %v", err)
	}
	defer sub.Close()

	// Expect replay seq 5 first, then live seq 6 (with duplicate seq 5 skipped).
	ev1 := recvRealtime(t, sub.Events(), 2*time.Second)
	if ev1.Type != protocol.RealtimeHint || ev1.Hint.Seq != 5 || ev1.Hint.Table != protocol.TableThreads {
		t.Fatalf("unexpected first event: %+v", ev1)
	}
	ev2 := recvRealtime(t, sub.Events(), 2*time.Second)
	if ev2.Type != protocol.RealtimeHint || ev2.Hint.Seq != 6 || ev2.Hint.EntityID != "new-msg" {
		t.Fatalf("unexpected second event: %+v", ev2)
	}

	// Burst 3 rapid text_deltas followed by a TurnEnd lifecycle event.
	// The 3 text deltas should coalesce into one single "Hello world!" delta
	// flushed immediately BEFORE TurnEnd!
	for _, chunk := range []string{"Hello", " ", "world!"} {
		hub.PublishDelta(protocol.DeltaEvent{
			Kind:     protocol.DeltaTextDelta,
			ThreadID: "t1",
			Text:     &protocol.TextDelta{MessageID: "m1", Delta: chunk},
		})
	}
	hub.PublishDelta(protocol.DeltaEvent{
		Kind:     protocol.DeltaTurnEnd,
		ThreadID: "t1",
		TurnEnd:  &protocol.TurnEndDelta{TurnID: "turn1", MessageID: "m1", Outcome: "settled"},
	})

	ev3 := recvRealtime(t, sub.Events(), 2*time.Second)
	if ev3.Type != protocol.RealtimeDelta || ev3.Delta.Kind != protocol.DeltaTextDelta {
		t.Fatalf("expected coalesced text_delta, got %+v", ev3)
	}
	if ev3.Delta.Text.Delta != "Hello world!" {
		t.Fatalf("expected coalesced text %q, got %q", "Hello world!", ev3.Delta.Text.Delta)
	}

	ev4 := recvRealtime(t, sub.Events(), 2*time.Second)
	if ev4.Type != protocol.RealtimeDelta || ev4.Delta.Kind != protocol.DeltaTurnEnd {
		t.Fatalf("expected turn_end immediately after flushed text, got %+v", ev4)
	}
}

func TestCommandOutputHub_CoalesceTailReplaceAndCaps(t *testing.T) {
	hub := NewCommandOutputHub()
	defer hub.Close()

	// 1. Live coalescing + 16 KiB tail-replace fallback.
	sub := hub.Subscribe("t1", "item-big")
	defer sub.Close()

	// Push 20 KiB in rapid chunks before subscriber drains -> triggers 16 KiB tail-replace.
	chunk := strings.Repeat("A", 5*1024)
	for i := 0; i < 4; i++ {
		hub.Append("t1", "item-big", "stdout", chunk, int64(i*len(chunk)), false, nil)
	}

	select {
	case frame := <-sub.Events():
		if !frame.Replace || !frame.Truncated {
			t.Fatalf("expected tail-replace frame on >16KiB burst, got replace=%v truncated=%v len=%d",
				frame.Replace, frame.Truncated, len(frame.Chunk))
		}
		if len(frame.Chunk) != CommandTailReplaceBytes {
			t.Fatalf("expected tail-replace chunk len %d, got %d", CommandTailReplaceBytes, len(frame.Chunk))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for tail-replace frame")
	}

	// Finish command and verify Finished frame delivered.
	exitZero := 0
	hub.Finish("t1", "item-big", &exitZero)
	select {
	case frame := <-sub.Events():
		if !frame.Finished || frame.ExitCode == nil || *frame.ExitCode != 0 {
			t.Fatalf("expected finished frame with exitCode=0, got %+v", frame)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for finished frame")
	}

	// 2. Enforce MAX_LIVE_COMMANDS = 64 and MAX_FINISHED_COMMANDS = 16.
	for i := 0; i < 80; i++ {
		hub.Append("t-cap", "live-"+string(rune('a'+i%26))+"-"+time.Duration(i).String(), "stdout", "x", 0, false, nil)
	}
	if got := hub.LiveCount(); got != MaxLiveCommands {
		t.Fatalf("expected LiveCount=%d, got %d", MaxLiveCommands, got)
	}

	for i := 0; i < 25; i++ {
		id := "fin-" + time.Duration(i).String()
		hub.Append("t-cap", id, "stdout", "done", 0, true, &exitZero)
	}
	if got := hub.FinishedCount(); got != MaxFinishedCommands {
		t.Fatalf("expected FinishedCount=%d, got %d", MaxFinishedCommands, got)
	}
}

func TestEngine_RecoverOnBootAndReplaySafeEffects(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	// Create a thread with default title, a dangling running run, an unfinished
	// journal, a process-bound effect, and a replay-safe title effect.
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "New Thread"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	run, err := st.CreateRun(ctx, protocol.Run{
		ThreadID:   th.ID,
		Ordinal:    1,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		Status:     protocol.RunStatusRunning,
		StartedAt:  time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := st.UpdateThreadRuntimeState(ctx, th.ID, protocol.ThreadStatusWorking, run.ID, false); err != nil {
		t.Fatalf("UpdateThreadRuntimeState: %v", err)
	}
	if _, _, err := st.Journal().AppendToolOutput(th.ID, run.ID, "item-1", "stdout", "dangling output\n"); err != nil {
		t.Fatalf("Journal.AppendToolOutput: %v", err)
	}
	_ = st.Journal().Flush(th.ID)

	titlePayload, _ := json.Marshal(titleGenerateEffectPayload{
		ThreadID: th.ID,
		Prompt:   "Please refactor the SQLite connection pool for concurrency",
	})
	_, err = st.EventSink().Commit(ctx, store.CommitRequest{
		ThreadID: th.ID,
		Effects: []store.EffectInput{
			{
				ThreadID:    th.ID,
				Kind:        EffectProviderTurnStart,
				Payload:     json.RawMessage(`{}`),
				ReplaySafe:  false,
				MaxAttempts: 1,
			},
			{
				ThreadID:    th.ID,
				Kind:        EffectThreadTitleGenerate,
				Payload:     titlePayload,
				ReplaySafe:  true,
				MaxAttempts: 3,
			},
		},
	})
	if err != nil {
		t.Fatalf("EventSink.Commit: %v", err)
	}

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(provider.NewMockAdapter()),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	rep, err := eng.RecoverOnBoot(ctx)
	if err != nil {
		t.Fatalf("RecoverOnBoot: %v", err)
	}
	if rep.AbortedRuns != 1 || rep.ClosedJournals != 1 || rep.RetiredEffects != 1 || rep.PendingReplayOK != 1 {
		t.Fatalf("unexpected recovery report: %+v", rep)
	}

	// Verify run is aborted and thread is idle.
	gotRun, _ := st.GetRun(ctx, run.ID)
	if gotRun.Status != protocol.RunStatusAborted {
		t.Fatalf("expected run status aborted, got %s", gotRun.Status)
	}
	gotThread, _ := st.GetThread(ctx, th.ID)
	if gotThread.Status != protocol.ThreadStatusIdle {
		t.Fatalf("expected thread idle after recovery, got %s", gotThread.Status)
	}

	// Start EffectWorkers -> replay_safe title generation effect should execute!
	eng.StartEffectWorkers(ctx)
	waitUntil(t, 3*time.Second, func() bool {
		cur, err := st.GetThread(ctx, th.ID)
		return err == nil && cur.Title != "New Thread" && strings.Contains(cur.Title, "Refactor the SQLite")
	}, "replay_safe thread_title.generate effect did not complete")
}

// crashOnSteerAdapter is a minimal test ProviderAdapter whose first session
// crashes cleanly (closing its Events channel without acking the steer), while
// its second session completes the re-dispatched steer turn.
type crashOnSteerAdapter struct {
	sessionNum atomic.Int32
}

func (a *crashOnSteerAdapter) DriverID() string { return provider.MockDriverID }
func (a *crashOnSteerAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true, SteerInFlight: true, StopTurnInPlace: true}
}
func (a *crashOnSteerAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{ID: provider.MockDriverID, Available: true, Authenticated: true, Capabilities: a.Capabilities()}, nil
}
func (a *crashOnSteerAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{{ID: "mock-fast", ProviderID: provider.MockDriverID, Name: "Mock Fast", Enabled: true}}, nil
}
func (a *crashOnSteerAdapter) StartSession(_ context.Context, req provider.SessionRequest, _ *provider.TurnControl) (provider.Session, error) {
	n := a.sessionNum.Add(1)
	return &crashOnSteerSession{
		id:         "sess-" + string(rune('0'+n)),
		crashOnStr: n == 1,
		events:     make(chan provider.AgentEvent, 16),
	}, nil
}

type crashOnSteerSession struct {
	id         string
	crashOnStr bool
	events     chan provider.AgentEvent
	closeOnce  sync.Once
}

func (s *crashOnSteerSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *crashOnSteerSession) ProviderSessionID() string          { return s.id }
func (s *crashOnSteerSession) Close() error {
	s.closeOnce.Do(func() { close(s.events) })
	return nil
}
func (s *crashOnSteerSession) StopTurn(context.Context) error { return s.Close() }
func (s *crashOnSteerSession) RespondRequest(context.Context, string, map[string]any) error {
	return nil
}
func (s *crashOnSteerSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.events <- provider.AgentEvent{
		Kind:        provider.EventTurnStarted,
		TurnStarted: &provider.TurnStartedEvent{TurnID: input.TurnID, MessageID: input.MessageID},
	}
	if s.crashOnStr {
		s.events <- provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: "working..."},
		}
		return nil
	}
	go func() {
		s.events <- provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: "Recovered from steer: " + input.Text},
		}
		s.events <- provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		}
	}()
	return nil
}
func (s *crashOnSteerSession) Steer(_ context.Context, _, _ string) error {
	if s.crashOnStr {
		_ = s.Close()
	}
	return nil
}

func TestEngine_SteerLedgerDrainOnUnexpectedCrash(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(&crashOnSteerAdapter{}),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Steer Crash Recovery",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "cmd-1", protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Start long task",
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	// Wait until first session is active and running.
	waitUntil(t, 2*time.Second, func() bool {
		return eng.hasActiveRun(th.ID)
	}, "first run did not become active")

	// Send an in-flight steer -> session crashes without acking -> Engine
	// must drain TurnControl steer ledger and re-dispatch as a fresh turn!
	if _, err := eng.SteerMessage(ctx, "cmd-steer-1", protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Actually do task B instead",
	}); err != nil {
		t.Fatalf("SteerMessage: %v", err)
	}

	waitUntil(t, 4*time.Second, func() bool {
		list, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 20})
		if err != nil {
			return false
		}
		for _, m := range list.Messages {
			if m.Role == protocol.RoleAssistant && strings.Contains(m.Text, "Recovered from steer: Actually do task B instead") && m.Status == "complete" {
				return true
			}
		}
		return false
	}, "un-acked steer was not drained and re-dispatched after crash")
}

func TestEngine_CaptainCrewAndScheduler(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Crew report ready"}, Outcome: "settled"},
		provider.MockTurnScript{TextChunks: []string{"Automation summary complete"}, Outcome: "settled"},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	sched := NewScheduler(st, eng)
	eng.StartEffectWorkers(ctx)
	if err := sched.Start(ctx); err != nil {
		t.Fatalf("Scheduler.Start: %v", err)
	}
	defer func() {
		_ = sched.Stop(context.Background())
		_ = eng.Shutdown(context.Background())
	}()

	// 1. Captain + Crew delegation.
	capThread, err := st.CreateCaptain(ctx, protocol.CaptainCreateParams{
		Title:      "Build Captain",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
		Meta:       protocol.CaptainMeta{Alias: "builder", SystemNote: "Coordinate crew cleanly"},
	})
	if err != nil {
		t.Fatalf("CreateCaptain: %v", err)
	}

	crew, err := eng.SpawnCrewThread(ctx, capThread.ID, protocol.ThreadCreateParams{
		Title:         "Crew Worker 1",
		InitialPrompt: "Run smoke checks",
	})
	if err != nil {
		t.Fatalf("SpawnCrewThread: %v", err)
	}
	if crew.CaptainID != capThread.ID || crew.ParentThreadID != capThread.ID {
		t.Fatalf("unexpected crew hierarchy: captain=%q parent=%q", crew.CaptainID, crew.ParentThreadID)
	}
	children, err := st.ListThreadChildren(ctx, capThread.ID)
	if err != nil || len(children) != 1 || children[0].ID != crew.ID {
		t.Fatalf("expected 1 child thread, got %+v (err=%v)", children, err)
	}

	waitUntil(t, 3*time.Second, func() bool {
		tcur, _ := st.GetThread(ctx, crew.ID)
		return tcur.Status == protocol.ThreadStatusIdle
	}, "crew turn did not settle")

	// 2. Cron Automation validation, scheduling, and manual TriggerNow.
	if _, err := ValidateCronExpr("invalid cron", ""); err == nil {
		t.Fatal("expected invalid cron expression to fail validation")
	}
	if _, err := ValidateCronExpr("*/15 * * * *", "UTC"); err != nil {
		t.Fatalf("expected valid cron expression, got %v", err)
	}

	auto, err := st.CreateAutomation(ctx, protocol.AutomationCreateParams{
		Name:       "Nightly Digest",
		Prompt:     "Summarize recent activity",
		CronExpr:   "0 9 * * *",
		Timezone:   "UTC",
		Enabled:    true,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}
	if err := sched.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if sched.ScheduledCount() != 1 {
		t.Fatalf("expected 1 scheduled cron entry, got %d", sched.ScheduledCount())
	}

	run, err := sched.TriggerNow(ctx, auto.ID)
	if err != nil {
		t.Fatalf("TriggerNow: %v", err)
	}
	if run.ThreadID == "" {
		t.Fatal("expected automation trigger to spawn a thread")
	}

	waitUntil(t, 3*time.Second, func() bool {
		r, err := st.GetAutomationRun(ctx, run.ID)
		return err == nil && r.Status == protocol.AutomationRunSucceeded
	}, "automation run did not transition to succeeded")
}

func TestGenerateLocalTitle(t *testing.T) {
	cases := map[string]string{
		"Please fix the WebSocket reconnection race!": "Fix the WebSocket reconnection race",
		"```go\nfmt.Println()\n```\ncan you add dark mode toggle?": "Add dark mode toggle",
	}
	for in, want := range cases {
		if got := GenerateLocalTitle(in); got != want {
			t.Fatalf("GenerateLocalTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func recvRealtime(t *testing.T, ch <-chan protocol.RealtimeEvent, timeout time.Duration) protocol.RealtimeEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed unexpectedly")
		}
		return ev
	case <-time.After(timeout):
		t.Fatal("timed out waiting for RealtimeEvent")
		return protocol.RealtimeEvent{}
	}
}

func waitUntil(t *testing.T, timeout time.Duration, pred func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if pred() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal(msg)
}
