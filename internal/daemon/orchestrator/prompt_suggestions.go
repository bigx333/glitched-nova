package orchestrator

import (
	"container/list"
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/protocol"
)

const (
	maxPromptSuggestions            = 256
	promptSuggestionFallbackTimeout = 15 * time.Second
	promptSuggestionHistoryLimit    = 4
	promptSuggestionMaxHistoryChars = 2500
)

type promptSuggestionEntry struct {
	threadID string
	delta    protocol.PromptSuggestionDelta
}

type promptSugFallback struct {
	id     uint64
	cancel context.CancelFunc
}

func isPromptSuggestionEligible(th protocol.Thread) bool {
	if th.Archived {
		return false
	}
	switch th.Kind {
	case protocol.ThreadKindThread, protocol.ThreadKindCaptain, protocol.ThreadKindSideThread, "":
		return true
	case protocol.ThreadKindSubagent, protocol.ThreadKindAutomation:
		return false
	default:
		return false
	}
}

// PromptSuggestionsEnabled reports whether prompt prediction is currently enabled.
func (e *Engine) PromptSuggestionsEnabled() bool {
	return e.promptSuggestionsEnabled.Load()
}

// SetPromptSuggestionsEnabled toggles prompt prediction at runtime, notifies all
// live sessions supporting PromptSuggestionController, and when disabled cancels
// all in-flight fallback predictors and clears cached suggestions.
func (e *Engine) SetPromptSuggestionsEnabled(enabled bool) {
	e.SwitchPromptSuggestions(enabled)()
}

// SwitchPromptSuggestions is SetPromptSuggestionsEnabled for new sessions. The live
// ones hear of it from tell, which waits for an agent that doesn't read.
func (e *Engine) SwitchPromptSuggestions(enabled bool) (tell func()) {
	if e.promptSuggestionsEnabled.Swap(enabled) == enabled {
		return func() {}
	}
	return e.promptSuggestionsSwitched
}

func (e *Engine) promptSuggestionsSwitched() {
	e.promptSugSwitch.Lock()
	defer e.promptSugSwitch.Unlock()
	enabled := e.promptSuggestionsEnabled.Load() // It may have changed again.

	// Notify live provider sessions implementing PromptSuggestionController.
	e.sessionsMu.Lock()
	active := make([]*activeSession, 0, len(e.sessions))
	for _, as := range e.sessions {
		active = append(active, as)
	}
	e.sessionsMu.Unlock()

	ctx := context.Background()
	for _, as := range active {
		if as == nil || as.session == nil {
			continue
		}
		ctrl, ok := as.session.(provider.PromptSuggestionController)
		if !ok {
			continue
		}
		eff := false
		if enabled {
			if th, err := e.store.GetThread(ctx, as.threadID); err == nil && isPromptSuggestionEligible(th) {
				eff = true
			}
		}
		ctrl.SetPromptSuggestionsEnabled(eff)
	}

	if enabled {
		return
	}

	// Turning off: cancel all in-flight fallback predictors and clear all cached
	// suggestions, emitting empty DeltaPromptSuggestion for each cleared thread.
	e.promptSugMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(e.promptSugFallbacks))
	for tid, fb := range e.promptSugFallbacks {
		if fb != nil && fb.cancel != nil {
			cancels = append(cancels, fb.cancel)
		}
		delete(e.promptSugFallbacks, tid)
	}
	clearedThreads := make([]string, 0, len(e.promptSugByThread))
	for tid := range e.promptSugByThread {
		clearedThreads = append(clearedThreads, tid)
	}
	if e.promptSugOrder != nil {
		e.promptSugOrder.Init()
	}
	clear(e.promptSugByThread)
	e.promptSugMu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
	now := e.nowFn()
	for _, tid := range clearedThreads {
		e.publishPromptSuggestionDelta(tid, "", "", now)
	}
}

// GetPromptSuggestion returns the currently cached ephemeral prompt suggestion
// for threadID, or nil when none is cached or prompt suggestions are disabled.
func (e *Engine) GetPromptSuggestion(threadID string) *protocol.PromptSuggestionDelta {
	tid := strings.TrimSpace(threadID)
	if tid == "" || !e.promptSuggestionsEnabled.Load() {
		return nil
	}
	e.promptSugMu.Lock()
	defer e.promptSugMu.Unlock()
	elem, ok := e.promptSugByThread[tid]
	if !ok || elem == nil {
		return nil
	}
	e.promptSugOrder.MoveToFront(elem)
	ent := elem.Value.(*promptSuggestionEntry)
	cp := ent.delta
	return &cp
}

// SetPromptSuggestion stores a sanitized ephemeral prompt suggestion in the
// bounded in-memory LRU cache and emits DeltaPromptSuggestion to subscribers.
func (e *Engine) SetPromptSuggestion(threadID, runID, text string) {
	e.setPromptSuggestionIf(func() bool { return true }, threadID, runID, text)
}

// setPromptSuggestionIf is SetPromptSuggestion for a suggestion that came some
// time after its turn: current is asked with the cache locked, so a clear that
// made the suggestion outdated isn't undone.
func (e *Engine) setPromptSuggestionIf(current func() bool, threadID, runID, text string) {
	tid := strings.TrimSpace(threadID)
	cleaned := provider.SanitizePromptSuggestion(text)
	if tid == "" || cleaned == "" {
		return
	}
	delta := protocol.PromptSuggestionDelta{
		ThreadID: tid,
		RunID:    strings.TrimSpace(runID),
		Text:     cleaned,
	}

	e.promptSugMu.Lock()
	defer e.promptSugMu.Unlock()
	if !e.promptSuggestionsEnabled.Load() || !current() {
		return
	}
	if e.promptSugOrder == nil {
		e.promptSugOrder = list.New()
	}
	if e.promptSugByThread == nil {
		e.promptSugByThread = make(map[string]*list.Element)
	}
	if elem, ok := e.promptSugByThread[tid]; ok {
		ent := elem.Value.(*promptSuggestionEntry)
		ent.delta = delta
		e.promptSugOrder.MoveToFront(elem)
	} else {
		elem := e.promptSugOrder.PushFront(&promptSuggestionEntry{
			threadID: tid,
			delta:    delta,
		})
		e.promptSugByThread[tid] = elem
		for e.promptSugOrder.Len() > maxPromptSuggestions {
			back := e.promptSugOrder.Back()
			if back == nil {
				break
			}
			evicted := back.Value.(*promptSuggestionEntry)
			e.promptSugOrder.Remove(back)
			delete(e.promptSugByThread, evicted.threadID)
		}
	}
	// Still locked, so that no client gets it after the event that clears it.
	e.publishPromptSuggestionDelta(delta.ThreadID, delta.RunID, delta.Text, e.nowFn())
}

// ClearPromptSuggestion cancels any in-flight fallback predictor for threadID,
// removes any cached suggestion, and emits an empty DeltaPromptSuggestion when
// an entry existed.
func (e *Engine) ClearPromptSuggestion(threadID string) {
	tid := strings.TrimSpace(threadID)
	if tid == "" {
		return
	}

	e.promptSugMu.Lock()
	defer e.promptSugMu.Unlock()
	if fb, ok := e.promptSugFallbacks[tid]; ok {
		if fb != nil && fb.cancel != nil {
			fb.cancel()
		}
		delete(e.promptSugFallbacks, tid)
	}
	if elem, ok := e.promptSugByThread[tid]; ok {
		e.promptSugOrder.Remove(elem)
		delete(e.promptSugByThread, tid)
		e.publishPromptSuggestionDelta(tid, "", "", e.nowFn())
	}
}

// outdatePromptSuggestions clears the suggestion of a thread whose conversation
// is taken back or compacted. What its sessions so far still suggest is dropped.
func (e *Engine) outdatePromptSuggestions(threadID string) {
	e.promptSugMu.Lock()
	e.promptSugEpochs[threadID]++
	e.promptSugMu.Unlock()
	e.ClearPromptSuggestion(threadID)
}

func (e *Engine) promptSuggestionEpoch(threadID string) uint64 {
	e.promptSugMu.Lock()
	defer e.promptSugMu.Unlock()
	return e.promptSugEpochs[threadID]
}

func (e *Engine) cancelAllPromptSuggestionFallbacks() {
	e.promptSugMu.Lock()
	cancels := make([]context.CancelFunc, 0, len(e.promptSugFallbacks))
	for tid, fb := range e.promptSugFallbacks {
		if fb != nil && fb.cancel != nil {
			cancels = append(cancels, fb.cancel)
		}
		delete(e.promptSugFallbacks, tid)
	}
	e.promptSugMu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}
}

func (e *Engine) publishPromptSuggestionDelta(threadID, runID, text string, now time.Time) {
	if e.hub == nil || e.closed.Load() {
		return
	}
	e.hub.PublishDelta(protocol.DeltaEvent{
		Kind:      protocol.DeltaPromptSuggestion,
		ThreadID:  threadID,
		RunID:     runID,
		Timestamp: now,
		PromptSuggestion: &protocol.PromptSuggestionDelta{
			ThreadID: threadID,
			RunID:    runID,
			Text:     text,
		},
	})
}

func (e *Engine) latestCompletedRunMatches(ctx context.Context, threadID, runID string) (string, bool) {
	runs, err := e.store.ListRuns(ctx, threadID)
	if err != nil || len(runs) == 0 {
		return "", false
	}
	latest := runs[len(runs)-1]
	if latest.Status != protocol.RunStatusCompleted {
		return "", false
	}
	if runID != "" && latest.ID != runID {
		return "", false
	}
	return latest.ID, true
}

func (e *Engine) handleProviderPromptSuggestion(ctx context.Context, as *activeSession, ev provider.AgentEvent) {
	if ev.PromptSuggestion == nil || !e.promptSuggestionsEnabled.Load() {
		return
	}
	text := provider.SanitizePromptSuggestion(ev.PromptSuggestion.Text)
	if text == "" {
		return
	}
	thread, err := e.store.GetThread(ctx, as.threadID)
	if err != nil || !isPromptSuggestionEligible(thread) {
		return
	}
	if e.HasActiveRun(as.threadID) {
		return
	}
	if pendingReqs, perr := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		ThreadID: as.threadID,
		Status:   protocol.RequestStatusPending,
	}); perr == nil && len(pendingReqs) > 0 {
		return
	}

	runID := strings.TrimSpace(ev.PromptSuggestion.RunID)
	if runID == "" {
		runID = strings.TrimSpace(ev.RunID)
	}
	matchedRunID, ok := e.latestCompletedRunMatches(ctx, as.threadID, runID)
	if !ok {
		return
	}
	if e.beforeLateSuggestionSet != nil {
		e.beforeLateSuggestionSet()
	}
	e.setPromptSuggestionIf(func() bool {
		return e.promptSugEpochs[as.threadID] == as.promptSugEpoch
	}, as.threadID, matchedRunID, text)
}

// predictPromptSuggestionFallback has the daemon itself ask for a suggestion, for
// an agent that makes none. It reports whether it does.
func (e *Engine) predictPromptSuggestionFallback(as *activeSession, thread protocol.Thread, runID string) bool {
	if e.closed.Load() || !e.promptSuggestionsEnabled.Load() || !isPromptSuggestionEligible(thread) {
		return false
	}
	adapter, err := e.registry.Get(as.providerID)
	if err != nil || adapter == nil || adapter.Capabilities().PromptSuggestions {
		return false
	}

	parentCtx := context.Background()
	e.lanesMu.Lock()
	if e.workersCtx != nil {
		parentCtx = e.workersCtx
	}
	e.lanesMu.Unlock()

	fbCtx, cancel := context.WithTimeout(parentCtx, promptSuggestionFallbackTimeout)
	fbID := e.promptSugFallbackSeq.Add(1)
	entry := &promptSugFallback{id: fbID, cancel: cancel}

	e.promptSugMu.Lock()
	if e.promptSugEpochs[thread.ID] != as.promptSugEpoch {
		e.promptSugMu.Unlock()
		cancel()
		return false
	}
	if e.promptSugFallbacks == nil {
		e.promptSugFallbacks = make(map[string]*promptSugFallback)
	}
	var prevCancel context.CancelFunc
	if prev, ok := e.promptSugFallbacks[thread.ID]; ok && prev != nil {
		prevCancel = prev.cancel
	}
	e.promptSugFallbacks[thread.ID] = entry
	e.promptSugMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}

	e.workersWG.Go(func() {
		defer cancel()
		defer func() {
			e.promptSugMu.Lock()
			if cur, ok := e.promptSugFallbacks[thread.ID]; ok && cur != nil && cur.id == fbID {
				delete(e.promptSugFallbacks, thread.ID)
			}
			e.promptSugMu.Unlock()
		}()

		e.runPromptSuggestionFallback(fbCtx, adapter, thread, runID, as.modelID, as.cwd)
	})
	return true
}

func (e *Engine) runPromptSuggestionFallback(
	ctx context.Context,
	adapter provider.ProviderAdapter,
	thread protocol.Thread,
	runID, modelID, cwd string,
) {
	if ctx.Err() != nil || e.closed.Load() || !e.promptSuggestionsEnabled.Load() {
		return
	}

	msgRes, err := e.store.ListMessages(ctx, protocol.MessageListParams{
		ThreadID: thread.ID,
		Limit:    promptSuggestionHistoryLimit,
	})
	if err != nil || len(msgRes.Messages) == 0 {
		return
	}

	isCaptain := thread.Kind == protocol.ThreadKindCaptain
	recent := formatPromptSuggestionHistory(msgRes.Messages, isCaptain, promptSuggestionMaxHistoryChars)
	if recent == "" {
		return
	}

	fastModel := pickFastPredictionModel(ctx, adapter, modelID)

	ctrl := provider.NewTurnControl(ctx)
	defer ctrl.Cancel()

	sess, err := adapter.StartSession(ctx, provider.SessionRequest{
		ThreadID:          thread.ID,
		Cwd:               cwd,
		Model:             fastModel,
		PermissionMode:    protocol.PermissionPlan,
		PromptSuggestions: false,
		IsCaptain:         isCaptain,
	}, ctrl)
	if err != nil {
		return
	}
	defer func() { _ = sess.Close() }()

	instruction := provider.PromptSuggestionUserPrompt
	if isCaptain {
		instruction = provider.PromptSuggestionCaptainPrompt
	}
	prompt := instruction + "\n\nRecent conversation:\n" + recent

	if err := sess.SendTurn(ctx, provider.TurnInput{
		Text:  prompt,
		Model: fastModel,
	}); err != nil {
		return
	}

	var buf strings.Builder
	settled := false
	eventsCh := sess.Events()
loop:
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-eventsCh:
			if !ok {
				break loop
			}
			switch ev.Kind {
			case provider.EventTextDelta:
				if ev.TextDelta != nil {
					buf.WriteString(ev.TextDelta.Delta)
				}
			case provider.EventRuntimeRequest:
				// Ephemeral prediction turns must never execute tools or block on prompts.
				if ev.RuntimeRequest != nil {
					_ = sess.RespondRequest(ctx, ev.RuntimeRequest.Request.ID, map[string]any{"decision": "deny"})
				}
				return
			case provider.EventError:
				if ev.Error != nil && ev.Error.Fatal {
					return
				}
			case provider.EventTurnCompleted:
				if ev.TurnCompleted != nil {
					o := ev.TurnCompleted.Outcome
					settled = o == "" || o == "settled" || o == "completed"
				}
				break loop
			}
		}
	}

	_ = sess.Close()
	if !settled || ctx.Err() != nil {
		return
	}

	rawText := buf.String()
	if e.vault != nil {
		if vals := e.vault.RedactValues(thread.ID); len(vals) > 0 {
			rawText = secrets.Redact(rawText, vals)
		}
	}
	cleaned := provider.SanitizePromptSuggestion(rawText)
	if cleaned == "" {
		return
	}

	if ctx.Err() != nil || e.closed.Load() || !e.promptSuggestionsEnabled.Load() {
		return
	}
	if e.HasActiveRun(thread.ID) {
		return
	}
	curThread, err := e.store.GetThread(ctx, thread.ID)
	if err != nil || !isPromptSuggestionEligible(curThread) {
		return
	}
	if pendingReqs, perr := e.store.ListRuntimeRequests(ctx, protocol.RequestListParams{
		ThreadID: thread.ID,
		Status:   protocol.RequestStatusPending,
	}); perr == nil && len(pendingReqs) > 0 {
		return
	}
	matchedRunID, ok := e.latestCompletedRunMatches(ctx, thread.ID, runID)
	if !ok {
		return
	}
	e.setPromptSuggestionIf(func() bool { return ctx.Err() == nil }, thread.ID, matchedRunID, cleaned)
}

func pickFastPredictionModel(ctx context.Context, adapter provider.ProviderAdapter, fallback string) string {
	if adapter == nil {
		return fallback
	}
	models, err := adapter.Models(ctx)
	if err != nil || len(models) == 0 {
		return fallback
	}
	var anyFlash string
	for _, m := range models {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		lowerID := strings.ToLower(id)
		lowerName := strings.ToLower(m.Name)
		if strings.Contains(lowerID, "flash") || strings.Contains(lowerName, "flash") {
			if m.Enabled {
				return id
			}
			if anyFlash == "" {
				anyFlash = id
			}
		}
	}
	if anyFlash != "" {
		return anyFlash
	}
	return fallback
}

func formatPromptSuggestionHistory(msgs []protocol.Message, isCaptain bool, maxRunes int) string {
	if len(msgs) == 0 || maxRunes <= 0 {
		return ""
	}
	type item struct {
		label string
		text  string
	}
	items := make([]item, 0, len(msgs))
	for _, m := range msgs {
		if m.Role != protocol.RoleUser && m.Role != protocol.RoleAssistant {
			continue
		}
		text := strings.TrimSpace(m.Text)
		if text == "" {
			continue
		}
		label := "Assistant"
		if m.Role == protocol.RoleUser {
			if isCaptain {
				label = "Operator"
			} else {
				label = "User"
			}
		}
		items = append(items, item{label: label, text: text})
	}
	if len(items) == 0 {
		return ""
	}

	// Build from newest to oldest so the most recent exchange is preserved when
	// capping to maxRunes.
	lines := make([]string, 0, len(items))
	remaining := maxRunes
	for i := len(items) - 1; i >= 0 && remaining > 0; i-- {
		prefix := items[i].label + ": "
		prefixLen := utf8.RuneCountInString(prefix)
		sepLen := 0
		if len(lines) > 0 {
			sepLen = 1 // "\n"
		}
		avail := remaining - prefixLen - sepLen
		if avail <= 0 {
			break
		}
		body := items[i].text
		if utf8.RuneCountInString(body) > avail {
			body = truncateTailRunes(body, avail)
		}
		line := prefix + body
		lines = append(lines, line)
		remaining -= utf8.RuneCountInString(line) + sepLen
	}
	if len(lines) == 0 {
		return ""
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return strings.Join(lines, "\n")
}

func truncateTailRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[len(runes)-maxRunes:])
	}
	return "..." + string(runes[len(runes)-(maxRunes-3):])
}
