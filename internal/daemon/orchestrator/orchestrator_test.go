package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/runtime/workspace"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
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
	sessionNum       atomic.Int32
	steerAttachments bool
}

func (a *crashOnSteerAdapter) DriverID() string { return provider.MockDriverID }
func (a *crashOnSteerAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true, SteerInFlight: true, SteerAttachments: a.steerAttachments, StopTurnInPlace: true}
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
	mu         sync.Mutex
	closed     bool
}

// send drops events after Close so late turn goroutines never send on a
// closed channel.
func (s *crashOnSteerSession) send(ev provider.AgentEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.events <- ev
	}
}

func (s *crashOnSteerSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *crashOnSteerSession) ProviderSessionID() string          { return s.id }
func (s *crashOnSteerSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	return nil
}
func (s *crashOnSteerSession) StopTurn(context.Context) error { return s.Close() }
func (s *crashOnSteerSession) RespondRequest(context.Context, string, map[string]any) error {
	return nil
}
func (s *crashOnSteerSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.send(provider.AgentEvent{
		Kind:        provider.EventTurnStarted,
		TurnStarted: &provider.TurnStartedEvent{TurnID: input.TurnID, MessageID: input.MessageID},
	})
	if s.crashOnStr {
		s.send(provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: "working..."},
		})
		return nil
	}
	delta := "Recovered from steer: " + input.Text
	for _, att := range input.Attachments {
		delta += " [attachment:" + att.Filename + "]"
	}
	go func() {
		s.send(provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: delta},
		})
		s.send(provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		})
	}()
	return nil
}
func (s *crashOnSteerSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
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
	if got := countUserMessages(t, eng, th.ID, "Actually do task B instead"); got != 1 {
		t.Fatalf("re-dispatched steer duplicated its user message: %d copies", got)
	}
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
	capProj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{
		Name:     "Build Project",
		RootPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	capThread, err := st.CreateCaptain(ctx, protocol.CaptainCreateParams{
		Title:      "Build Captain",
		ProjectID:  capProj.ID,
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
		Name:           "Nightly Digest",
		Prompt:         "Summarize recent activity",
		CronExpr:       "0 9 * * *",
		Timezone:       "UTC",
		Enabled:        true,
		ProviderID:     provider.MockDriverID,
		ModelID:        "mock-fast",
		PermissionMode: protocol.PermissionFullAccess,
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
	if thr, err := st.GetThread(ctx, run.ThreadID); err != nil || thr.PermissionMode != protocol.PermissionFullAccess {
		t.Fatalf("automation run thread PermissionMode = (%q, %v), want %q", thr.PermissionMode, err, protocol.PermissionFullAccess)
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

// TestKeepAwakeHelperProcess serves as a safe mock subprocess for KeepAwakeController
// unit tests so tests never spawn or leak macOS `caffeinate`.
func TestKeepAwakeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_KEEPAWAKE_HELPER") != "1" {
		return
	}
	select {}
}

func mockKeepAwakeCmdFactory(ctx context.Context) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=TestKeepAwakeHelperProcess")
	cmd.Env = append(os.Environ(), "GO_WANT_KEEPAWAKE_HELPER=1")
	cmd.WaitDelay = 300 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	return cmd
}

func TestKeepAwakeController_Lifecycle(t *testing.T) {
	ka := NewKeepAwakeController(KeepAwakeOptions{
		Cooldown:       40 * time.Millisecond,
		CommandFactory: mockKeepAwakeCmdFactory,
	})
	defer ka.Close()

	// 1. Acquire while disabled must NOT spawn a process.
	ka.Acquire()
	if ka.IsHolding() || ka.PID() != 0 {
		t.Fatalf("expected not holding while disabled, holding=%v pid=%d", ka.IsHolding(), ka.PID())
	}

	// 2. Enabling while active > 0 spawns the keep-awake command immediately.
	ka.SetEnabled(true)
	if !ka.IsHolding() || ka.PID() <= 0 {
		t.Fatalf("expected holding after SetEnabled(true) with active=1, holding=%v pid=%d", ka.IsHolding(), ka.PID())
	}
	firstPID := ka.PID()

	// 3. Releasing to 0 waits through cooldown; re-acquiring during cooldown keeps same PID.
	ka.Release()
	if !ka.IsHolding() {
		t.Fatal("expected still holding during cooldown window")
	}
	ka.Acquire()
	time.Sleep(60 * time.Millisecond)
	if !ka.IsHolding() || ka.PID() != firstPID {
		t.Fatalf("expected same PID %d kept alive after re-acquire, got holding=%v pid=%d", firstPID, ka.IsHolding(), ka.PID())
	}

	// 4. Releasing to 0 and letting cooldown expire terminates and reaps the child.
	ka.Release()
	waitUntil(t, 2*time.Second, func() bool {
		return !ka.IsHolding() && ka.PID() == 0
	}, "keep-awake did not release after cooldown")

	// 5. Re-acquire spawns fresh child; SetEnabled(false) stops immediately without waiting for cooldown.
	ka.Acquire()
	if !ka.IsHolding() || ka.PID() <= 0 {
		t.Fatal("expected holding on re-acquire")
	}
	ka.SetEnabled(false)
	if ka.IsHolding() || ka.PID() != 0 {
		t.Fatalf("expected immediate stop on SetEnabled(false), holding=%v pid=%d", ka.IsHolding(), ka.PID())
	}

	// 6. Close prevents future spawns.
	ka.SetEnabled(true)
	if !ka.IsHolding() {
		t.Fatal("expected holding after re-enable with active=1")
	}
	ka.Close()
	if ka.IsHolding() {
		t.Fatal("expected stopped after Close")
	}
	ka.Acquire()
	if ka.IsHolding() {
		t.Fatal("expected Close to prevent future acquisitions")
	}
}

// resumeTestAdapter lets tests inspect every SessionRequest and simulate stale
// session resume failures at either StartSession or async post-SendTurn exit.
type resumeTestAdapter struct {
	mu                sync.Mutex
	requests          []provider.SessionRequest
	failStartOnResume map[string]bool
	failTurnOnResume  map[string]bool
	failTurn          []string // How the next turns fail: "error: …" ends one properly, "exit: …" ends the process, "" goes well.
	nextSeq           int
	forgets           bool // begins another conversation instead of the one asked for, and says nothing
	copies            bool // goes on in a copy of the one asked for, and says so
	sent              []string
}

func (a *resumeTestAdapter) takeFailure() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.failTurn) == 0 {
		return ""
	}
	next := a.failTurn[0]
	a.failTurn = a.failTurn[1:]
	return next
}

func (a *resumeTestAdapter) DriverID() string { return provider.MockDriverID }
func (a *resumeTestAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true, ResumeSession: true, StopTurnInPlace: true, PromptSuggestions: true}
}
func (a *resumeTestAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{ID: provider.MockDriverID, Available: true, Authenticated: true, Capabilities: a.Capabilities()}, nil
}
func (a *resumeTestAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{{ID: "mock-fast", ProviderID: provider.MockDriverID, Name: "Mock Fast", Enabled: true}}, nil
}
func (a *resumeTestAdapter) RecordedRequests() []provider.SessionRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]provider.SessionRequest, len(a.requests))
	copy(out, a.requests)
	return out
}
func (a *resumeTestAdapter) StartSession(_ context.Context, req provider.SessionRequest, _ *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	a.requests = append(a.requests, req)
	if req.ProviderSessionID != "" && a.failStartOnResume[req.ProviderSessionID] {
		a.mu.Unlock()
		return nil, errors.New("stale provider session: not found")
	}
	failAsync := req.ProviderSessionID != "" && a.failTurnOnResume[req.ProviderSessionID]
	a.nextSeq++
	sid := req.ProviderSessionID
	if sid == "" || a.forgets || a.copies {
		sid = "prov_sess_" + string(rune('0'+a.nextSeq))
	}
	a.mu.Unlock()

	s := &resumeTestSession{
		adapter:   a,
		sid:       sid,
		copied:    a.copies,
		from:      req.ProviderSessionID,
		failAsync: failAsync,
		events:    make(chan provider.AgentEvent, 16),
	}
	s.events <- provider.AgentEvent{
		Kind: provider.EventSessionStarted,
		SessionStarted: &provider.SessionStartedEvent{
			ProviderID:        provider.MockDriverID,
			ProviderSessionID: sid,
			Resumed:           req.ProviderSessionID != "",
		},
	}
	return s, nil
}

type resumeTestSession struct {
	adapter   *resumeTestAdapter
	sid       string
	copied    bool
	from      string
	failAsync bool
	events    chan provider.AgentEvent
	closeOnce sync.Once
}

func (s *resumeTestSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *resumeTestSession) ProviderSessionID() string          { return s.sid }
func (s *resumeTestSession) CopiedFrom() string {
	if s.copied {
		return s.from
	}
	return ""
}
func (s *resumeTestSession) Close() error {
	s.closeOnce.Do(func() { close(s.events) })
	return nil
}
func (s *resumeTestSession) StopTurn(context.Context) error                              { return nil }
func (s *resumeTestSession) Steer(context.Context, string, string, []provider.TurnAttachment) error { return provider.ErrUnsupported }
func (s *resumeTestSession) RespondRequest(context.Context, string, map[string]any) error { return nil }
func (s *resumeTestSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.adapter.mu.Lock()
	s.adapter.sent = append(s.adapter.sent, input.Text)
	s.adapter.mu.Unlock()
	go func() {
		if s.failAsync {
			s.events <- provider.AgentEvent{
				Kind: provider.EventError,
				Error: &provider.ErrorEvent{
					Code:    "process_exited",
					Message: "No conversation found with session ID",
					Fatal:   true,
				},
			}
			_ = s.Close()
			return
		}
		if failure := s.adapter.takeFailure(); failure != "" {
			if said, ok := strings.CutPrefix(failure, "error: "); ok {
				s.events <- provider.AgentEvent{Kind: provider.EventTurnCompleted, TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "error", Error: said}}
				return
			}
			s.events <- provider.AgentEvent{Kind: provider.EventError, Error: &provider.ErrorEvent{Code: "process_exited", Message: strings.TrimPrefix(failure, "exit: "), Fatal: true}}
			_ = s.Close()
			return
		}
		s.events <- provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: "reply:" + s.sid + ":" + input.Text},
		}
		s.events <- provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		}
	}()
	return nil
}

func TestEngine_SessionResumeAndStaleFallback(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	adapter := &resumeTestAdapter{
		failStartOnResume: map[string]bool{},
		failTurnOnResume:  map[string]bool{},
	}
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(adapter),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Resume Test",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Turn 1: fresh session starts with empty ProviderSessionID and records prov_sess_1.
	if _, err := eng.SendMessage(ctx, "t1", protocol.MessageSendParams{ThreadID: th.ID, Text: "first"}); err != nil {
		t.Fatalf("Turn 1 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		cur, _ := st.GetThread(ctx, th.ID)
		return cur.Status == protocol.ThreadStatusIdle && len(adapter.RecordedRequests()) >= 1
	}, "turn 1 did not settle")

	// Force session teardown so Turn 2 must start a new CLI process with --resume.
	if err := eng.StopThread(ctx, "stop-1", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true}); err != nil {
		t.Fatalf("StopThread teardown: %v", err)
	}

	// Turn 2: must pass ProviderSessionID="prov_sess_1" into SessionRequest!
	if _, err := eng.SendMessage(ctx, "t2", protocol.MessageSendParams{ThreadID: th.ID, Text: "second"}); err != nil {
		t.Fatalf("Turn 2 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) >= 2 && runs[1].Status == protocol.RunStatusCompleted
	}, "turn 2 did not settle")

	reqs := adapter.RecordedRequests()
	if len(reqs) < 2 || reqs[0].ProviderSessionID != "" || reqs[1].ProviderSessionID != "prov_sess_1" {
		t.Fatalf("expected turn 2 resume with prov_sess_1, got requests=%+v", reqs)
	}

	// Turn 3: simulate stale session failing immediately on StartSession (Codex thread/resume path).
	adapter.mu.Lock()
	adapter.failStartOnResume["prov_sess_1"] = true
	adapter.mu.Unlock()
	_ = eng.StopThread(ctx, "stop-2", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})

	if _, err := eng.SendMessage(ctx, "t3", protocol.MessageSendParams{ThreadID: th.ID, Text: "third"}); err != nil {
		t.Fatalf("Turn 3 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) >= 3 && runs[2].Status == protocol.RunStatusCompleted
	}, "turn 3 did not recover from StartSession resume failure")

	runs, _ := st.ListRuns(ctx, th.ID)
	freshSID := runs[2].ProviderSessionID
	if freshSID == "" || freshSID == "prov_sess_1" {
		t.Fatalf("expected fresh ProviderSessionID after StartSession fallback, got %q", freshSID)
	}

	// Turn 4: simulate stale session failing asynchronously right after SendTurn (Claude --resume path).
	adapter.mu.Lock()
	adapter.failTurnOnResume[freshSID] = true
	adapter.mu.Unlock()
	_ = eng.StopThread(ctx, "stop-3", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})

	if _, err := eng.SendMessage(ctx, "t4", protocol.MessageSendParams{ThreadID: th.ID, Text: "fourth"}); err != nil {
		t.Fatalf("Turn 4 SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		r, _ := st.ListRuns(ctx, th.ID)
		return len(r) >= 4 && r[3].Status == protocol.RunStatusCompleted
	}, "turn 4 did not recover from async resume failure")

	runs, _ = st.ListRuns(ctx, th.ID)
	if runs[3].ProviderSessionID == "" || runs[3].ProviderSessionID == freshSID {
		t.Fatalf("expected new ProviderSessionID after async fallback, got %q", runs[3].ProviderSessionID)
	}
}

// A limit, a lost connection or a crash in the first turn after a restart must
// not cost the conversation.
func TestEngine_FailedResumeKeepsConversation(t *testing.T) {
	const old = "prov_sess_1"
	for _, c := range []struct {
		name     string
		failures []string
		resumes  []string // The conversation of each session started for the turn; "" is a new one.
		status   protocol.RunStatus
		next     string // What the next turn resumes.
	}{
		{"a limit", []string{"error: You've hit your session limit"}, []string{old}, protocol.RunStatusFailed, old},
		{"a crash", []string{"exit: signal: killed"}, []string{old, old}, protocol.RunStatusCompleted, old},
		{"two crashes", []string{"exit: signal: killed", "exit: signal: killed"}, []string{old, old, ""}, protocol.RunStatusCompleted, "prov_sess_4"},
		{"nothing works", []string{"exit: a", "exit: b", "exit: c"}, []string{old, old, ""}, protocol.RunStatusFailed, old},
		{"a limit in the new one", []string{"exit: a", "exit: b", "error: You've hit your session limit"}, []string{old, old, ""}, protocol.RunStatusFailed, old},
		{"gone", []string{"exit: No conversation found with session ID: x"}, []string{old, ""}, protocol.RunStatusCompleted, "prov_sess_3"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, st := context.Background(), openTestStore(t)
			adapter := &resumeTestAdapter{}
			eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(adapter), EffectPollInterval: 15 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			eng.atStart = func(step, _ string) { // Also as the turn starts over.
				if step != "claimed" && eng.ActiveRunCountForProvider(provider.MockDriverID) == 0 {
					t.Errorf("at %q the provider counts as idle", step)
				}
			}
			eng.StartEffectWorkers(ctx)
			defer func() { _ = eng.Shutdown(context.Background()) }()
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Resume", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			turn := func(n int) protocol.Run {
				t.Helper()
				if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
					t.Fatal(err)
				}
				var run protocol.Run
				waitUntil(t, 5*time.Second, func() bool {
					runs, _ := st.ListRuns(ctx, th.ID)
					if len(runs) >= n {
						run = runs[n-1]
					}
					return run.Status == protocol.RunStatusCompleted || run.Status == protocol.RunStatusFailed
				}, "the turn did not end")
				return run
			}
			turn(1)
			_ = eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})
			before := len(adapter.RecordedRequests())
			adapter.mu.Lock()
			adapter.failTurn = c.failures
			adapter.mu.Unlock()
			if run := turn(2); run.Status != c.status {
				t.Errorf("the turn ended as %s (%s)", run.Status, run.Error)
			}
			var got []string
			for _, req := range adapter.RecordedRequests()[before:] {
				got = append(got, req.ProviderSessionID)
			}
			if !slices.Equal(got, c.resumes) {
				t.Errorf("sessions resumed %q, want %q", got, c.resumes)
			}
			// As after another restart of the agent.
			_ = eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: th.ID, Teardown: true})
			if got := eng.latestProviderSessionID(ctx, th.ID, provider.MockDriverID); got != c.next {
				t.Errorf("the next turn resumes %q, want %q", got, c.next)
			}
		})
	}
}

func TestEngine_MCPConfigInjectionAndCleanup(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	mock := provider.NewMockAdapter()
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	projA, _ := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "ProjA", RootPath: t.TempDir()})
	projB, _ := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "ProjB", RootPath: t.TempDir()})

	srvGlobal, err := st.UpsertMCPServer(ctx, protocol.MCPServer{
		Name:      "fs-mcp",
		Scope:     "global",
		Transport: protocol.MCPTransportStdio,
		Command:   "/usr/local/bin/mcp-fs",
		Args:      []string{"--readonly"},
		Env:       map[string]string{"LOG_LEVEL": "debug"},
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer global: %v", err)
	}
	srvProjA, err := st.UpsertMCPServer(ctx, protocol.MCPServer{
		Name:      "linear-http",
		Scope:     "project",
		ProjectID: projA.ID,
		Transport: protocol.MCPTransportHTTP,
		URL:       "http://127.0.0.1:8080/mcp",
		Headers:   map[string]string{"Authorization": "Bearer secret"},
		Enabled:   true,
	})
	if err != nil {
		t.Fatalf("UpsertMCPServer projA: %v", err)
	}
	_, _ = st.UpsertMCPServer(ctx, protocol.MCPServer{
		Name:      "disabled-mcp",
		Scope:     "global",
		Transport: protocol.MCPTransportStdio,
		Command:   "/bin/false",
		Enabled:   false,
	})
	_, _ = st.UpsertMCPServer(ctx, protocol.MCPServer{
		Name:      "other-proj-mcp",
		Scope:     "project",
		ProjectID: projB.ID,
		Transport: protocol.MCPTransportSSE,
		URL:       "http://127.0.0.1:9090/sse",
		Enabled:   true,
	})

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "MCP Thread",
		ProjectID:  projA.ID,
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "mcp-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "check mcp"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		cur, _ := st.GetThread(ctx, th.ID)
		return cur.Status == protocol.ThreadStatusIdle && len(mock.Sessions()) >= 1
	}, "turn 1 did not settle")

	sess1 := mock.Sessions()[0]
	mcpPath := sess1.Request().MCPConfigPath
	wantPath := filepath.Join(st.DataDir(), "mcp-configs", th.ID+".json")
	if mcpPath != wantPath {
		t.Fatalf("expected MCPConfigPath %q, got %q", wantPath, mcpPath)
	}

	raw, err := os.ReadFile(mcpPath)
	if err != nil {
		t.Fatalf("read generated MCP config: %v", err)
	}
	var cfg struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal MCP config: %v", err)
	}
	if len(cfg.MCPServers) != 4 {
		t.Fatalf("expected built-in nova + nova-browser + 2 enabled matching MCP servers (4 total), got %+v", cfg.MCPServers)
	}
	if _, ok := cfg.MCPServers["nova"]; !ok {
		t.Fatalf("expected built-in nova MCP server in Claude config, got %+v", cfg.MCPServers)
	}
	if _, ok := cfg.MCPServers["nova-browser"]; !ok {
		t.Fatalf("expected built-in nova-browser MCP server in Claude config, got %+v", cfg.MCPServers)
	}
	if cfg.MCPServers["fs-mcp"]["command"] != "/usr/local/bin/mcp-fs" {
		t.Fatalf("unexpected stdio MCP config: %+v", cfg.MCPServers["fs-mcp"])
	}
	if cfg.MCPServers["linear-http"]["type"] != "http" || cfg.MCPServers["linear-http"]["url"] != "http://127.0.0.1:8080/mcp" {
		t.Fatalf("unexpected http MCP config: %+v", cfg.MCPServers["linear-http"])
	}
	codexJoined := strings.Join(sess1.Request().CodexMCPArgs, " ")
	for _, wantSub := range []string{
		"mcp_servers.nova.command=",
		"mcp_servers.nova.args=",
		"mcp_servers.nova-browser.command=",
		"mcp_servers.nova-browser.args=",
		"mcp_servers.fs-mcp.command=",
		"mcp_servers.linear-http.url=",
	} {
		if !strings.Contains(codexJoined, wantSub) {
			t.Fatalf("expected CodexMCPArgs to contain %q, got %v", wantSub, sess1.Request().CodexMCPArgs)
		}
	}

	// Disable all user servers -> built-in nova + nova-browser MCP servers remain active for BOTH Claude & Codex,
	// while disabled user servers are removed and trigger a session restart.
	_, _ = st.ToggleMCPServer(ctx, srvGlobal.ID, false)
	_, _ = st.ToggleMCPServer(ctx, srvProjA.ID, false)

	if _, err := eng.SendMessage(ctx, "mcp-2", protocol.MessageSendParams{ThreadID: th.ID, Text: "only builtin nova mcp now"}); err != nil {
		t.Fatalf("SendMessage 2: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		runs, _ := st.ListRuns(ctx, th.ID)
		return len(runs) >= 2 && runs[1].Status == protocol.RunStatusCompleted
	}, "turn 2 did not settle")

	sessions := mock.Sessions()
	if len(sessions) < 2 {
		t.Fatalf("expected session restart after MCP server change, got %d sessions", len(sessions))
	}
	if sessions[1].Request().MCPConfigPath != wantPath {
		t.Fatalf("expected built-in nova MCPConfigPath %q, got %q", wantPath, sessions[1].Request().MCPConfigPath)
	}
	raw2, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read updated MCP config: %v", err)
	}
	var cfg2 struct {
		MCPServers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw2, &cfg2); err != nil {
		t.Fatalf("unmarshal updated MCP config: %v", err)
	}
	if len(cfg2.MCPServers) != 2 || cfg2.MCPServers["nova"] == nil || cfg2.MCPServers["nova-browser"] == nil {
		t.Fatalf("expected only built-in nova + nova-browser servers after disabling user servers, got %+v", cfg2.MCPServers)
	}
	codexJoined2 := strings.Join(sessions[1].Request().CodexMCPArgs, " ")
	if !strings.Contains(codexJoined2, "mcp_servers.nova.command=") || !strings.Contains(codexJoined2, "mcp_servers.nova-browser.command=") || strings.Contains(codexJoined2, "fs-mcp") {
		t.Fatalf("expected only built-in nova + nova-browser in CodexMCPArgs, got %v", sessions[1].Request().CodexMCPArgs)
	}

	// CleanupThreadMCPConfig removes the generated config file cleanly.
	eng.CleanupThreadMCPConfig(th.ID)
	if _, err := os.Stat(wantPath); !os.IsNotExist(err) {
		t.Fatalf("expected MCP config file %q to be deleted on cleanup, stat err=%v", wantPath, err)
	}
}

func TestEngine_CaptainCrewPromptsRulesAndDriveInstructions(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	driveStore := workspace.NewDriveStore(st.DataDir())
	fsSvc := workspace.NewFS(workspace.WithDataDir(st.DataDir()))
	mock := provider.NewMockAdapter()

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		FS:                 fsSvc,
		Drive:              driveStore,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer func() { _ = eng.Shutdown(context.Background()) }()

	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repoDir, ".nova", "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, ".cursor", "rules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".nova", "rules", "style.md"), []byte("Use pure Go without CGO."), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".cursor", "rules", "safety.mdc"), []byte("Never force push main."), 0o644); err != nil {
		t.Fatal(err)
	}

	proj, err := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "Fleet", RootPath: repoDir})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	capThread, err := st.CreateCaptain(ctx, protocol.CaptainCreateParams{
		Title:      "Platform",
		ProjectID:  proj.ID,
		ProviderID: provider.MockDriverID,
		Meta:       protocol.CaptainMeta{Alias: "plat", SystemNote: "Captain-only note: batch merges on Fridays."},
	})
	if err != nil {
		t.Fatalf("CreateCaptain: %v", err)
	}

	// Create Captain Drive volume with AGENTS.md, CREW.md, and NOTES.md.
	vol, err := driveStore.CreateVolume(protocol.DriveScopeCaptain, capThread.ID, "platform-drive")
	if err != nil {
		t.Fatalf("CreateVolume: %v", err)
	}
	if _, _, err := driveStore.Write(vol.ID, "AGENTS.md", []byte("Report PRs and blockers only."), "init"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := driveStore.Write(vol.ID, "CREW.md", []byte("End with a concise handoff summary."), "init"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := driveStore.Write(vol.ID, "NOTES.md", []byte("## Now\n- Ship MCP injection."), "init"); err != nil {
		t.Fatal(err)
	}

	crewThread, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:        "Crew Worker 1",
		ProjectID:    proj.ID,
		CaptainID:    capThread.ID,
		WorktreePath: repoDir,
	})
	if err != nil {
		t.Fatalf("CreateThread crew: %v", err)
	}

	// Captain preview: base Nova prompt + Captain role prompt + .nova/rules + .cursor/rules + Captain Drive docs.
	capPreview, err := eng.BuildContextPreview(ctx, capThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview captain: %v", err)
	}
	for _, want := range []string{
		"Glitched Nova Workspace & Built-in MCP Tools",
		"Captain Orchestration Role",
		"crew_spawn",
		"clarify_questions",
		"tool_search",
		"tool_call",
		"thread_read_item",
		"show_visual",
		"html_preview",
		"html_render",
		"show_image",
		"Needs you",
		"Use pure Go without CGO.",
		"Never force push main.",
		"Report PRs and blockers only.",
		"End with a concise handoff summary.",
		"Ship MCP injection.",
		"Captain-only note: batch merges on Fridays.",
	} {
		if !strings.Contains(capPreview.SystemPrompt, want) {
			t.Fatalf("captain SystemPrompt missing %q:\n%s", want, capPreview.SystemPrompt)
		}
	}

	// Crew preview: base Nova prompt + Crew role prompt (naming Platform + message_agent) + Drive CREW.md only.
	crewPreview, err := eng.BuildContextPreview(ctx, crewThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview crew: %v", err)
	}
	for _, want := range []string{
		"Glitched Nova Workspace & Built-in MCP Tools",
		"Crew Worker Role",
		"Platform",
		"message_agent",
		"End with a concise handoff summary.",
	} {
		if !strings.Contains(crewPreview.SystemPrompt, want) {
			t.Fatalf("crew SystemPrompt missing %q:\n%s", want, crewPreview.SystemPrompt)
		}
	}
	for _, unwanted := range []string{
		"Report PRs and blockers only.",
		"Ship MCP injection.",
		"Captain-only note: batch merges on Fridays.",
	} {
		if strings.Contains(crewPreview.SystemPrompt, unwanted) {
			t.Fatalf("crew SystemPrompt leaked Captain-only %q:\n%s", unwanted, crewPreview.SystemPrompt)
		}
	}

	// Custom Captain & Crew prompt overrides in preferences replace the built-in role prompts.
	if _, err := st.UpdatePreferences(ctx, []byte(`{"captainPrompt":"Custom Captain Directive: coordinate release trains strictly.","crewPrompt":"Custom Crew Directive: always include benchmark timings."}`)); err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}

	customCapPreview, err := eng.BuildContextPreview(ctx, capThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview custom captain: %v", err)
	}
	if !strings.Contains(customCapPreview.SystemPrompt, "Custom Captain Directive: coordinate release trains strictly.") {
		t.Fatalf("expected custom captain prompt in SystemPrompt:\n%s", customCapPreview.SystemPrompt)
	}
	if strings.Contains(customCapPreview.SystemPrompt, "## Captain Orchestration Role") {
		t.Fatalf("expected built-in captain role header replaced when custom prompt is set:\n%s", customCapPreview.SystemPrompt)
	}

	customCrewPreview, err := eng.BuildContextPreview(ctx, crewThread.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview custom crew: %v", err)
	}
	if !strings.Contains(customCrewPreview.SystemPrompt, "Custom Crew Directive: always include benchmark timings.") {
		t.Fatalf("expected custom crew prompt in SystemPrompt:\n%s", customCrewPreview.SystemPrompt)
	}
	if strings.Contains(customCrewPreview.SystemPrompt, "## Crew Worker Role") {
		t.Fatalf("expected built-in crew role header replaced when custom prompt is set:\n%s", customCrewPreview.SystemPrompt)
	}
}

func TestEngine_MemoryAndInstructionsPromptInjection(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	memStore := workspace.NewMemoryStore(st.DataDir())
	fsSvc := workspace.NewFS(workspace.WithDataDir(st.DataDir()))
	mock := provider.NewMockAdapter()

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		FS:                 fsSvc,
		Memory:             memStore,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	wsDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte("Workspace rule: always use table-driven tests."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "CLAUDE.md"), []byte("Claude note: prefer minimal diffs."), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.DataDir(), "AGENTS.md"), []byte("Global rule: concise replies."), 0o600); err != nil {
		t.Fatal(err)
	}

	projA, _ := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "ProjA", RootPath: wsDir})
	projB, _ := st.CreateProject(ctx, protocol.ProjectCreateParams{Name: "ProjB", RootPath: t.TempDir()})

	// Save active user, project_user, project memories + forgotten memory + other project memory.
	if _, err := memStore.Save(protocol.MemorySaveParams{
		Scope: protocol.MemoryScopeUser,
		Title: "Go Style",
		Body:  "Prefer stdlib over extra deps.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := memStore.Save(protocol.MemorySaveParams{
		Scope:     protocol.MemoryScopeProjectUser,
		ProjectID: projA.ID,
		Title:     "Local Port",
		Body:      "Dev server runs on port 4321.",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveMemoryTopic(ctx, protocol.MemorySaveParams{
		Scope:     protocol.MemoryScopeProject,
		ProjectID: projA.ID,
		Title:     "DB Schema",
		Body:      "SQLite WAL mode is enabled.",
	}); err != nil {
		t.Fatal(err)
	}
	forgotten, err := memStore.Save(protocol.MemorySaveParams{
		Scope: protocol.MemoryScopeUser,
		Title: "Forgotten Secret",
		Body:  "DO_NOT_INJECT_FORGOTTEN",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memStore.Forget(forgotten.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := memStore.Save(protocol.MemorySaveParams{
		Scope:     protocol.MemoryScopeProject,
		ProjectID: projB.ID,
		Title:     "Other Project",
		Body:      "DO_NOT_INJECT_OTHER_PROJECT",
	}); err != nil {
		t.Fatal(err)
	}

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:        "Memory Thread",
		ProjectID:    projA.ID,
		WorktreePath: wsDir,
		ProviderID:   provider.MockDriverID,
		ModelID:      "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	preview, err := eng.BuildContextPreview(ctx, th.ID)
	if err != nil {
		t.Fatalf("BuildContextPreview: %v", err)
	}
	if preview.MemoryCount != 3 {
		t.Fatalf("expected MemoryCount=3 (user + project_user + project), got %d", preview.MemoryCount)
	}

	if _, err := eng.SendMessage(ctx, "mem-1", protocol.MessageSendParams{ThreadID: th.ID, Text: "hello"}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		cur, _ := st.GetThread(ctx, th.ID)
		return cur.Status == protocol.ThreadStatusIdle && len(mock.Sessions()) >= 1
	}, "turn did not settle")

	sp := mock.Sessions()[0].Request().SystemPrompt
	for _, want := range []string{
		"Workspace rule: always use table-driven tests.",
		"Claude note: prefer minimal diffs.",
		"Global rule: concise replies.",
		"Prefer stdlib over extra deps.",
		"Dev server runs on port 4321.",
		"SQLite WAL mode is enabled.",
	} {
		if !strings.Contains(sp, want) {
			t.Fatalf("expected SystemPrompt to contain %q, got:\n%s", want, sp)
		}
	}
	for _, forbidden := range []string{"DO_NOT_INJECT_FORGOTTEN", "DO_NOT_INJECT_OTHER_PROJECT"} {
		if strings.Contains(sp, forbidden) {
			t.Fatalf("SystemPrompt leaked forbidden memory %q:\n%s", forbidden, sp)
		}
	}
}

func TestEngine_AttachmentBlobResolutionAndForkRollbackHints(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	drive := workspace.NewDriveStore(st.DataDir())
	mock := provider.NewMockAdapter()
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		Drive:              drive,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Attach Thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	// Save attachment blob in DriveStore, persist in SQLite WITHOUT LocalPath
	// and with generic MIME type to confirm Engine resolves BlobPath + image/png!
	pngBytes := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}
	saved, err := drive.SaveAttachment(th.ID, "ui-shot.png", "", pngBytes)
	if err != nil {
		t.Fatalf("SaveAttachment: %v", err)
	}
	saved.LocalPath = ""
	saved.MimeType = "application/octet-stream"
	persisted, err := st.CreateAttachment(ctx, saved)
	if err != nil {
		t.Fatalf("CreateAttachment: %v", err)
	}

	if _, err := eng.SendMessage(ctx, "att-1", protocol.MessageSendParams{
		ThreadID:      th.ID,
		Text:          "Look at this screenshot",
		AttachmentIDs: []string{persisted.ID},
	}); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		cur, _ := st.GetThread(ctx, th.ID)
		return cur.Status == protocol.ThreadStatusIdle && len(mock.Sessions()) >= 1
	}, "attachment turn did not settle")

	turns := mock.Sessions()[0].SentTurns()
	if len(turns) != 1 || len(turns[0].Attachments) != 1 {
		t.Fatalf("expected 1 resolved attachment in TurnInput, got %+v", turns)
	}
	gotAtt := turns[0].Attachments[0]
	wantBlob := drive.BlobPath(persisted.SHA256)
	if gotAtt.Path != wantBlob {
		t.Fatalf("expected resolved BlobPath %q, got %q", wantBlob, gotAtt.Path)
	}
	if gotAtt.MimeType != "image/png" {
		t.Fatalf("expected resolved MimeType image/png, got %q", gotAtt.MimeType)
	}

	// Verify ForkThread & RollbackThread emit CDC hints cleanly.
	sub := eng.Hub().Subscribe(EventFilter{})
	defer sub.Close()

	forked, err := eng.ForkThread(ctx, "fork-1", protocol.ThreadForkParams{ThreadID: th.ID, Title: "Forked Copy"})
	if err != nil {
		t.Fatalf("ForkThread: %v", err)
	}
	if forked.ParentThreadID != th.ID {
		t.Fatalf("expected forked parent %q, got %q", th.ID, forked.ParentThreadID)
	}
	// Late delta events from the settled attachment turn can still arrive on the
	// new subscription, so skip anything that isn't the fork's thread hint.
	forkDeadline := time.After(2 * time.Second)
	for sawFork := false; !sawFork; {
		select {
		case ev := <-sub.Events():
			sawFork = ev.Type == protocol.RealtimeHint && ev.Hint != nil && ev.Hint.Table == protocol.TableThreads && ev.Hint.EntityID == forked.ID
		case <-forkDeadline:
			t.Fatalf("expected TableThreads insert hint for fork %q", forked.ID)
		}
	}

	cp, err := st.CreateCheckpoint(ctx, protocol.Checkpoint{
		ThreadID:  th.ID,
		TurnIndex: 1,
		TreeSHA:   "deadbeef",
		BaseSHA:   "cafebabe",
	})
	if err != nil {
		t.Fatalf("CreateCheckpoint: %v", err)
	}
	if _, err := eng.RollbackThread(ctx, "rb-1", protocol.ThreadRollbackParams{
		ThreadID:     th.ID,
		CheckpointID: cp.ID,
	}); err != nil {
		t.Fatalf("RollbackThread: %v", err)
	}
	sawCP, sawTD, sawThr := false, false, false
	deadline := time.After(2 * time.Second)
	for !(sawCP && sawTD && sawThr) {
		select {
		case e := <-sub.Events():
			if e.Type == protocol.RealtimeHint && e.Hint != nil {
				switch e.Hint.Table {
				case protocol.TableCheckpoints:
					sawCP = true
				case protocol.TableTurnDiffs:
					sawTD = true
				case protocol.TableThreads:
					sawThr = true
				}
			}
		case <-deadline:
			t.Fatalf("missing rollback CDC hints: checkpoints=%v turnDiffs=%v threads=%v", sawCP, sawTD, sawThr)
		}
	}
}

type failingProviderAdapter struct {
	driverID    string
	startErr    error
	fatalErrMsg string
}

func (a *failingProviderAdapter) DriverID() string { return a.driverID }
func (a *failingProviderAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true}
}
func (a *failingProviderAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{ID: a.driverID, Available: a.startErr == nil, Capabilities: a.Capabilities()}, nil
}
func (a *failingProviderAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{{ID: a.driverID + "-default", ProviderID: a.driverID, Name: "Default", Enabled: true}}, nil
}
func (a *failingProviderAdapter) StartSession(_ context.Context, _ provider.SessionRequest, _ *provider.TurnControl) (provider.Session, error) {
	if a.startErr != nil {
		return nil, a.startErr
	}
	return &fatalErrorSession{
		errMsg: a.fatalErrMsg,
		events: make(chan provider.AgentEvent, 8),
	}, nil
}

type fatalErrorSession struct {
	errMsg    string
	events    chan provider.AgentEvent
	closeOnce sync.Once
}

func (s *fatalErrorSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *fatalErrorSession) ProviderSessionID() string          { return "fatal-sess" }
func (s *fatalErrorSession) Close() error {
	s.closeOnce.Do(func() { close(s.events) })
	return nil
}
func (s *fatalErrorSession) StopTurn(context.Context) error                              { return nil }
func (s *fatalErrorSession) Steer(context.Context, string, string, []provider.TurnAttachment) error { return provider.ErrUnsupported }
func (s *fatalErrorSession) RespondRequest(context.Context, string, map[string]any) error { return nil }
func (s *fatalErrorSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	go func() {
		s.events <- provider.AgentEvent{
			Kind:        provider.EventTurnStarted,
			TurnStarted: &provider.TurnStartedEvent{TurnID: input.TurnID, MessageID: input.MessageID},
		}
		s.events <- provider.AgentEvent{
			Kind: provider.EventError,
			Error: &provider.ErrorEvent{
				Code:    "invalid_argument",
				Message: s.errMsg,
				Fatal:   true,
			},
		}
	}()
	return nil
}

func TestEngine_ImmediateRunFailurePersistsErrorMessageAndEmitsHint(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	const startErrText = "provider binary not available: agy not found in PATH"
	const fatalErrText = "INVALID_ARGUMENT (code 400): bad tool schema"

	reg := provider.NewRegistry()
	reg.Register(&failingProviderAdapter{
		driverID: "agy-missing",
		startErr: errors.New(startErrText),
	})
	reg.Register(&failingProviderAdapter{
		driverID:    "agy-fatal",
		fatalErrMsg: fatalErrText,
	})

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// Case 1: Immediate StartSession failure (failRunImmediately path).
	th1, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Missing Binary Captain",
		ProviderID: "agy-missing",
		ModelID:    "agy-missing-default",
	})
	if err != nil {
		t.Fatalf("CreateThread th1: %v", err)
	}

	sub1 := eng.Hub().Subscribe(EventFilter{ThreadID: th1.ID})
	defer sub1.Close()

	sendRes1, err := eng.SendMessage(ctx, "fail-immediate-1", protocol.MessageSendParams{
		ThreadID: th1.ID,
		Text:     "Start captain",
	})
	if err != nil {
		t.Fatalf("SendMessage th1: %v", err)
	}

	var (
		sawMsgHint1   bool
		sawTextDelta1 bool
		sawTurnEnd1   bool
		sawRunEnd1    bool
		errMsgID1     string
	)
	deadline1 := time.After(3 * time.Second)
	for !(sawMsgHint1 && sawTextDelta1 && sawTurnEnd1 && sawRunEnd1) {
		select {
		case ev := <-sub1.Events():
			if ev.Type == protocol.RealtimeHint && ev.Hint != nil &&
				ev.Hint.Table == protocol.TableMessages &&
				ev.Hint.Scopes.RunID == sendRes1.Run.ID &&
				ev.Hint.EntityID != sendRes1.Message.ID {
				sawMsgHint1 = true
				errMsgID1 = ev.Hint.EntityID
			}
			if ev.Type == protocol.RealtimeDelta && ev.Delta != nil {
				switch ev.Delta.Kind {
				case protocol.DeltaTextDelta:
					if ev.Delta.Text != nil && strings.Contains(ev.Delta.Text.Delta, startErrText) {
						sawTextDelta1 = true
					}
				case protocol.DeltaTurnEnd:
					if ev.Delta.TurnEnd != nil && ev.Delta.TurnEnd.Outcome == "error" {
						sawTurnEnd1 = true
					}
				case protocol.DeltaRunEnd:
					if ev.Delta.RunEnd != nil && ev.Delta.RunEnd.Status == protocol.RunStatusFailed {
						sawRunEnd1 = true
					}
				}
			}
		case <-deadline1:
			t.Fatalf("timed out waiting for failRunImmediately events: msgHint=%v textDelta=%v turnEnd=%v runEnd=%v",
				sawMsgHint1, sawTextDelta1, sawTurnEnd1, sawRunEnd1)
		}
	}

	gotTh1, err := st.GetThread(ctx, th1.ID)
	if err != nil {
		t.Fatalf("GetThread th1: %v", err)
	}
	if gotTh1.Status != protocol.ThreadStatusError {
		t.Fatalf("thread status = %q, want %q", gotTh1.Status, protocol.ThreadStatusError)
	}
	gotRun1, err := st.GetRun(ctx, sendRes1.Run.ID)
	if err != nil {
		t.Fatalf("GetRun th1: %v", err)
	}
	if gotRun1.Status != protocol.RunStatusFailed {
		t.Fatalf("run status = %q, want %q", gotRun1.Status, protocol.RunStatusFailed)
	}

	msgs1, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th1.ID, Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages th1: %v", err)
	}
	var foundErrMsg1 *protocol.Message
	for i := range msgs1.Messages {
		m := &msgs1.Messages[i]
		if m.Role == protocol.RoleAssistant && m.RunID == sendRes1.Run.ID {
			foundErrMsg1 = m
			break
		}
	}
	if foundErrMsg1 == nil {
		t.Fatalf("expected persisted assistant error message for run %s, got messages: %+v", sendRes1.Run.ID, msgs1.Messages)
	}
	if foundErrMsg1.ID != errMsgID1 {
		t.Fatalf("TableMessages hint entityId = %q, persisted error msg id = %q", errMsgID1, foundErrMsg1.ID)
	}
	if foundErrMsg1.Status != "error" {
		t.Fatalf("assistant error message status = %q, want \"error\"", foundErrMsg1.Status)
	}
	wantText1 := "⚠ " + startErrText
	if foundErrMsg1.Text != wantText1 {
		t.Fatalf("assistant error message text = %q, want %q", foundErrMsg1.Text, wantText1)
	}

	// Case 2: Fatal provider EventError before any assistant text (settleTurnTerminal path).
	th2, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Fatal EventError Thread",
		ProviderID: "agy-fatal",
		ModelID:    "agy-fatal-default",
	})
	if err != nil {
		t.Fatalf("CreateThread th2: %v", err)
	}

	sub2 := eng.Hub().Subscribe(EventFilter{ThreadID: th2.ID})
	defer sub2.Close()

	sendRes2, err := eng.SendMessage(ctx, "fail-fatal-2", protocol.MessageSendParams{
		ThreadID: th2.ID,
		Text:     "Run tool call",
	})
	if err != nil {
		t.Fatalf("SendMessage th2: %v", err)
	}

	var sawMsgHint2, sawRunEnd2 bool
	deadline2 := time.After(3 * time.Second)
	for !(sawMsgHint2 && sawRunEnd2) {
		select {
		case ev := <-sub2.Events():
			if ev.Type == protocol.RealtimeHint && ev.Hint != nil &&
				ev.Hint.Table == protocol.TableMessages &&
				ev.Hint.Scopes.RunID == sendRes2.Run.ID &&
				ev.Hint.EntityID != sendRes2.Message.ID {
				sawMsgHint2 = true
			}
			if ev.Type == protocol.RealtimeDelta && ev.Delta != nil &&
				ev.Delta.Kind == protocol.DeltaRunEnd &&
				ev.Delta.RunEnd != nil && ev.Delta.RunEnd.Status == protocol.RunStatusFailed {
				sawRunEnd2 = true
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for fatal EventError settlement: msgHint=%v runEnd=%v", sawMsgHint2, sawRunEnd2)
		}
	}

	msgs2, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th2.ID, Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages th2: %v", err)
	}
	var foundErrMsg2 *protocol.Message
	for i := range msgs2.Messages {
		m := &msgs2.Messages[i]
		if m.Role == protocol.RoleAssistant && m.RunID == sendRes2.Run.ID {
			foundErrMsg2 = m
			break
		}
	}
	if foundErrMsg2 == nil {
		t.Fatalf("expected persisted assistant error message for run %s, got %+v", sendRes2.Run.ID, msgs2.Messages)
	}
	if foundErrMsg2.Status != "error" || foundErrMsg2.Text != "⚠ "+fatalErrText {
		t.Fatalf("fatal error message = {status:%q text:%q}, want {status:\"error\" text:%q}",
			foundErrMsg2.Status, foundErrMsg2.Text, "⚠ "+fatalErrText)
	}
}

func TestEngine_PersistentClarifySurvivesRestart(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Persistent Clarify Thread"})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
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

	clarifyReq, err := eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{
		ThreadID: th.ID,
		Kind:     protocol.RequestKindClarify,
		Title:    "Pick rollout window",
	})
	if err != nil {
		t.Fatalf("CreateRuntimeRequest clarify: %v", err)
	}
	permReq, err := eng.CreateRuntimeRequest(ctx, protocol.RequestCreateParams{
		ThreadID: th.ID,
		Kind:     protocol.RequestKindPermission,
		Title:    "Run bash command",
	})
	if err != nil {
		t.Fatalf("CreateRuntimeRequest permission: %v", err)
	}

	if _, err := eng.RecoverOnBoot(ctx); err != nil {
		t.Fatalf("RecoverOnBoot: %v", err)
	}

	gotClarify, err := st.GetRuntimeRequest(ctx, clarifyReq.ID)
	if err != nil {
		t.Fatalf("GetRuntimeRequest clarify: %v", err)
	}
	if gotClarify.Status != protocol.RequestStatusPending {
		t.Fatalf("expected clarify request to remain pending after restart, got %s", gotClarify.Status)
	}

	gotPerm, err := st.GetRuntimeRequest(ctx, permReq.ID)
	if err != nil {
		t.Fatalf("GetRuntimeRequest permission: %v", err)
	}
	if gotPerm.Status != protocol.RequestStatusDismissed {
		t.Fatalf("expected permission request to be dismissed after restart, got %s", gotPerm.Status)
	}

	gotThread, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	if !gotThread.NeedsAttention || gotThread.Status != protocol.ThreadStatusWaiting {
		t.Fatalf("expected thread to retain NeedsAttention=true and Status=waiting after restart, got NeedsAttention=%v Status=%s",
			gotThread.NeedsAttention, gotThread.Status)
	}
}

func TestEngine_PromptSuggestionsLRUAndLifecycle(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	mock := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks:       []string{"Implemented auth handler."},
			PromptSuggestion: "Run go test ./internal/auth/...",
		},
		provider.MockTurnScript{
			TextChunks:       []string{"Tests pass."},
			PromptSuggestion: "Commit the changes",
		},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// 1. Thread eligibility rules.
	if !isPromptSuggestionEligible(protocol.Thread{Kind: protocol.ThreadKindThread}) {
		t.Fatal("expected ThreadKindThread eligible")
	}
	if !isPromptSuggestionEligible(protocol.Thread{Kind: protocol.ThreadKindCaptain}) {
		t.Fatal("expected ThreadKindCaptain eligible")
	}
	if !isPromptSuggestionEligible(protocol.Thread{Kind: protocol.ThreadKindSideThread}) {
		t.Fatal("expected ThreadKindSideThread eligible")
	}
	if !isPromptSuggestionEligible(protocol.Thread{}) {
		t.Fatal("expected empty ThreadKind eligible")
	}
	if isPromptSuggestionEligible(protocol.Thread{Kind: protocol.ThreadKindSubagent}) {
		t.Fatal("expected ThreadKindSubagent ineligible")
	}
	if isPromptSuggestionEligible(protocol.Thread{Kind: protocol.ThreadKindAutomation}) {
		t.Fatal("expected ThreadKindAutomation ineligible")
	}
	if isPromptSuggestionEligible(protocol.Thread{Kind: protocol.ThreadKindThread, Archived: true}) {
		t.Fatal("expected archived thread ineligible")
	}

	// 2. Bounded LRU cap of 256 (oldest entries evicted).
	for i := 0; i < 300; i++ {
		eng.SetPromptSuggestion(fmt.Sprintf("lru_thr_%03d", i), "run_x", fmt.Sprintf("Next step %d", i))
	}
	if got := eng.GetPromptSuggestion("lru_thr_000"); got != nil {
		t.Fatalf("expected oldest LRU entry lru_thr_000 to be evicted, got %+v", got)
	}
	if got := eng.GetPromptSuggestion("lru_thr_043"); got != nil {
		t.Fatalf("expected lru_thr_043 to be evicted, got %+v", got)
	}
	if got := eng.GetPromptSuggestion("lru_thr_044"); got == nil || got.Text != "Next step 44" {
		t.Fatalf("expected lru_thr_044 retained at LRU boundary, got %+v", got)
	}
	if got := eng.GetPromptSuggestion("lru_thr_299"); got == nil || got.Text != "Next step 299" {
		t.Fatalf("expected newest entry lru_thr_299 retained, got %+v", got)
	}
	// Clear LRU entries before live turn assertions.
	eng.SetPromptSuggestionsEnabled(false)
	eng.SetPromptSuggestionsEnabled(true)

	// 3. Live turn on a standard thread emits DeltaPromptSuggestion and caches it.
	sub := eng.Hub().Subscribe(EventFilter{
		DeltasOnly: true,
		Kinds:      map[protocol.DeltaKind]bool{protocol.DeltaPromptSuggestion: true},
	})
	defer sub.Close()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "Auth Feature",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	res1, err := eng.SendMessage(ctx, "ps-1", protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Add auth middleware",
	})
	if err != nil {
		t.Fatalf("SendMessage 1: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sug := eng.GetPromptSuggestion(th.ID)
		return sug != nil && sug.Text == "Run go test ./internal/auth/..."
	}, "expected prompt suggestion after turn 1")

	sug1 := eng.GetPromptSuggestion(th.ID)
	if sug1.RunID != res1.Run.ID {
		t.Fatalf("suggestion RunID = %q, want %q", sug1.RunID, res1.Run.ID)
	}

	// Verify DeltaPromptSuggestion arrived on EventPubSub.
	select {
	case ev := <-sub.Events():
		if ev.Delta == nil || ev.Delta.Kind != protocol.DeltaPromptSuggestion || ev.Delta.PromptSuggestion == nil || ev.Delta.PromptSuggestion.Text != "Run go test ./internal/auth/..." {
			t.Fatalf("unexpected prompt suggestion delta: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for DeltaPromptSuggestion")
	}

	// Verify Subagent threads launch with PromptSuggestions=false and never store suggestions.
	subTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindSubagent,
		Title:      "Subagent Worker",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-sonnet",
	})
	if err != nil {
		t.Fatalf("CreateThread subagent: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "ps-sub", protocol.MessageSendParams{ThreadID: subTh.ID, Text: "scan files"}); err != nil {
		t.Fatalf("SendMessage subagent: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		cur, _ := st.GetThread(ctx, subTh.ID)
		return cur.Status == protocol.ThreadStatusIdle
	}, "subagent turn did not settle")
	if got := eng.GetPromptSuggestion(subTh.ID); got != nil {
		t.Fatalf("expected no prompt suggestion for subagent thread, got %+v", got)
	}
	for _, s := range mock.Sessions() {
		if s.Request().ThreadID == subTh.ID && s.Request().PromptSuggestions {
			t.Fatalf("expected SessionRequest.PromptSuggestions == false for subagent")
		}
	}

	// 4. CompactThread clears cached prompt suggestion.
	if err := eng.CompactThread(ctx, "compact-1", protocol.ThreadCompactParams{ThreadID: th.ID}); err != nil {
		t.Fatalf("CompactThread: %v", err)
	}
	if got := eng.GetPromptSuggestion(th.ID); got != nil {
		t.Fatalf("expected CompactThread to clear prompt suggestion, got %+v", got)
	}

	// Compacting ends the live session; the next turn begins one.
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "go on"}, 2)

	// 5. Disabling globally clears cached suggestions, emits empty delta, and notifies live sessions.
	eng.SetPromptSuggestion(th.ID, res1.Run.ID, "Will be cleared on disable")
	eng.SetPromptSuggestionsEnabled(false)
	if got := eng.GetPromptSuggestion(th.ID); got != nil {
		t.Fatalf("expected nil suggestion after disabling globally, got %+v", got)
	}
	if all := mock.Sessions(); all[len(all)-1].Request().ThreadID != th.ID || all[len(all)-1].PromptSuggestionsEnabled() {
		t.Fatalf("expected live session PromptSuggestionsEnabled() == false after disable")
	}
	// Drain until we see an empty clearing delta for th.ID.
	sawClear := false
	clearDeadline := time.After(2 * time.Second)
	for !sawClear {
		select {
		case ev := <-sub.Events():
			if ev.Delta != nil && ev.Delta.PromptSuggestion != nil && ev.Delta.PromptSuggestion.ThreadID == th.ID && ev.Delta.PromptSuggestion.Text == "" {
				sawClear = true
			}
		case <-clearDeadline:
			t.Fatal("timed out waiting for empty clearing DeltaPromptSuggestion")
		}
	}
	eng.SetPromptSuggestionsEnabled(true)

	// 6. RollbackThread clears cached prompt suggestion.
	cp, err := st.CreateCheckpoint(ctx, protocol.Checkpoint{
		ThreadID:  th.ID,
		RunID:     res1.Run.ID,
		TurnIndex: 1,
		TreeSHA:   "abc",
		BaseSHA:   "def",
	})
	if err != nil {
		t.Fatalf("CreateCheckpoint: %v", err)
	}
	eng.SetPromptSuggestion(th.ID, res1.Run.ID, "After checkpoint")
	if _, err := eng.RollbackThread(ctx, "rb-1", protocol.ThreadRollbackParams{ThreadID: th.ID, CheckpointID: cp.ID}); err != nil {
		t.Fatalf("RollbackThread: %v", err)
	}
	if got := eng.GetPromptSuggestion(th.ID); got != nil {
		t.Fatalf("expected RollbackThread to clear prompt suggestion, got %+v", got)
	}
}

type nonNativeFallbackAdapter struct {
	mu       sync.Mutex
	models   []protocol.ModelInfo
	requests []provider.SessionRequest
	turns    []provider.TurnInput
	replies  []string
	nextIdx  int
}

func (a *nonNativeFallbackAdapter) DriverID() string { return provider.AntigravityDriverID }
func (a *nonNativeFallbackAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{
		Streaming:         true,
		ResumeSession:     true,
		PromptSuggestions: false, // Triggers orchestrator fallback predictor
	}
}
func (a *nonNativeFallbackAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{
		ID:            provider.AntigravityDriverID,
		Name:          "Antigravity",
		Available:     true,
		Authenticated: true,
		Capabilities:  a.Capabilities(),
	}, nil
}
func (a *nonNativeFallbackAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]protocol.ModelInfo, len(a.models))
	copy(out, a.models)
	return out, nil
}
func (a *nonNativeFallbackAdapter) StartSession(_ context.Context, req provider.SessionRequest, _ *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	a.requests = append(a.requests, req)
	a.mu.Unlock()
	s := &nonNativeFallbackSession{
		adapter: a,
		req:     req,
		events:  make(chan provider.AgentEvent, 16),
	}
	s.events <- provider.AgentEvent{
		Kind: provider.EventSessionStarted,
		SessionStarted: &provider.SessionStartedEvent{
			ProviderID:        provider.AntigravityDriverID,
			ProviderSessionID: "acp_sess",
		},
	}
	return s, nil
}

type nonNativeFallbackSession struct {
	adapter   *nonNativeFallbackAdapter
	req       provider.SessionRequest
	events    chan provider.AgentEvent
	closeOnce sync.Once
}

func (s *nonNativeFallbackSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *nonNativeFallbackSession) ProviderSessionID() string          { return "acp_sess" }
func (s *nonNativeFallbackSession) Close() error {
	s.closeOnce.Do(func() { close(s.events) })
	return nil
}
func (s *nonNativeFallbackSession) StopTurn(context.Context) error                              { return nil }
func (s *nonNativeFallbackSession) Steer(context.Context, string, string, []provider.TurnAttachment) error { return provider.ErrUnsupported }
func (s *nonNativeFallbackSession) RespondRequest(context.Context, string, map[string]any) error { return nil }
func (s *nonNativeFallbackSession) SendTurn(_ context.Context, input provider.TurnInput) error {
	s.adapter.mu.Lock()
	s.adapter.turns = append(s.adapter.turns, input)
	reply := "ok"
	if s.adapter.nextIdx < len(s.adapter.replies) {
		reply = s.adapter.replies[s.adapter.nextIdx]
	}
	s.adapter.nextIdx++
	s.adapter.mu.Unlock()

	go func() {
		s.events <- provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: reply},
		}
		s.events <- provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		}
	}()
	return nil
}

func TestEngine_PromptSuggestionsFallbackPredictorForNonNativeProvider(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	acpMock := &nonNativeFallbackAdapter{
		models: []protocol.ModelInfo{
			{ID: "gemini-2.5-pro", ProviderID: provider.AntigravityDriverID, Name: "Gemini 2.5 Pro", Enabled: true},
			{ID: "gemini-2.5-flash", ProviderID: provider.AntigravityDriverID, Name: "Gemini 2.5 Flash", Enabled: true},
		},
		replies: []string{
			"Finished refactoring the API client.", // Turn 1 main thread reply
			`"Run the integration tests"`,          // Turn 1 fallback prediction
			"All 3 crew workers finished.",         // Captain turn 1 reply
			"Merge the verified branches",          // Captain fallback prediction
		},
	}

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(acpMock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	// 1. Standard thread triggers ephemeral zero-MCP flash fallback session.
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindThread,
		Title:      "ACP Thread",
		ProviderID: provider.AntigravityDriverID,
		ModelID:    "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "acp-1", protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "Refactor API client",
	}); err != nil {
		t.Fatalf("SendMessage thread: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sug := eng.GetPromptSuggestion(th.ID)
		return sug != nil && sug.Text == "Run the integration tests"
	}, "expected fallback prompt suggestion for ACP thread")

	acpMock.mu.Lock()
	if len(acpMock.requests) < 2 || len(acpMock.turns) < 2 {
		acpMock.mu.Unlock()
		t.Fatalf("expected main + ephemeral fallback session, got reqs=%d turns=%d", len(acpMock.requests), len(acpMock.turns))
	}
	fbReq := acpMock.requests[1]
	fbTurn := acpMock.turns[1]
	acpMock.mu.Unlock()

	if fbReq.Model != "gemini-2.5-flash" {
		t.Fatalf("expected fallback predictor to prefer flash model, got %q", fbReq.Model)
	}
	if fbReq.MCPConfigPath != "" || len(fbReq.CodexMCPArgs) != 0 || fbReq.ProviderSessionID != "" || fbReq.PermissionMode != protocol.PermissionPlan {
		t.Fatalf("expected ephemeral zero-MCP no-resume plan session, got %+v", fbReq)
	}
	if !strings.Contains(fbTurn.Text, provider.PromptSuggestionUserPrompt) || !strings.Contains(fbTurn.Text, "Refactor API client") {
		t.Fatalf("expected user fallback prompt + history, got %q", fbTurn.Text)
	}

	// 2. Captain thread triggers fallback predictor with PromptSuggestionCaptainPrompt.
	capTh, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Kind:       protocol.ThreadKindCaptain,
		Title:      "ACP Captain",
		ProviderID: provider.AntigravityDriverID,
		ModelID:    "gemini-2.5-pro",
	})
	if err != nil {
		t.Fatalf("CreateThread captain: %v", err)
	}
	if _, err := eng.SendMessage(ctx, "acp-cap-1", protocol.MessageSendParams{
		ThreadID: capTh.ID,
		Text:     "Check crew progress",
	}); err != nil {
		t.Fatalf("SendMessage captain: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		sug := eng.GetPromptSuggestion(capTh.ID)
		return sug != nil && sug.Text == "Merge the verified branches"
	}, "expected fallback prompt suggestion for ACP Captain")

	acpMock.mu.Lock()
	capFBTurn := acpMock.turns[len(acpMock.turns)-1]
	capFBReq := acpMock.requests[len(acpMock.requests)-1]
	acpMock.mu.Unlock()

	if !capFBReq.IsCaptain {
		t.Fatalf("expected IsCaptain=true on Captain fallback session")
	}
	if !strings.Contains(capFBTurn.Text, provider.PromptSuggestionCaptainPrompt) {
		t.Fatalf("expected PromptSuggestionCaptainPrompt in Captain fallback turn, got %q", capFBTurn.Text)
	}
}

func TestEditMessageDoesNotDuplicateUserMessage(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)
	mock := provider.NewMockAdapter(
		provider.MockTurnScript{TextChunks: []string{"Reply 1"}, Outcome: "settled"},
		provider.MockTurnScript{TextChunks: []string{"Reply 2"}, Outcome: "settled"},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Edit Thread",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	first, err := eng.SendMessage(ctx, "cmd-edit-1", protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "original prompt",
	})
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		got, err := st.GetThread(ctx, th.ID)
		return err == nil && got.Status == protocol.ThreadStatusIdle && got.ActiveRunID == ""
	}, "turn 1 did not settle")

	edited, err := eng.EditMessage(ctx, "cmd-edit-2", protocol.MessageEditParams{
		ThreadID:  th.ID,
		MessageID: first.Message.ID,
		Text:      "edited prompt",
	})
	if err != nil {
		t.Fatalf("EditMessage: %v", err)
	}
	if edited.Run == nil {
		t.Fatalf("EditMessage returned nil run")
	}
	waitUntil(t, 3*time.Second, func() bool {
		run, err := st.GetRun(ctx, edited.Run.ID)
		if err != nil || run.Status != protocol.RunStatusCompleted {
			return false
		}
		got, err := st.GetThread(ctx, th.ID)
		return err == nil && got.Status == protocol.ThreadStatusIdle && got.ActiveRunID == ""
	}, "turn 2 after EditMessage did not settle")

	msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID, Limit: 50})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	var activeUsers []protocol.Message
	for _, m := range msgs.Messages {
		if m.Role == protocol.RoleUser {
			activeUsers = append(activeUsers, m)
		}
	}
	if len(activeUsers) != 1 {
		t.Fatalf("expected 1 active user message after EditMessage, got %d: %+v", len(activeUsers), activeUsers)
	}
	if activeUsers[0].Text != "edited prompt" || activeUsers[0].ActiveVersion != 2 {
		t.Fatalf("active user message = (text=%q, activeVersion=%d), want (text=%q, activeVersion=2)",
			activeUsers[0].Text, activeUsers[0].ActiveVersion, "edited prompt")
	}
	if activeUsers[0].RunID != edited.Run.ID {
		t.Fatalf("active user message runID = %q, want %q", activeUsers[0].RunID, edited.Run.ID)
	}
}

func TestSettleSupersededRunPreservesNewActiveRunState(t *testing.T) {
	noAck := false
	ctx := context.Background()
	st := openTestStore(t)
	mock := provider.NewMockAdapter(
		provider.MockTurnScript{
			TextChunks: []string{"Before steer.", " Done."},
			StepDelay:  250 * time.Millisecond,
			AckSteers:  &noAck,
		},
		provider.MockTurnScript{
			TextChunks:       []string{"Run B streaming"},
			WaitUntilStopped: true,
		},
	)
	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           provider.NewRegistry(mock),
		EffectPollInterval: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	eng.StartEffectWorkers(ctx)
	defer func() { _ = eng.Shutdown(context.Background()) }()

	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Superseded Active Run",
		ProviderID: provider.MockDriverID,
		ModelID:    "mock-fast",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}

	resA, err := eng.SendMessage(ctx, "cmd-run-a", protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "prompt A",
	})
	if err != nil {
		t.Fatalf("SendMessage runA: %v", err)
	}
	runAID := resA.Run.ID
	waitUntil(t, 3*time.Second, func() bool {
		return streamedText(eng, th.ID) == "Before steer."
	}, "pre-steer text did not stream")
	as := sessionFor(t, eng, th.ID)
	steerAndAwaitWrite(t, ctx, eng, as, th.ID, "Follow up")
	waitUntil(t, 3*time.Second, func() bool {
		return eng.followUpPending(th.ID)
	}, "follow-up was not armed at provider turn end")
	eng.handleProviderEvent(ctx, as, textEvent("api-msg-superseded", "Partial follow-up."))
	if !eng.hasActiveRun(th.ID) {
		t.Fatal("follow-up output did not reopen runA")
	}

	thread, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	resB, err := eng.startTurnLocked(ctx, "cmd-run-b", thread, protocol.MessageSendParams{
		ThreadID: th.ID,
		Text:     "prompt B",
	}, thread.ProviderID, thread.ModelID, thread.Effort, thread.Speed, thread.PermissionMode, nil)
	if err != nil {
		t.Fatalf("startTurnLocked runB: %v", err)
	}
	runBID := resB.Run.ID

	waitUntil(t, 3*time.Second, func() bool {
		runA, errA := st.GetRun(ctx, runAID)
		runB, errB := st.GetRun(ctx, runBID)
		return errA == nil && runA.Status == protocol.RunStatusCompleted &&
			errB == nil && runB.Status == protocol.RunStatusRunning
	}, "runB did not supersede runA")

	got, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread while runB in flight: %v", err)
	}
	if got.Status != protocol.ThreadStatusWorking || got.ActiveRunID != runBID {
		t.Fatalf("thread while runB in flight = (status=%q, activeRunID=%q), want (status=%q, activeRunID=%q)",
			got.Status, got.ActiveRunID, protocol.ThreadStatusWorking, runBID)
	}
}

func newMockEngine(t *testing.T, scripts ...provider.MockTurnScript) (*Engine, *store.Store, *provider.MockAdapter) {
	t.Helper()
	st, mock := openTestStore(t), provider.NewMockAdapter(scripts...)
	eng, err := NewEngine(Config{Store: st, Registry: provider.NewRegistry(mock), EffectPollInterval: 15 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	eng.StartEffectWorkers(context.Background())
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	return eng, st, mock
}

// An agent suggests the next prompt after its turn. If the user takes the
// thread back or has it compacted just then, the suggestion must not stay.
func TestEngine_LateSuggestionDoesNotOutliveItsConversation(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(*Engine, *store.Store, string, string) error{
		"rollback": func(eng *Engine, st *store.Store, threadID, runID string) error {
			cp, err := st.CreateCheckpoint(ctx, protocol.Checkpoint{ThreadID: threadID, RunID: runID, TurnIndex: 1, TreeSHA: "abc", BaseSHA: "def"})
			if err != nil {
				return err
			}
			_, err = eng.RollbackThread(ctx, "", protocol.ThreadRollbackParams{ThreadID: threadID, CheckpointID: cp.ID})
			return err
		},
		"compact": func(eng *Engine, _ *store.Store, threadID, _ string) error {
			return eng.CompactThread(ctx, "", protocol.ThreadCompactParams{ThreadID: threadID})
		},
	} {
		t.Run(name, func(t *testing.T) {
			eng, st, mock := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"ok"}, PromptSuggestion: "Run the tests"})
			th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "A", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"})
			if err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 10*time.Second, func() bool { return eng.GetPromptSuggestion(th.ID) != nil }, "no suggestion after the turn")

			eng.sessionsMu.Lock()
			as := eng.sessions[th.ID]
			eng.sessionsMu.Unlock()
			ended := false
			eng.beforeLateSuggestionSet = func() {
				ended = true
				if err := end(eng, st, th.ID, res.Run.ID); err != nil {
					t.Error(err)
				}
			}
			eng.handleProviderPromptSuggestion(ctx, as, provider.AgentEvent{RunID: res.Run.ID, PromptSuggestion: &provider.PromptSuggestionEvent{RunID: res.Run.ID, Text: "Commit it"}})
			if !ended {
				t.Fatal("the late suggestion was dropped too early for this test")
			}
			if got := eng.GetPromptSuggestion(th.ID); got != nil {
				t.Fatalf("the suggestion %q is still there", got.Text)
			}

			// For an agent without suggestions, the daemon asks for one itself.
			caps := mock.Capabilities()
			caps.PromptSuggestions = false
			mock.SetCapabilities(caps)
			if eng.predictPromptSuggestionFallback(as, th, res.Run.ID) {
				t.Fatal("the daemon still asks for a suggestion")
			}
		})
	}
}

func runMockTurn(t *testing.T, eng *Engine, st *store.Store, p protocol.MessageSendParams, runs int) {
	t.Helper()
	if _, err := eng.SendMessage(context.Background(), "", p); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		all, _ := st.ListRuns(context.Background(), p.ThreadID)
		return len(all) >= runs && all[runs-1].Status == protocol.RunStatusCompleted
	}, "the turn did not end")
}

func TestEngine_CallNamesStayWithTheirThreadAndTurn(t *testing.T) {
	ctx := context.Background()
	script := func(title string) provider.MockTurnScript {
		return provider.MockTurnScript{Tools: []provider.MockToolScript{{ItemID: "call_1", Kind: protocol.TurnItemCommand, ToolName: "sh", Title: title, OutputChunks: []string{"out of " + title}}}, TextChunks: []string{"ok"}}
	}
	// Each session of the mock agent plays the script from its beginning.
	eng, st, _ := newMockEngine(t, script("first"), script("second"))
	var ids []string
	for _, title := range []string{"A", "B"} {
		th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: title, ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, th.ID)
	}
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: ids[0], Text: "go"}, 1)
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: ids[1], Text: "go"}, 1)
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: ids[0], Text: "again"}, 2)
	titles := func(id string) []string {
		items, err := st.ListTurnItems(ctx, id, "")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, it := range items {
			if it.Kind == protocol.TurnItemCommand {
				out = append(out, it.Title)
				if !strings.Contains(it.OutputPreview, it.Title) || it.ToolCallID != "call_1" {
					t.Errorf("%s has the output %q and the agent's name %q", it.Title, it.OutputPreview, it.ToolCallID)
				}
			}
		}
		return out
	}
	if a, b := titles(ids[0]), titles(ids[1]); !slices.Equal(a, []string{"first", "second"}) || !slices.Equal(b, []string{"first"}) {
		t.Errorf("the first thread shows %q, the second %q", a, b)
	}
}

func TestEngine_RetryAndEditAskTheSameQuestion(t *testing.T) {
	ctx := context.Background()
	reply := provider.MockTurnScript{TextChunks: []string{"ok"}}
	eng, st, mock := newMockEngine(t, reply, reply, reply, reply)
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Retry", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	att, err := st.CreateAttachment(ctx, protocol.Attachment{ID: "att-1", ThreadID: th.ID, Filename: "shot.png", MimeType: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "what is wrong here?", AttachmentIDs: []string{att.ID}}, 1)
	runMockTurn(t, eng, st, protocol.MessageSendParams{ThreadID: th.ID, Text: "something else"}, 2)
	msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
	if err != nil || len(msgs.Messages) != 4 {
		t.Fatalf("messages: %+v, %v", msgs.Messages, err)
	}
	question, answer := msgs.Messages[0], msgs.Messages[1]
	res, err := eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: th.ID, MessageID: answer.ID})
	if err != nil || res.Message == nil || res.Message.Text != question.Text || len(res.Message.Attachments) != 1 {
		t.Fatalf("Retry of the first answer asked %+v, %v", res.Message, err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		all, _ := st.ListRuns(ctx, th.ID)
		return len(all) == 3 && all[2].Status == protocol.RunStatusCompleted
	}, "the retry did not end")
	edited, err := eng.EditMessage(ctx, "", protocol.MessageEditParams{ThreadID: th.ID, MessageID: question.ID, Text: "and here?"})
	if err != nil || edited.Message == nil || len(edited.Message.Attachments) != 1 {
		t.Fatalf("the edited message lost its file: %+v, %v", edited.Message, err)
	}
	waitUntil(t, 5*time.Second, func() bool {
		turns := mock.Sessions()[0].SentTurns()
		return len(turns) == 4 && len(turns[3].Attachments) == 1
	}, "the agent did not get the file of the edited message")
}

func TestEngine_TextIsStoredInAPause(t *testing.T) {
	ctx := context.Background()
	eng, st, _ := newMockEngine(t, provider.MockTurnScript{TextChunks: []string{"what the user ", "has already seen"}, WaitUntilStopped: true})
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Pause", ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "go"}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 3*time.Second, func() bool {
		msgs, _ := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th.ID})
		return len(msgs.Messages) == 2 && msgs.Messages[1].Text == "what the user has already seen" && msgs.Messages[1].Status == "streaming"
	}, "the text of a pause is not stored")
}
