package orchestrator

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func TestIdleCompactWindowRules(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

	claudeExpires := base.Add(ClaudeCacheTTL) // 11:00
	claudeThread := protocol.Thread{
		ID:           "thr_claude",
		Kind:         protocol.ThreadKindThread,
		Status:       protocol.ThreadStatusIdle,
		Disposition:  protocol.DispositionOpen,
		ProviderID:   provider.ClaudeDriverID,
		ModelID:      "claude-opus-4-6",
		CacheExpires: &claudeExpires,
	}
	claudeLast := IdleCompactLastTurn{
		RunID:             "run_1",
		ProviderID:        provider.ClaudeDriverID,
		ModelID:           "claude-opus-4-6",
		ProviderSessionID: "cs_1",
		Status:            protocol.RunStatusCompleted,
		EndedAt:           base,
		LastUserText:      "refactor parser",
	}

	// 1. Claude 1h cache: 90% opens at 54m (10:54), closes 2m before it expires (10:58).
	start, end, ok := IdleCompactWindow(claudeThread, claudeLast, base.Add(10*time.Minute))
	if !ok {
		t.Fatalf("expected Claude thread eligible")
	}
	if !start.Equal(base.Add(54*time.Minute)) || !end.Equal(base.Add(58*time.Minute)) {
		t.Fatalf("Claude window = [%v, %v), want [10:54, 10:58)", start, end)
	}

	// 2. Waking from sleep past end (10:58) -> skipped!
	if _, _, ok := IdleCompactWindow(claudeThread, claudeLast, base.Add(58*time.Minute)); ok {
		t.Fatalf("expected compaction skipped at/after end (sleep wake)")
	}

	// 3. Antigravity Gemini 1h cache (54m start, 58m end).
	agyThread := protocol.Thread{
		ID:           "thr_agy",
		Kind:         protocol.ThreadKindThread,
		Status:       protocol.ThreadStatusIdle,
		Disposition:  protocol.DispositionOpen,
		ProviderID:   provider.AntigravityDriverID,
		ModelID:      "gemini-2.5-pro",
		ContextUsage: &protocol.ContextUsage{UsedTokens: MinIdleCompactTokens},
	}
	agyLast := IdleCompactLastTurn{
		RunID:             "run_agy",
		ProviderID:        provider.AntigravityDriverID,
		ModelID:           "gemini-2.5-pro",
		ProviderSessionID: "acp_1",
		Status:            protocol.RunStatusCompleted,
		EndedAt:           base,
		LastUserText:      "analyze logs",
	}
	start, end, ok = IdleCompactWindow(agyThread, agyLast, base.Add(20*time.Minute))
	if !ok {
		t.Fatalf("expected Antigravity Gemini thread eligible")
	}
	if !start.Equal(base.Add(54*time.Minute)) || !end.Equal(base.Add(58*time.Minute)) {
		t.Fatalf("Antigravity Gemini window = [%v, %v), want [10:54, 10:58)", start, end)
	}
	// Sleep wake past 58m -> skipped.
	if _, _, ok := IdleCompactWindow(agyThread, agyLast, base.Add(58*time.Minute)); ok {
		t.Fatalf("expected Antigravity skipped after 58m")
	}

	// 4. Antigravity non-Gemini model (Claude on Antigravity) -> excluded!
	agyClaude := agyThread
	agyClaude.ModelID = "claude-opus-4-6"
	agyClaudeLast := agyLast
	agyClaudeLast.ModelID = "claude-opus-4-6"
	if _, _, ok := IdleCompactWindow(agyClaude, agyClaudeLast, base.Add(20*time.Minute)); ok {
		t.Fatalf("expected non-Gemini model on Antigravity to be ineligible")
	}

	// 5. Antigravity below MinIdleCompactTokens -> ineligible.
	agySmall := agyThread
	agySmall.ContextUsage = &protocol.ContextUsage{UsedTokens: MinIdleCompactTokens - 1}
	if _, _, ok := IdleCompactWindow(agySmall, agyLast, base.Add(20*time.Minute)); ok {
		t.Fatalf("expected Antigravity below MinIdleCompactTokens to be ineligible")
	}

	// 6. Snoozed shifts start forward; snoozed past end skips compaction.
	snoozeWithin := base.Add(54*time.Minute + 30*time.Second)
	snoozedTh := claudeThread
	snoozedTh.Disposition = protocol.DispositionSnoozed
	snoozedTh.SnoozedUntil = &snoozeWithin
	start, end, ok = IdleCompactWindow(snoozedTh, claudeLast, base.Add(20*time.Minute))
	if !ok || !start.Equal(snoozeWithin) || !end.Equal(base.Add(58*time.Minute)) {
		t.Fatalf("expected snoozed window [%v, 10:58), got ok=%v [%v, %v)", snoozeWithin, ok, start, end)
	}
	snoozePast := base.Add(58 * time.Minute)
	snoozedTh.SnoozedUntil = &snoozePast
	if _, _, ok := IdleCompactWindow(snoozedTh, claudeLast, base.Add(20*time.Minute)); ok {
		t.Fatalf("expected snoozed past end to skip compaction")
	}

	// 7. Disqualifiers: settled, archived, subagent, queued message, pending request,
	// failed turn, /compact last turn, silent last turn.
	settledTh := claudeThread
	settledTh.Disposition = protocol.DispositionSettled
	if _, _, ok := IdleCompactWindow(settledTh, claudeLast, base); ok {
		t.Fatalf("settled thread must be skipped")
	}

	archivedTh := claudeThread
	archivedTh.Archived = true
	if _, _, ok := IdleCompactWindow(archivedTh, claudeLast, base); ok {
		t.Fatalf("archived thread must be skipped")
	}

	subTh := claudeThread
	subTh.Kind = protocol.ThreadKindSubagent
	if _, _, ok := IdleCompactWindow(subTh, claudeLast, base); ok {
		t.Fatalf("subagent thread must be skipped")
	}

	queuedLast := claudeLast
	queuedLast.HasQueuedMessages = true
	if _, _, ok := IdleCompactWindow(claudeThread, queuedLast, base); ok {
		t.Fatalf("thread with queued messages must be skipped")
	}

	pendingLast := claudeLast
	pendingLast.HasPendingRequest = true
	if _, _, ok := IdleCompactWindow(claudeThread, pendingLast, base); ok {
		t.Fatalf("thread with pending runtime request must be skipped")
	}

	failedLast := claudeLast
	failedLast.Status = protocol.RunStatusFailed
	if _, _, ok := IdleCompactWindow(claudeThread, failedLast, base); ok {
		t.Fatalf("failed last turn must be skipped")
	}

	compactLast := claudeLast
	compactLast.LastUserText = " /compact "
	if _, _, ok := IdleCompactWindow(claudeThread, compactLast, base); ok {
		t.Fatalf("last turn /compact must be skipped")
	}

	silentLast := claudeLast
	silentLast.Silent = true
	if _, _, ok := IdleCompactWindow(claudeThread, silentLast, base); ok {
		t.Fatalf("silent last turn must be skipped")
	}
}

type idleCompactMockAdapter struct {
	driverID string

	mu            sync.Mutex
	compactCalls  []provider.SessionRequest
	compactInputs []provider.TurnInput
	compactBlock  chan struct{}            // optional block while inside silent /compact
	compactEnter  chan struct{}            // optional signal when silent /compact begins
	compactHow    *provider.CompactedEvent // optional answer to a silent /compact
	compactError  string                   // how the turn of a silent /compact ends
	compactStarts func()                   // called as the session of a silent /compact starts
	preempted     atomic.Bool
}

func (a *idleCompactMockAdapter) DriverID() string { return a.driverID }
func (a *idleCompactMockAdapter) Capabilities() protocol.ProviderCapabilities {
	return protocol.ProviderCapabilities{Streaming: true, ResumeSession: true}
}
func (a *idleCompactMockAdapter) CompactSupport() provider.CompactSupport {
	return provider.CompactSupport{}
}
func (a *idleCompactMockAdapter) Probe(context.Context) (protocol.ProviderInfo, error) {
	return protocol.ProviderInfo{ID: a.driverID, Available: true, Authenticated: true}, nil
}
func (a *idleCompactMockAdapter) Models(context.Context) ([]protocol.ModelInfo, error) {
	return []protocol.ModelInfo{{ID: "claude-opus-4-6", ProviderID: a.driverID, Enabled: true}}, nil
}

func (a *idleCompactMockAdapter) StartSession(ctx context.Context, req provider.SessionRequest, ctrl *provider.TurnControl) (provider.Session, error) {
	a.mu.Lock()
	if req.ResumeOnly {
		a.compactCalls = append(a.compactCalls, req)
		if a.compactStarts != nil {
			a.compactStarts()
		}
	}
	a.mu.Unlock()

	sid := req.ProviderSessionID
	if sid == "" {
		sid = "cs_mock_1"
	}
	s := &idleCompactMockSession{
		adapter:    a,
		resumeOnly: req.ResumeOnly,
		sid:        sid,
		ctx:        ctx,
		ctrl:       ctrl,
		events:     make(chan provider.AgentEvent, 16),
	}
	return s, nil
}

type idleCompactMockSession struct {
	adapter    *idleCompactMockAdapter
	resumeOnly bool
	sid        string
	ctx        context.Context
	ctrl       *provider.TurnControl
	emitMu     sync.Mutex
	closed     bool
	events     chan provider.AgentEvent
}

func (s *idleCompactMockSession) Events() <-chan provider.AgentEvent { return s.events }
func (s *idleCompactMockSession) ProviderSessionID() string          { return s.sid }
func (s *idleCompactMockSession) Steer(context.Context, string, string, []provider.TurnAttachment) error {
	return provider.ErrUnsupported
}
func (s *idleCompactMockSession) StopTurn(context.Context) error { return nil }
func (s *idleCompactMockSession) RespondRequest(context.Context, string, map[string]any) error {
	return nil
}
func (s *idleCompactMockSession) emit(ev provider.AgentEvent) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	if s.closed {
		return
	}
	s.events <- ev
}
func (s *idleCompactMockSession) Close() error {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.events)
	}
	return nil
}

func (s *idleCompactMockSession) SendTurn(ctx context.Context, input provider.TurnInput) error {
	if s.resumeOnly {
		s.adapter.mu.Lock()
		s.adapter.compactInputs = append(s.adapter.compactInputs, input)
		enter := s.adapter.compactEnter
		block := s.adapter.compactBlock
		s.adapter.mu.Unlock()

		go func() {
			if enter != nil {
				select {
				case enter <- struct{}{}:
				default:
				}
			}
			if block != nil {
				select {
				case <-block:
				case <-ctx.Done():
					s.adapter.preempted.Store(true)
					return
				case <-s.ctx.Done():
					s.adapter.preempted.Store(true)
					return
				}
			}
			s.adapter.mu.Lock()
			how, turnError := s.adapter.compactHow, s.adapter.compactError
			s.adapter.mu.Unlock()
			if how != nil {
				s.emit(provider.AgentEvent{Kind: provider.EventCompacted, Compacted: how})
			}
			if input.Compact {
				s.emit(provider.AgentEvent{Kind: provider.EventCompacted, Compacted: &provider.CompactedEvent{}})
			}
			s.emit(provider.AgentEvent{
				Kind: provider.EventUsageUpdate,
				UsageUpdate: &provider.UsageUpdateEvent{
					ContextUsage: &protocol.ContextUsage{UsedTokens: 45_000, LimitTokens: 200_000},
				},
			})
			s.emit(provider.AgentEvent{
				Kind:          provider.EventTurnCompleted,
				TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, Outcome: "settled", Error: turnError},
			})
		}()
		return nil
	}

	go func() {
		s.emit(provider.AgentEvent{
			Kind:      provider.EventTextDelta,
			TextDelta: &provider.TextDeltaEvent{MessageID: input.MessageID, Delta: "user reply", Done: true},
		})
		s.emit(provider.AgentEvent{
			Kind:          provider.EventTurnCompleted,
			TurnCompleted: &provider.TurnCompletedEvent{TurnID: input.TurnID, MessageID: input.MessageID, Outcome: "settled"},
		})
	}()
	return nil
}

func seedCompletedClaudeThread(t *testing.T, st *store.Store, now, expires time.Time) protocol.Thread {
	t.Helper()
	ctx := context.Background()
	th, err := st.CreateThread(ctx, protocol.ThreadCreateParams{
		Title:      "Idle Compact Thread",
		ProviderID: provider.ClaudeDriverID,
		ModelID:    "claude-opus-4-6",
	})
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := st.CreateMessage(ctx, protocol.Message{
		ID:        "msg_user_" + th.ID,
		ThreadID:  th.ID,
		Role:      protocol.RoleUser,
		Status:    "complete",
		Text:      "build feature",
		CreatedAt: now,
		UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateMessage: %v", err)
	}
	run, err := st.CreateRun(ctx, protocol.Run{
		ThreadID:          th.ID,
		Ordinal:           1,
		ProviderID:        provider.ClaudeDriverID,
		ProviderSessionID: "cs_" + th.ID,
		ModelID:           "claude-opus-4-6",
		Status:            protocol.RunStatusStarting,
		StartedAt:         now,
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}
	if err := st.UpdateRunStatus(ctx, run.ID, protocol.RunStatusCompleted, "cs_"+th.ID, "", nil, &now); err != nil {
		t.Fatalf("UpdateRunStatus: %v", err)
	}
	if err := st.UpdateThreadLastTurnEndedAt(ctx, th.ID, now); err != nil {
		t.Fatalf("UpdateThreadLastTurnEndedAt: %v", err)
	}
	if err := st.UpdateThreadCacheExpires(ctx, th.ID, &expires); err != nil {
		t.Fatalf("UpdateThreadCacheExpires: %v", err)
	}
	fresh, err := st.GetThread(ctx, th.ID)
	if err != nil {
		t.Fatalf("GetThread: %v", err)
	}
	return fresh
}

func TestCompactLoopSilentExecutionToggleAndPreemption(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Disable initially so we can test toggle-off cancels pending timers cleanly.
	disabled := false
	if _, err := st.UpdatePreferences(ctx, []byte(`{"compactBeforeExpire":false}`)); err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	_ = disabled

	var clockMu sync.Mutex
	curNow := time.Date(2026, 11, 30, 12, 54, 10, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}

	ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID}
	reg := provider.NewRegistry()
	reg.Register(ad)

	eng, err := NewEngine(Config{
		Store:              st,
		Registry:           reg,
		EffectPollInterval: 15 * time.Millisecond,
		Now:                nowFn,
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	// Thread whose 1h cache expires at 13:00 -> 90% window is [12:54, 12:58), due right now at 12:54:10!
	turnEnded := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	expires := time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC)
	th1 := seedCompletedClaudeThread(t, st, turnEnded, expires)

	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())

	// 1. While toggle is off, no compaction runs.
	time.Sleep(80 * time.Millisecond)
	ad.mu.Lock()
	if len(ad.compactCalls) != 0 {
		t.Fatalf("expected 0 compactions while disabled, got %d", len(ad.compactCalls))
	}
	ad.mu.Unlock()

	// 2. Toggle on -> rescans immediately, runs silent /compact, clears CacheExpires, adds NO user message.
	eng.SetIdleCompaction(true)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		fresh, _ := st.GetThread(ctx, th1.ID)
		if fresh.CacheExpires == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	fresh1, _ := st.GetThread(ctx, th1.ID)
	if fresh1.CacheExpires != nil {
		t.Fatalf("expected CacheExpires cleared after silent compaction, still %v", fresh1.CacheExpires)
	}
	ad.mu.Lock()
	if len(ad.compactCalls) != 1 || !ad.compactCalls[0].ResumeOnly || len(ad.compactInputs) != 1 || ad.compactInputs[0].Text != "/compact" {
		t.Fatalf("unexpected compaction invocation: calls=%+v inputs=%+v", ad.compactCalls, ad.compactInputs)
	}
	ad.mu.Unlock()

	// Ensure NO visible /compact user message bubble was added!
	msgs, err := st.ListMessages(ctx, protocol.MessageListParams{ThreadID: th1.ID, Limit: 20})
	if err != nil {
		t.Fatalf("ListMessages: %v", err)
	}
	if len(msgs.Messages) != 1 || msgs.Messages[0].Text != "build feature" {
		t.Fatalf("expected silent compaction to add zero visible messages, got %+v", msgs.Messages)
	}

	// Ensure it does not loop after completing.
	time.Sleep(80 * time.Millisecond)
	ad.mu.Lock()
	if len(ad.compactCalls) != 1 {
		t.Fatalf("expected no repeat compaction loop, got %d calls", len(ad.compactCalls))
	}
	ad.mu.Unlock()

	// 3. User-message preemption: seed a second due thread whose silent compaction blocks,
	// then send a user message and verify silent compaction is canceled and user turn completes!
	ad.mu.Lock()
	ad.compactEnter = make(chan struct{}, 1)
	ad.compactBlock = make(chan struct{})
	ad.mu.Unlock()

	th2 := seedCompletedClaudeThread(t, st, turnEnded, expires)
	eng.NotifyThreadChanged(th2.ID)

	select {
	case <-ad.compactEnter:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for second thread silent compaction to start")
	}

	if _, err := eng.SendMessage(ctx, "", protocol.MessageSendParams{
		ThreadID: th2.ID,
		Text:     "urgent user message",
	}); err != nil {
		t.Fatalf("SendMessage preempt: %v", err)
	}
	waitThreadIdle(t, st, th2.ID)

	if !ad.preempted.Load() {
		t.Fatalf("expected user SendMessage to preempt in-flight silent compaction")
	}
	close(ad.compactBlock)
}

// A timer stands still while the machine sleeps, so only the clock tells how old
// the cache is. Here the clock jumps, and no timer comes due by itself.
func TestIdleCompactionGoesByTheClock(t *testing.T) {
	ended := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		minutes []int // after the turn, one after the other
		want    int
		startup int // the minute once the agent has started, if the clock jumps then too
	}{
		"slept over part of the window": {[]int{10, 57}, 1, 0},
		"slept over all of it":          {[]int{10, 58}, 0, 0},
		"slept past the cache":          {[]int{10, 300}, 0, 0},
		"set back, and then on":         {[]int{50, 10, 53, 55}, 1, 0},
		"set back for good":             {[]int{50, 10}, 0, 0},
		"slept as the agent started":    {[]int{10, 57}, 0, 61},
		"set back as the agent started": {[]int{10, 57}, 0, 30},
	} {
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(t.Context(), store.Options{DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var now atomic.Int64
			set := func(minutes int) { now.Store(ended.Add(time.Duration(minutes) * time.Minute).UnixNano()) }
			set(tc.minutes[0])
			ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID}
			reg := provider.NewRegistry()
			reg.Register(ad)
			eng, err := NewEngine(Config{Store: st, Registry: reg, EffectPollInterval: 15 * time.Millisecond, Now: func() time.Time { return time.Unix(0, now.Load()).UTC() }})
			if err != nil {
				t.Fatal(err)
			}
			clock := make(chan time.Time)
			eng.compactClock = clock
			// The loop takes the second once it has dealt with all before.
			look := func() { clock <- time.Time{}; clock <- time.Time{} }
			started := make(chan struct{}, 8)
			ad.compactStarts = func() {
				if tc.startup > 0 {
					set(tc.startup)
				}
				started <- struct{}{}
			}
			compactions := func() int {
				ad.mu.Lock()
				defer ad.mu.Unlock()
				return len(ad.compactInputs)
			}
			th := seedCompletedClaudeThread(t, st, ended, ended.Add(ClaudeCacheTTL))
			eng.StartEffectWorkers(t.Context())
			defer eng.Shutdown(context.Background())
			look()
			for _, m := range tc.minutes[1:] {
				select {
				case <-started:
					t.Fatalf("a compaction began before minute %d", m)
				default:
				}
				set(m)
				look()
			}
			if tc.want > 0 || tc.startup > 0 {
				select {
				case <-started:
				case <-time.After(10 * time.Second):
					t.Fatal("no compaction began")
				}
			}
			for end := time.Now().Add(10 * time.Second); eng.compacting(th.ID); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the compaction never ended")
				}
			}
			look() // for one too many
			if n := compactions(); n != tc.want || len(started) != 0 {
				t.Errorf("%d compactions, want %d, and %d more began", n, tc.want, len(started))
			}
		})
	}
}

// While a message is being sent, no other compaction may begin after the one
// that was called off for it: it would find the thread still idle, and close
// the session of the message.
func TestNoCompactionBeginsWhileAMessageIsSent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	st, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID, compactEnter: make(chan struct{}, 1), compactBlock: make(chan struct{})}
	reg := provider.NewRegistry()
	reg.Register(ad)
	now := time.Date(2026, 11, 30, 12, 54, 10, 0, time.UTC)
	eng, err := NewEngine(Config{Store: st, Registry: reg, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	th := seedCompletedClaudeThread(t, st, now.Add(-54*time.Minute-10*time.Second), now.Add(5*time.Minute+50*time.Second))
	eng.SetIdleCompaction(true)
	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())
	select {
	case <-ad.compactEnter:
	case <-ctx.Done():
		t.Fatal("no compaction began")
	}

	unlock := sync.OnceFunc(eng.threadLocks.Lock(th.ID))
	defer unlock()
	eng.preemptIdleCompaction(th.ID) // as whoever sends a message does first
	compactions := func() int {
		ad.mu.Lock()
		defer ad.mu.Unlock()
		return len(ad.compactCalls)
	}
	waiting := func() bool {
		eng.threadLocks.mu.Lock()
		defer eng.threadLocks.mu.Unlock()
		return eng.threadLocks.locks[th.ID].refs > 1
	}
	for !waiting() { // The thread is still idle, so the next one is due at once.
		if compactions() > 1 {
			t.Error("another compaction began while the message was being sent")
			break
		}
		if ctx.Err() != nil {
			t.Fatal("the next compaction neither began nor waits")
		}
		time.Sleep(time.Millisecond)
	}
	sent, err := eng.sendMessageWithExistingUserLocked(ctx, "", protocol.MessageSendParams{ThreadID: th.ID, Text: "urgent"}, nil)
	unlock()
	if err != nil || sent.Run == nil {
		t.Fatalf("no turn began: %+v, %v", sent, err)
	}
	waitThreadIdle(t, st, th.ID)
	if run, err := st.GetRun(ctx, sent.Run.ID); err != nil || run.Status != protocol.RunStatusCompleted {
		t.Errorf("the message's run: %+v, %v", run, err)
	}
	if n := compactions(); n != 1 {
		t.Errorf("%d compactions, want only the one before the message", n)
	}
}

// A compaction that the user asks for takes the place of one in the background,
// and none begins there until it is over.
func TestAskedCompactionRunsAlone(t *testing.T) {
	for name, finishes := range map[string]bool{"finishes": true, "is given up": false} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			st, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID, compactBlock: make(chan struct{})}
			reg := provider.NewRegistry()
			reg.Register(ad)
			now := time.Date(2026, 11, 30, 12, 54, 10, 0, time.UTC)
			eng, err := NewEngine(Config{Store: st, Registry: reg, Now: func() time.Time { return now }})
			if err != nil {
				t.Fatal(err)
			}
			// began counts the thread's compactions: those in the background,
			// and those asked for.
			began := func(th protocol.Thread) (background, asked int) {
				ad.mu.Lock()
				defer ad.mu.Unlock()
				for _, c := range ad.compactCalls {
					if c.ThreadID == th.ID && c.CompactAsked {
						asked++
					} else if c.ThreadID == th.ID {
						background++
					}
				}
				return background, asked
			}
			until := func(what string, done func() bool) {
				t.Helper()
				for !done() {
					if ctx.Err() != nil {
						t.Fatal("waited in vain until " + what)
					}
					time.Sleep(time.Millisecond)
				}
			}

			th := seedCompletedClaudeThread(t, st, now.Add(-54*time.Minute-10*time.Second), now.Add(5*time.Minute+50*time.Second))
			last, ok := eng.loadIdleCompactLastTurn(ctx, th)
			if !ok {
				t.Fatal("no last turn")
			}
			eng.SetIdleCompaction(true)
			defer eng.Shutdown(context.Background())
			defer cancel() // Shutdown waits for compactions that still run.
			// The loop begins later, so that nothing else starts one here.
			begin := func() *atomic.Bool {
				var over atomic.Bool
				eng.workersWG.Add(1)
				go func() {
					eng.runSilentIdleCompaction(ctx, th, last)
					over.Store(true)
				}()
				return &over
			}

			first := begin()
			until("one runs in the background", func() bool { n, _ := began(th); return n == 1 })
			askedCtx, giveUp := context.WithCancel(ctx)
			defer giveUp()
			asked := make(chan error, 1)
			go func() { asked <- eng.CompactThread(askedCtx, "", protocol.ThreadCompactParams{ThreadID: th.ID}) }()
			until("the one asked for runs", func() bool { _, n := began(th); return n == 1 })

			until("the first one is over", first.Load)

			second := begin()
			until("another one begins or stays out", func() bool { n, _ := began(th); return n > 1 || second.Load() })
			if n, _ := began(th); n != 1 {
				t.Fatal("one began in the background beside the one asked for")
			}

			// Once the loop has dealt with both that are over, only the end of
			// the one asked for can make it look at the thread again.
			eng.StartEffectWorkers(ctx)
			until("the loop has heard of both", func() bool { return len(eng.compactDone)+len(eng.compactRescan) == 0 })
			eng.NotifyThreadChanged("none") // Taken only after what came before is dealt with.
			until("the loop has gone round", func() bool { return len(eng.compactCheck) == 0 })

			if finishes {
				close(ad.compactBlock)
				if err := <-asked; err != nil {
					t.Error(err)
				}
				return
			}
			giveUp()
			if err := <-asked; err == nil {
				t.Error("a compaction that was given up succeeded")
			}
			until("the background has its turn", func() bool { n, _ := began(th); return n == 2 })
		})
	}
}

// One that takes long to end after it was called off still has the
// conversation, so the next one can't have it yet.
func TestAskedCompactionWaitsForTheOneBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID}
	reg := provider.NewRegistry()
	reg.Register(ad)
	eng, err := NewEngine(Config{Store: st, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Shutdown(context.Background())
	th := seedCompletedClaudeThread(t, st, time.Now(), time.Now().Add(time.Hour))
	before := &activeIdleCompaction{cancel: func() {}, done: make(chan struct{})}
	eng.activeCompactions[th.ID] = before
	err = eng.CompactThread(ctx, "", protocol.ThreadCompactParams{ThreadID: th.ID})
	var rpcErr *protocol.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != protocol.ErrCodeUnavailable || !rpcErr.Retryable {
		t.Errorf("beside one that is still ending: %v", err)
	}
	if len(ad.compactCalls) != 0 || eng.activeCompactions[th.ID] != before {
		t.Error("it took the place of the one that is still ending")
	}
}

// A thread whose provider started a turn of its own (armed follow-up, no run
// yet) is busy: idle compaction must neither run nor evict its session.
func TestIdleCompactionWaitsForProviderTurnStart(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	if _, err := st.UpdatePreferences(ctx, []byte(`{"compactBeforeExpire":false}`)); err != nil {
		t.Fatalf("UpdatePreferences: %v", err)
	}
	now := time.Date(2026, 11, 30, 12, 54, 10, 0, time.UTC)
	ad := &idleCompactMockAdapter{driverID: provider.ClaudeDriverID}
	reg := provider.NewRegistry()
	reg.Register(ad)
	eng, err := NewEngine(Config{Store: st, Registry: reg, EffectPollInterval: 15 * time.Millisecond, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	th := seedCompletedClaudeThread(t, st, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 13, 0, 0, 0, time.UTC))

	as := &activeSession{threadID: th.ID, providerID: provider.ClaudeDriverID}
	as.mu.Lock()
	eng.armProviderTurnLocked(as, now)
	as.mu.Unlock()
	eng.sessionsMu.Lock()
	eng.sessions[th.ID] = as
	eng.sessionsMu.Unlock()

	eng.StartEffectWorkers(ctx)
	defer eng.Shutdown(context.Background())
	compactCalls := func() int {
		ad.mu.Lock()
		defer ad.mu.Unlock()
		return len(ad.compactCalls)
	}

	eng.SetIdleCompaction(true)
	time.Sleep(200 * time.Millisecond)
	if n := compactCalls(); n != 0 {
		t.Fatalf("compaction ran %d times while the provider turn was starting", n)
	}
	eng.sessionsMu.Lock()
	kept := eng.sessions[th.ID] == as
	eng.sessionsMu.Unlock()
	if !kept {
		t.Fatal("compaction evicted the session of a starting provider turn")
	}

	// Once the provider turn is over, the same thread compacts.
	eng.finishFollowUp(as, false)
	eng.SetIdleCompaction(false)
	eng.SetIdleCompaction(true)
	waitUntil(t, 3*time.Second, func() bool { return compactCalls() == 1 }, "thread did not compact after the provider turn ended")
}
