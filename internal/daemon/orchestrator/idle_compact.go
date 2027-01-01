package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

const (
	// MinIdleCompactTokens is the minimum context tokens an Antigravity Gemini
	// thread must hold before automatic idle compaction triggers.
	MinIdleCompactTokens = 200_000
	// ClaudeCacheTTL is the only prompt cache lifetime Claude threads compact
	// before (Claude Code's own idle compaction refuses 5-minute caches).
	ClaudeCacheTTL = time.Hour
	// AntigravityCacheTTL is how long Antigravity keeps a Gemini session's prompt
	// cache warm after its last turn ends (1 hour).
	AntigravityCacheTTL = time.Hour
	// CompactReserve is how long before the cache expires an idle compaction must
	// have begun, so that it never reads an expired one. Claude Code 2.1.358 took 43
	// to 50 seconds for one of 370k tokens.
	CompactReserve = 2 * time.Minute

	// compactClockCheck is how often the clock is looked at. A timer alone comes
	// late: it stands still while the machine sleeps.
	compactClockCheck = 10 * time.Second

	maxIdleCompactions = 2
)

// IsAntigravityGeminiModel reports whether model names a Gemini model on
// Antigravity. Non-Gemini models on Antigravity (e.g. Claude on agy) are excluded.
func IsAntigravityGeminiModel(model string) bool {
	return provider.IsAntigravityGeminiModel(model)
}

// IdleCompactLastTurn captures the persisted facts about a thread's latest turn
// and pending work needed by IdleCompactWindow.
type IdleCompactLastTurn struct {
	RunID             string
	ProviderID        string
	ModelID           string
	ProviderSessionID string
	Status            protocol.RunStatus
	EndedAt           time.Time
	Silent            bool
	LastUserText      string
	HasQueuedMessages bool
	HasPendingRequest bool
}

// IdleCompactWindow reports the [start, end) window in which thread t may run
// automatic silent /compact while idle, or ok=false when t is ineligible.
// The window opens at 90% of cache TTL (54m for 1h caches) and closes
// CompactReserve before the cache expires (58m), also for a machine that slept.
func IdleCompactWindow(t protocol.Thread, lastTurn IdleCompactLastTurn, now time.Time) (start, end time.Time, ok bool) {
	if strings.TrimSpace(t.ID) == "" || t.Archived {
		return time.Time{}, time.Time{}, false
	}
	if t.Disposition == protocol.DispositionSettled || t.Settled {
		return time.Time{}, time.Time{}, false
	}
	if t.Kind == protocol.ThreadKindSubagent || t.Kind == protocol.ThreadKindSideThread || strings.TrimSpace(t.ParentThreadID) != "" {
		return time.Time{}, time.Time{}, false
	}
	if atWork(t) {
		return time.Time{}, time.Time{}, false
	}
	if lastTurn.HasQueuedMessages || lastTurn.HasPendingRequest {
		return time.Time{}, time.Time{}, false
	}
	if lastTurn.Status != protocol.RunStatusCompleted || lastTurn.EndedAt.IsZero() || lastTurn.Silent {
		return time.Time{}, time.Time{}, false
	}
	if strings.EqualFold(strings.TrimSpace(lastTurn.LastUserText), "/compact") {
		return time.Time{}, time.Time{}, false
	}

	var expires time.Time
	var ttl time.Duration

	switch strings.ToLower(strings.TrimSpace(t.ProviderID)) {
	case provider.ClaudeDriverID:
		if strings.ToLower(strings.TrimSpace(lastTurn.ProviderID)) != provider.ClaudeDriverID {
			return time.Time{}, time.Time{}, false
		}
		if strings.TrimSpace(lastTurn.ProviderSessionID) == "" || t.CacheExpires == nil || t.CacheExpires.IsZero() {
			return time.Time{}, time.Time{}, false
		}
		expires = t.CacheExpires.UTC()
		ttl = ClaudeCacheTTL

	case provider.AntigravityDriverID:
		if strings.ToLower(strings.TrimSpace(lastTurn.ProviderID)) != provider.AntigravityDriverID {
			return time.Time{}, time.Time{}, false
		}
		if strings.TrimSpace(lastTurn.ProviderSessionID) == "" {
			return time.Time{}, time.Time{}, false
		}
		if t.ContextUsage == nil || t.ContextUsage.UsedTokens < MinIdleCompactTokens {
			return time.Time{}, time.Time{}, false
		}
		model := firstNonEmpty(t.ModelID, lastTurn.ModelID)
		if !IsAntigravityGeminiModel(model) {
			return time.Time{}, time.Time{}, false
		}
		if strings.TrimSpace(lastTurn.ModelID) != "" && !IsAntigravityGeminiModel(lastTurn.ModelID) {
			return time.Time{}, time.Time{}, false
		}
		expires = lastTurn.EndedAt.UTC().Add(AntigravityCacheTTL)
		ttl = AntigravityCacheTTL

	default:
		return time.Time{}, time.Time{}, false
	}

	start = expires.Add(-ttl / 10)
	end = expires.Add(-CompactReserve)
	if t.Disposition == protocol.DispositionSnoozed && t.SnoozedUntil != nil && t.SnoozedUntil.After(start) {
		start = t.SnoozedUntil.UTC()
	}
	if !start.Before(end) || !now.Before(end) {
		return time.Time{}, time.Time{}, false
	}
	return start, end, true
}

type compactDue struct {
	threadID string
	afterRun string
}

type compactTimer struct {
	afterRun   string
	start, end time.Time
	timer      *time.Timer
}

type activeIdleCompaction struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// SetIdleCompaction toggles automatic idle compaction at runtime. Turning it off
// cancels all pending timers; turning it on rescans eligible idle threads.
func (e *Engine) SetIdleCompaction(enabled bool) {
	if e.idleCompactEnabled.Swap(enabled) == enabled {
		return
	}
	e.requestCompactRescan()
}

// IdleCompactionEnabled reports whether automatic idle compaction is currently enabled.
func (e *Engine) IdleCompactionEnabled() bool {
	return e.idleCompactEnabled.Load()
}

// NotifyThreadChanged signals the idle compaction loop to re-evaluate threadID
// (called after turn completion, thread updates, snooze/settle/archive, etc.).
func (e *Engine) NotifyThreadChanged(threadID string) {
	if strings.TrimSpace(threadID) == "" || e.closed.Load() {
		return
	}
	select {
	case e.compactCheck <- threadID:
	default:
		e.requestCompactRescan()
	}
}

func (e *Engine) requestCompactRescan() {
	select {
	case e.compactRescan <- struct{}{}:
	default:
	}
}

func (e *Engine) markSilentCompacted(threadID, runID string) {
	e.compactMu.Lock()
	e.silentCompactedRun[threadID] = runID
	e.compactMu.Unlock()
}

func (e *Engine) isSilentCompacted(threadID, runID string) bool {
	if runID == "" {
		return false
	}
	e.compactMu.Lock()
	defer e.compactMu.Unlock()
	return e.silentCompactedRun[threadID] == runID
}

// compacting reports whether a compaction runs on threadID, in the background
// or because the user asked for it.
func (e *Engine) compacting(threadID string) bool {
	e.compactMu.Lock()
	defer e.compactMu.Unlock()
	return e.activeCompactions[threadID] != nil
}

// preemptIdleCompaction cancels any in-flight silent /compact on threadID and
// waits for it to release its provider session before a user turn begins.
func (e *Engine) preemptIdleCompaction(threadID string) {
	e.compactMu.Lock()
	active := e.activeCompactions[threadID]
	e.compactMu.Unlock()
	if active == nil {
		return
	}
	active.cancel()
	select {
	case <-active.done:
	case <-time.After(3 * time.Second):
	}
}

func (e *Engine) loadIdleCompactLastTurn(ctx context.Context, thread protocol.Thread) (IdleCompactLastTurn, bool) {
	runs, err := e.store.ListRuns(ctx, thread.ID)
	if err != nil || len(runs) == 0 {
		return IdleCompactLastTurn{}, false
	}
	lastRun := runs[len(runs)-1]
	var endedAt time.Time
	if lastRun.CompletedAt != nil && !lastRun.CompletedAt.IsZero() {
		endedAt = lastRun.CompletedAt.UTC()
	} else if thread.LastTurnEndedAt != nil && !thread.LastTurnEndedAt.IsZero() {
		endedAt = thread.LastTurnEndedAt.UTC()
	}

	var lastUserText string
	if msgList, merr := e.store.ListMessages(ctx, protocol.MessageListParams{ThreadID: thread.ID, Limit: 20}); merr == nil {
		for i := len(msgList.Messages) - 1; i >= 0; i-- {
			if msgList.Messages[i].Role == protocol.RoleUser {
				lastUserText = msgList.Messages[i].Text
				break
			}
		}
	}

	queued, _ := e.store.ListQueuedMessages(ctx, thread.ID)
	pendingReqs, _ := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		ThreadID: thread.ID,
		Status:   protocol.RequestStatusPending,
	})

	provSessID := strings.TrimSpace(lastRun.ProviderSessionID)
	if provSessID == "" {
		provSessID = e.latestProviderSessionID(ctx, thread.ID, thread.ProviderID)
	}

	return IdleCompactLastTurn{
		RunID:             lastRun.ID,
		ProviderID:        lastRun.ProviderID,
		ModelID:           lastRun.ModelID,
		ProviderSessionID: provSessID,
		Status:            lastRun.Status,
		EndedAt:           endedAt,
		Silent:            e.isSilentCompacted(thread.ID, lastRun.ID),
		LastUserText:      lastUserText,
		HasQueuedMessages: len(queued) > 0,
		HasPendingRequest: len(pendingReqs) > 0,
	}, true
}

func (e *Engine) compactLoop(ctx context.Context) {
	defer e.workersWG.Done()

	timers := make(map[string]*compactTimer)
	due := make(map[string]compactDue)
	running := make(map[string]string)

	stopOne := func(id string) {
		if ct, ok := timers[id]; ok {
			ct.timer.Stop()
			delete(timers, id)
		}
		delete(due, id)
	}
	stopAll := func() {
		for id := range timers {
			stopOne(id)
		}
		clear(due)
	}
	defer stopAll()

	syncThread := func(id string, force bool) {
		if _, isRunning := running[id]; isRunning {
			return
		}
		// CompactThread has the thread looked at again when it is over.
		if !e.idleCompactEnabled.Load() || e.compacting(id) {
			stopOne(id)
			return
		}
		t, err := e.store.GetThread(ctx, id)
		if err != nil {
			stopOne(id)
			return
		}
		lastTurn, ok := e.loadIdleCompactLastTurn(ctx, t)
		if !ok {
			stopOne(id)
			return
		}
		now := e.nowFn()
		start, end, ok := IdleCompactWindow(t, lastTurn, now)
		if !ok {
			stopOne(id)
			return
		}
		if cur := timers[id]; !force && cur != nil && cur.afterRun == lastTurn.RunID && cur.start.Equal(start) {
			return
		}
		if d, exists := due[id]; !force && exists && d.afterRun == lastTurn.RunID {
			return
		}
		stopOne(id)
		d := compactDue{threadID: id, afterRun: lastTurn.RunID}
		if !now.Before(start) {
			due[id] = d
			return
		}
		wait := start.Sub(now)
		if wait < 0 {
			wait = 0
		}
		timers[id] = &compactTimer{
			afterRun: lastTurn.RunID,
			start:    start,
			end:      end,
			timer: time.AfterFunc(wait, func() {
				select {
				case e.compactDueCh <- d:
				case <-ctx.Done():
				}
			}),
		}
	}

	dispatch := func() {
		for len(running) < maxIdleCompactions && len(due) > 0 && e.idleCompactEnabled.Load() {
			var next compactDue
			var nextEnd time.Time
			var nextThread protocol.Thread
			var nextLastTurn IdleCompactLastTurn
			now := e.nowFn()

			for id, d := range due {
				t, err := e.store.GetThread(ctx, id)
				if err != nil {
					delete(due, id)
					continue
				}
				lt, hasTurn := e.loadIdleCompactLastTurn(ctx, t)
				if !hasTurn {
					delete(due, id)
					continue
				}
				start, end, ok := IdleCompactWindow(t, lt, now)
				if !ok || lt.RunID != d.afterRun || now.Before(start) {
					delete(due, id)
					syncThread(id, true)
					continue
				}
				if nextEnd.IsZero() || end.Before(nextEnd) {
					next = d
					nextEnd = end
					nextThread = t
					nextLastTurn = lt
				}
			}
			if nextEnd.IsZero() {
				return
			}
			delete(due, next.threadID)
			running[next.threadID] = next.afterRun

			e.workersWG.Add(1)
			go e.runSilentIdleCompaction(ctx, nextThread, nextLastTurn)
		}
	}

	rescan := func() {
		if !e.idleCompactEnabled.Load() {
			stopAll()
			return
		}
		candidates, err := e.store.ListIdleCompactCandidates(ctx)
		if err != nil {
			return
		}
		keep := make(map[string]bool, len(candidates))
		for _, t := range candidates {
			keep[t.ID] = true
			syncThread(t.ID, true)
		}
		for id := range timers {
			if !keep[id] {
				stopOne(id)
			}
		}
	}

	clock := e.compactClock
	if clock == nil {
		ticker := time.NewTicker(compactClockCheck)
		defer ticker.Stop()
		clock = ticker.C
	}

	rescan()
	dispatch()

	for {
		select {
		case <-ctx.Done():
			return
		case <-clock:
			now := e.nowFn()
			for id, ct := range timers {
				if now.Before(ct.start) {
					continue
				}
				stopOne(id)
				if now.Before(ct.end) {
					due[id] = compactDue{threadID: id, afterRun: ct.afterRun}
				}
			}
		case <-e.compactRescan:
			rescan()
		case id := <-e.compactCheck:
			syncThread(id, false)
		case d := <-e.compactDueCh:
			if cur := timers[d.threadID]; cur != nil && cur.afterRun == d.afterRun {
				delete(timers, d.threadID)
				due[d.threadID] = d
			}
		case finishedID := <-e.compactDone:
			delete(running, finishedID)
			syncThread(finishedID, true)
		}
		dispatch()
	}
}

func (e *Engine) runSilentIdleCompaction(parentCtx context.Context, thread protocol.Thread, lastTurn IdleCompactLastTurn) {
	defer e.workersWG.Done()
	defer func() {
		select {
		case e.compactDone <- thread.ID:
		case <-parentCtx.Done():
		}
	}()

	// Whoever sends a message holds the thread's lock from calling compactions
	// off until the thread is busy. Without it, one that begins in between
	// would still find the thread idle, and take the message's session.
	unlock := sync.OnceFunc(e.threadLocks.Lock(thread.ID))
	defer unlock()

	if e.compacting(thread.ID) {
		return // The user has asked for one, which is as good.
	}

	compactCtx, cancel := context.WithCancel(parentCtx)
	doneCh := make(chan struct{})
	active := &activeIdleCompaction{cancel: cancel, done: doneCh}

	e.compactMu.Lock()
	e.activeCompactions[thread.ID] = active
	e.compactMu.Unlock()

	defer func() {
		cancel()
		e.compactMu.Lock()
		if e.activeCompactions[thread.ID] == active {
			delete(e.activeCompactions, thread.ID)
		}
		e.compactMu.Unlock()
		close(doneCh)
	}()

	// Re-verify eligibility right before launching the CLI.
	if !e.idleCompactEnabled.Load() || e.hasActiveRun(thread.ID) || e.followUpPending(thread.ID) {
		return
	}
	fresh, err := e.store.GetThread(compactCtx, thread.ID)
	if err != nil {
		return
	}
	freshLast, ok := e.loadIdleCompactLastTurn(compactCtx, fresh)
	if !ok || freshLast.RunID != lastTurn.RunID {
		return
	}
	start, end, ok := IdleCompactWindow(fresh, freshLast, e.nowFn())
	now := e.nowFn()
	if !ok || now.Before(start) || !now.Before(end) {
		return
	}

	adapter, err := e.registry.Get(fresh.ProviderID)
	if err != nil {
		e.markSilentCompacted(fresh.ID, freshLast.RunID)
		_ = e.store.UpdateThreadCacheExpires(context.Background(), fresh.ID, nil)
		return
	}

	// Evict any parked/idle session on this thread so the resume-only session
	// owns the CLI session cleanly without fighting another process.
	e.sessionsMu.Lock()
	existing := e.sessions[fresh.ID]
	if existing != nil {
		existing.mu.Lock()
		busy := existing.activeRunID != "" || existing.followUp != nil
		existing.mu.Unlock()
		if busy {
			e.sessionsMu.Unlock()
			return
		}
	}
	e.sessionsMu.Unlock()
	if existing != nil {
		// Whatever the agent left running would end with its process.
		if why := existing.whyItStays(compactCtx); why != "" {
			e.markSilentCompacted(fresh.ID, freshLast.RunID)
			return
		}
		if !e.takeIdleSession(existing) {
			return
		}
		e.keepRights(existing)
	}
	if existing != nil {
		if existing.ctrl != nil {
			existing.ctrl.Cancel()
		}
		if existing.session != nil {
			_ = existing.session.Close()
		}
	}
	unlock()

	wanted := func() bool {
		// The machine may have slept while the agent started.
		if now := e.nowFn(); now.Before(start) || !now.Before(end) {
			return false
		}
		return e.idleCompactEnabled.Load() && compactCtx.Err() == nil && !e.hasActiveRun(fresh.ID) && !e.followUpPending(fresh.ID)
	}
	out, err := e.compactConversation(compactCtx, adapter, fresh, freshLast.ProviderSessionID, firstNonEmpty(fresh.ModelID, freshLast.ModelID), "", false, wanted)
	// A message that calls this off waits until it has ended, so the line goes above it.
	e.noteIdleCompaction(fresh, out, err, compactCtx.Err() != nil)
	if err != nil {
		if errors.Is(err, provider.ErrCompactDeclined) || compactCtx.Err() == nil {
			e.markSilentCompacted(fresh.ID, freshLast.RunID)
			_ = e.store.UpdateThreadCacheExpires(context.Background(), fresh.ID, nil)
		}
		return
	}
	if out.calledOff {
		return
	}
	if compactCtx.Err() != nil {
		return
	}
	e.markSilentCompacted(fresh.ID, freshLast.RunID)
	_ = e.store.UpdateThreadCacheExpires(context.Background(), fresh.ID, nil)
	if out.completed && out.context != nil {
		_ = e.store.UpdateThreadContextUsage(context.Background(), fresh.ID, out.context)
		e.EmitHint(context.Background(), protocol.TableThreads, protocol.HintUpdate, fresh.ID, protocol.HintScopes{
			ProjectID: fresh.ProjectID,
			ThreadID:  fresh.ID,
		})
	}
}

// compactOutcome is how a compaction went.
type compactOutcome struct {
	calledOff bool // before the agent was asked
	completed bool // the turn ended
	settled   bool // and nothing cut it short
	compacted bool // the agent said that it has compacted
	problem   string
	context   *protocol.ContextUsage

	before, after int64     // tokens, or 0 if the agent doesn't say
	at            time.Time // when the agent told how it went
}

// compactConversation has the agent compact the conversation sessionID, in a
// session of its own that never begins another one, except for a copy. asked is set when the
// user wants it, and wanted is asked once more right before the agent is.
func (e *Engine) compactConversation(ctx context.Context, adapter provider.ProviderAdapter, thread protocol.Thread, sessionID, model, instructions string, asked bool, wanted func() bool) (compactOutcome, error) {
	var out compactOutcome
	cwd := e.resolveThreadCwd(ctx, thread)
	envVars, _ := e.store.ResolveEnvVars(ctx, thread.ProjectID, thread.ID)
	mcpPath, codexMCPArgs, _ := e.prepareMCPConfig(ctx, thread)

	sections := e.threadInstructions(ctx, thread, cwd, false)
	// Codex then has these, though it may not say so. Not knowing has the next start
	// tell it all.
	told, err := e.store.InstructionsTold(ctx, thread.ID, sessionID)
	if err != nil {
		return out, err
	}
	if told != nil && !maps.Equal(told, provider.FingerprintInstructions(sections)) {
		if err := e.store.SetInstructionsTold(ctx, thread.ID, "", store.InstructionsTold{Session: sessionID}); err != nil {
			return out, err
		}
	}

	ctrl := provider.NewTurnControl(ctx)
	defer ctrl.Cancel()
	req := provider.SessionRequest{
		ThreadID:          thread.ID,
		ProviderSessionID: sessionID,
		SystemPrompt:      provider.JoinInstructions(sections), // Codex keeps only these.
		Instructions:      sections,
		Cwd:               cwd,
		Model:             model,
		Effort:            thread.Effort,
		Speed:             thread.Speed,
		PermissionMode:    thread.PermissionMode,
		MCPConfigPath:     mcpPath,
		CodexMCPArgs:      codexMCPArgs,
		Env:               envVars,
		Hub:               e.askHubSettings(ctx, adapter, model),
		ResumeOnly:        true,
		CompactAsked:      asked,
	}
	if thread.CacheExpires != nil {
		req.CacheExpires = thread.CacheExpires.UTC()
	}
	poolEnv, poolArgs, _, _ := e.poolRouting(ctx, adapter.DriverID(), thread.ID)
	applyPoolRouting(&req, poolEnv, poolArgs)

	req.PermissionMode = e.cappedAccess(ctx, thread.ID, req.PermissionMode)
	sess, err := adapter.StartSession(ctx, req, ctrl)
	if err != nil {
		return out, err
	}
	defer func() { _ = sess.Close() }()
	if _, err := e.followCopy(ctx, thread.ID, sess, sessionID); err != nil {
		return out, err // Nobody would find the copy that is compacted.
	}

	// Somebody may have written, or turned this off, meanwhile.
	if !wanted() {
		out.calledOff = true
		return out, nil
	}
	if e.cappedAccess(ctx, thread.ID, req.PermissionMode).AllowsLess(req.PermissionMode) {
		out.calledOff, out.problem = true, "the thread's access was lowered meanwhile"
		return out, nil
	}
	turn := provider.TurnInput{Text: "/compact", Model: model}
	if asked {
		turn.Compact, turn.Text = true, instructions
	}
	if err := sess.SendTurn(ctx, turn); err != nil {
		return out, err
	}
	for {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case ev, open := <-sess.Events():
			if !open {
				return out, nil
			}
			ev = redactAgentEvent(ev, e.redactValues(thread.ID))
			switch ev.Kind {
			case provider.EventUsageUpdate:
				if ev.UsageUpdate != nil && ev.UsageUpdate.ContextUsage != nil {
					cu := *ev.UsageUpdate.ContextUsage
					out.context = &cu
				}
			case provider.EventCompacted:
				out.at = e.nowFn()
				if ev.Compacted != nil && ev.Compacted.Error != "" {
					out.problem = ev.Compacted.Error
				} else {
					out.compacted = true
					if ev.Compacted != nil {
						out.before, out.after = ev.Compacted.Before, ev.Compacted.After
					}
				}
			case provider.EventTurnCompleted:
				out.completed = true
				out.settled = ev.TurnCompleted != nil && ev.TurnCompleted.Outcome == "settled"
				if ev.TurnCompleted != nil && !out.compacted {
					out.problem = cmp.Or(out.problem, ev.TurnCompleted.Error)
				}
				return out, nil
			case provider.EventError:
				if ev.Error != nil {
					out.problem = ev.Error.Message
					if ev.Error.Fatal {
						return out, nil
					}
				}
			}
		}
	}
}
